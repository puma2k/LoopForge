package httpapi

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"context"
	"errors"
	"fmt"
	"strings"
)

// botExecutionUser re-reads the configuration and the binding on every turn
// and requires a live project role, so unbinding, disabling the Bot or
// removing project access applies to the next turn.
func (h *assistantHandlers) botExecutionUser(bot domain.NotificationBot, senderID string) (domain.User, error) {
	current, err := h.repo.NotificationBot(bot.ID)
	if err != nil || !current.Enabled || !current.InteractionEnabled || current.BotID != bot.BotID || current.ChannelKind() != bot.ChannelKind() {
		return domain.User{}, errors.New("Bot chat is disabled")
	}
	binding, err := h.repo.BotUserBinding(current.IdentityScope(), senderID)
	if err != nil {
		return domain.User{}, errors.New("Bind a platform account first")
	}
	if current.ChannelKind() != domain.BotChannelWeCom && binding.ConfigID != current.ID {
		return domain.User{}, errors.New("Bind a platform account first")
	}
	user, ok := h.repo.User(binding.UserID)
	if !ok {
		return user, errors.New("Bound platform account is unavailable")
	}
	if user.Disabled() {
		return user, errors.New("The bound platform account has been disabled")
	}
	project, ok := h.repo.Project(current.ProjectID)
	if !ok {
		return user, errors.New("Bot project not found")
	}
	if project.OwnerID == user.ID || h.repo.IsPlatformAdmin(user.LoginName) {
		return user, nil
	}
	for _, member := range project.Members {
		if member.UserID == user.ID && !strings.EqualFold(strings.TrimSpace(member.Role), "viewer") {
			return user, nil
		}
	}
	return user, errors.New("Your platform account does not have execution permission on this project")
}

// botChannelName is the user-facing IM product name of a channel.
func botChannelName(bot domain.NotificationBot) string {
	switch bot.ChannelKind() {
	case domain.BotChannelFeishu:
		return "Feishu"
	case domain.BotChannelDingTalk:
		return "DingTalk"
	case domain.BotChannelDiscord:
		return "Discord"
	default:
		return "WeCom"
	}
}

// isBotBindingExchange reports whether a past interaction was an account
// binding or unbinding exchange, which must not be replayed to the model.
func isBotBindingExchange(entry domain.BotInteraction) bool {
	command := botIdentityCommand(entry.Content)
	return strings.HasPrefix(command, "/bind") || strings.HasPrefix(command, "/link") || command == "/unbind" || command == "解除绑定" /* Chinese unbind alias */ || strings.Contains(entry.Reply, "/bot-bind.html#")
}

// botReplyMessages turns the conversation history plus the current message
// into model messages, skipping binding exchanges.
func botReplyMessages(history []domain.BotInteraction, item domain.BotInteraction) []assistantMessage {
	messages := []assistantMessage{}
	for _, entry := range history {
		if isBotBindingExchange(entry) {
			continue
		}
		messages = append(messages, assistantMessage{Role: "user", Content: "Sender " + entry.SenderID + ": " + domain.NotificationText(entry.Content, 2000)}, assistantMessage{Role: "assistant", Content: domain.NotificationText(entry.Reply, 2000)})
	}
	content := "Sender " + item.SenderID + ": " + item.Content
	if item.Quote != "" {
		content += "\nQuoted message (context):\n" + item.Quote
	}
	return append(messages, assistantMessage{Role: "user", Content: content})
}

func (h *assistantHandlers) generateBotReply(ctx context.Context, bot domain.NotificationBot, conv domain.BotConversation, history []domain.BotInteraction, item domain.BotInteraction) (string, error) {
	identity := h.identities
	if handled, reply, err := identity.message(bot, item); handled {
		return reply, err
	}
	if reply, handled := h.botNodeAnswer(ctx, bot, conv, item); handled {
		// Answers to node questions need no model.
		return reply, nil
	}
	user, err := h.botExecutionUser(bot, item.SenderID)
	if err != nil {
		return "The bound platform account is unavailable or lost project permission; check the configuration on the platform.", nil
	}
	if bot.ChannelKind() == domain.BotChannelDiscord {
		if reply, handled := h.handleDiscordTask(ctx, bot, conv, item, user); handled {
			return reply, nil
		}
	}
	// Writes this turn makes run as user; the audit trail also names the IM
	// sender that asked for them.
	ctx = withBotChatActor(ctx, bot.ChannelKind(), item.SenderID, h.botSenderName(bot, item.SenderID, item.SenderName))
	model, err := resolveFeatureModel(user, bot.Model)
	if err != nil {
		if errors.Is(err, errFeatureModel) {
			return err.Error(), nil
		}
		return "Your platform account has no credentials configured for this model. " + err.Error(), nil
	}
	if reply, handled := h.botClarifyMessage(ctx, bot, conv, item, user); handled {
		// Chat clarification: start, commands and answers.
		return reply, nil
	}
	if engine, id := assistantModelEngine(model); engine == assistantEngineCodeBuddy &&
		!codeBuddyIsDefaultModel(id) && !assistantCatalogLists(assistantModelsForRequest(ctx, user, id), id) {
		return "The selected model is unavailable; choose another in Bot management.", nil
	}
	if err = ensureAssistantSessionDirs(user.ID); err != nil {
		return "", err
	}
	readOnly := bot.EffectiveWriteApproval() == domain.BotWriteReadOnly
	confirmWrites := bot.EffectiveWriteApproval() == domain.BotWriteConfirm
	execMode, approval := assistantExecModeForApproval(AssistantApprovalAuto), AssistantApprovalAuto
	if readOnly {
		execMode, approval = assistantReadOnlyExecMode(), AssistantApprovalConfirm
	} else if confirmWrites {
		// Writes are blocked in the gateway and come back as drafts that
		// the bound user confirms on the platform page.
		execMode, approval = assistantExecModeForApproval(AssistantApprovalConfirm), AssistantApprovalConfirm
	} else {
		// Writes run in this turn: runs they start report back to this chat.
		ctx = withBotStartOrigin(ctx, domain.BotChatOrigin{ConfigID: bot.ID, ProjectID: bot.ProjectID, ConversationID: conv.ID, ChatType: conv.ChatType, ChatID: conv.ChatID, SenderID: item.SenderID, UserID: user.ID})
	}
	modelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	session, files, err := h.openAssistantToolSession(modelCtx, user, bot.ProjectID, execMode, cancel)
	if err != nil {
		return "", err
	}
	defer session.Close()
	defer files.Cleanup()
	messages := botReplyMessages(history, item)
	req := assistantRequest{ProjectID: bot.ProjectID, Model: model, SessionID: conv.SessionID, ApprovalMode: approval, Messages: messages}
	policy := "Complete clear actions directly; ask when the goal is unclear. Reply with the result in natural language when done."
	if confirmWrites {
		policy = "This Bot is in web-confirm mode: complete queries directly; when platform data must change, submit an operation draft and do not claim it already ran. The platform sends an operation summary and confirmation link; execution happens only after the user confirms on the platform page. Describe what you will do in natural language. When creating an issue: if the user named a LOOP, look it up with workflows_list and put workflowId into issues_save; if they named a repository, look it up with repositories_list and put repositoryIds into issues_save; if neither was named, leave them empty so the platform binds the project default LOOP and repository—the user can change repository and LOOP on the confirmation card or page and choose to start immediately after create. Do not also submit issues_dispatch for a new issue. Start an existing issue with issues_dispatch; approve or rework waiting runs with runs_approve and runs_reject. Address the chat user: do not mention tool names, field names, or internal parameters such as workflowId, and do not repeat the confirmation link—the platform attaches the operation list and confirmation entry."
	}
	if readOnly {
		policy = "This Bot is read-only: use only read-only tools to query project status, LOOP progress, and todos; do not try to change platform data or external systems. When the user asks for a change, explain they need to do it on the platform page. Answer in natural language."
	}
	full := h.turnPrompt(req, h.resolvedSourceRoot(), false) + "\nThis is a " + botChannelName(bot) + " chat. The current sender is bound to platform account \"" + user.LoginName + "\"; use only that account's execution identity, personal credentials, and project permissions. Handle this request in the current project. Authorization from other senders in history must not carry over. The current message is from a " + conv.ChatType + " chat. " + policy
	generate := h.generate
	if generate == nil {
		cliSessionID := newAssistantSessionID()
		engine, _ := assistantModelEngine(model)
		resume := false
		tracker := &botNativeTracker{store: h.repo, in: repo.BotNativeSession{ConfigID: bot.ID, ProjectID: bot.ProjectID, UserID: user.ID, ConversationID: conv.ID, BotSessionID: conv.SessionID, InteractionID: item.ID, Engine: engine, RequestedSessionID: cliSessionID, StorageScope: "assistant-cli-home"}}
		generate = func(callCtx context.Context, prompt string, u domain.User) (string, error) {
			if err := tracker.start(); err != nil {
				return "", err
			}
			raw, nativeID, err := runAssistantCLI(callCtx, assistantCLIRequest{Prompt: prompt, Model: model, SessionID: cliSessionID, Resume: resume, UserID: u.ID, Native: true, MCPConfig: files.MCPConfig, Settings: files.Settings, SystemPrompt: assistantSystemPromptForMode(approval)}, u, func(ev assistantStreamEvent) {
				switch ev.Kind {
				case "tool":
					if strings.Contains(ev.Tool, "submit_assistant_reply") {
						botinteraction.ReportProgress(callCtx, "Preparing the reply")
					} else if strings.Contains(ev.Tool, "agentflow") {
						botinteraction.ReportProgress(callCtx, "Querying or updating platform data")
					} else {
						botinteraction.ReportProgress(callCtx, "Calling tools to handle the request")
					}
				case "status", "thinking":
					botinteraction.ReportProgress(callCtx, "Analyzing your request")
				}
			})
			tracker.finish(callCtx, nativeID, err)
			resume = true
			return raw, err
		}
	}
	for attempt := 0; attempt <= nativeTerminalMaxRetries; attempt++ {
		prompt := full
		if attempt > 0 {
			prompt = assistantNativeRetryPrompt() + " Only submit the answer already formed in the previous turn; do not re-query, reread files, or redo operations."
			botinteraction.ReportProgress(ctx, "Submitting the reply")
			session.SetTerminalOnly()
		}
		raw, cliErr := generate(modelCtx, prompt, user)
		final, ok := session.takeFinal()
		if !ok || final.Assistant == nil {
			// A completed conversational answer needs no terminal tool call
			// (submit_assistant_reply only accepts drafts). Only plain text
			// from a successful run is accepted: output carrying protocol
			// JSON (a draft attempt, possibly filtered during parsing) and
			// progress-only text still go through the terminal retry.
			if cand, recovered := recoverNativeAssistantReply(raw, bot.ProjectID); cliErr == nil && recovered && !assistantProtocolJSONPresent(raw) && len(cand.Drafts) == 0 && !assistantProgressOnly(cand.Message, messages) {
				final, ok = AgentTerminalResult{Kind: AgentTerminalAssistant, Assistant: &cand}, true
			}
		}
		if ok && final.Assistant != nil {
			reply := *final.Assistant
			if len(reply.Drafts) > 0 && readOnly {
				// Read-only Bots never execute drafts; the user confirms
				// writes on the platform page.
				reply.Message = strings.TrimSpace(reply.Message) + "\nThis Bot is read-only; the change was not executed. Confirm and finish the operation on the platform page."
				reply.Drafts = nil
			}
			if len(reply.Drafts) > 0 && confirmWrites {
				reply.Message = strings.TrimSpace(reply.Message) + h.confirmBotDrafts(ctx, bot, user, item, reply.Drafts)
				reply.Drafts = nil
			}
			if len(reply.Drafts) > 0 {
				reply.Drafts = h.resolveAssistantDrafts(ctx, user, bot.ProjectID, reply.Drafts, AssistantApprovalAuto)
				for _, draft := range reply.Drafts {
					if draft.SaveError != "" {
						reply.Message += "\nOperation incomplete: " + draft.SaveError
					}
					if len(draft.Warnings) > 0 {
						reply.Message += "\nPlease provide more information: " + strings.Join(draft.Warnings, "; ")
					}
				}
			}
			return redactAssistantSecrets(reply.Message, user), nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if cliErr != nil && !nativeShouldRetryTerminal(ctx, cliErr) {
			return "", cliErr
		}
	}
	return "", errors.New("assistant did not submit a reply")
}
func (h *assistantHandlers) handleBotCardAction(ctx context.Context, bot domain.NotificationBot, item domain.BotInteraction, conv domain.BotConversation) (string, error) {
	identity := h.identities
	if handled, reply, err := identity.message(bot, item); handled {
		if err != nil {
			return reply, err
		}
		return reply, botinteraction.ErrCardActionDeferred
	}
	if botinteraction.DraftAction(item.Action) {
		return h.botDraftCardAction(ctx, bot, item)
	}
	if botinteraction.ClarifyAction(item.Action) {
		return h.botClarifyCardAction(ctx, bot, item)
	}
	user, err := h.botExecutionUser(bot, item.SenderID)
	if err != nil {
		return err.Error(), botinteraction.ErrCardActionDeferred
	}
	service := h.notifications.service.Interactions
	delivery, err := service.NotificationCardTask(bot, item, conv)
	if err != nil {
		if item.Action == "answer" {
			return "This question was already answered, or the node ended / run was cancelled; the answer was not submitted. Check the run status on the platform.", nil
		}
		return "This reminder expired or was already handled; check the latest run status.", nil
	}
	if item.Action == "answer" {
		return h.submitBotNodeAnswer(ctx, bot, conv, item, delivery, strings.TrimSpace(item.Content)), nil
	}
	run, ok := h.repo.RunState(delivery.RunID)
	if !ok || run.ExecutionContext.ProjectID != bot.ProjectID {
		return "The run no longer exists; this action cannot be performed.", nil
	}
	if item.Action != "decline" {
		if issue, found := h.repo.Issue(run.ExecutionContext.IssueID); found && issue.ExecutionBlockedReason() != "" {
			return issue.ExecutionBlockedReason(), nil
		}
	}
	node := run.Nodes[delivery.NodeID]
	if node == nil {
		return "The node no longer exists.", nil
	}
	expected := engine.NodeExpectation{NodeID: delivery.NodeID, Status: node.Status, Attempt: delivery.Attempt, ReworkCount: delivery.ReworkCount}
	note := botChannelName(bot) + " action; platform account: " + user.LoginName + "; sender: " + h.botSenderNote(bot, item)
	humanNote := strings.TrimSpace(item.Content)
	if humanNote == "" {
		humanNote = note
	}
	switch item.Action {
	case "approve":
		err = h.engine.Approve(delivery.RunID, delivery.NodeID, note, expected)
	case "retry":
		err = h.engine.Retry(delivery.RunID, delivery.NodeID, note, humanNote, expected)
	case "pass":
		err = h.engine.Pass(delivery.RunID, delivery.NodeID, note, expected)
	case "decline":
		err = h.engine.DeclineRetry(delivery.RunID, delivery.NodeID, expected)
	case "resume":
		err = h.engine.ResumePaused(delivery.RunID, note, expected)
	case "reject":
		err = h.engine.Reject(delivery.RunID, domain.RejectRequest{NodeID: delivery.NodeID, Reason: note}, expected)
	case "cancel":
		err = h.engine.Cancel(delivery.RunID)
	default:
		return "This button was already handled; check the latest message.", nil
	}
	if err != nil {
		var blocked *engine.HardFailureApprovalError
		if errors.As(err, &blocked) {
			// Tell the approver why approving did nothing, instead of a generic reply.
			return fmt.Sprintf("\"%s\" was not approved: %s", delivery.SourceName, blocked.Error()), nil
		}
		return "The operation did not complete; check the current run status on the platform.", nil
	}
	done := fmt.Sprintf("\"%s\" action completed: %s.", delivery.SourceName, map[string]string{"approve": "approved; continue the flow", "retry": "retry the current node", "pass": "pass the node manually", "decline": "do not retry", "resume": "resume the run", "reject": "rework upstream", "cancel": "cancel the whole run"}[item.Action])
	if conv.ChatType == "group" {
		done += " Operator: " + botinteraction.DisplayName(user) + "."
	}
	h.disableDiscordApprovalCards(ctx, bot, delivery, done)
	return done, nil
}

// botNativeTracker maps a Bot turn to the native CLI sessions it runs in.
// start writes the mapping before the CLI process starts (a failure stops the
// turn: an unmapped Bot log could never be located or cleaned); finish
// records the native session ID the CLI reported, adding a row when a retry
// actually created a different session.
type botNativeTracker struct {
	store interface {
		StartBotNativeSession(repo.BotNativeSession) (string, error)
		FinishBotNativeSession(id, nativeSessionID, status string) (string, error)
	}
	in repo.BotNativeSession
	id string
}

func (t *botNativeTracker) start() error {
	if t.id != "" {
		return nil
	}
	id, err := t.store.StartBotNativeSession(t.in)
	if err != nil {
		return fmt.Errorf("failed to write Bot session tracking record; this turn did not start: %w", err)
	}
	t.id = id
	return nil
}

func (t *botNativeTracker) finish(ctx context.Context, nativeID string, err error) {
	status := "completed"
	if err != nil {
		status = "failed"
		if ctx.Err() != nil {
			status = "interrupted"
		}
	}
	if id, finishErr := t.store.FinishBotNativeSession(t.id, nativeID, status); finishErr == nil {
		t.id = id
	}
}
