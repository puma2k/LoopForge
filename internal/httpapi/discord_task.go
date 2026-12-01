package httpapi

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const discordTaskDescMax = 2000
const discordTaskTitleMax = 80

// handleDiscordTask handles Discord "/task …" from a bound user: creates a
// local requirement and dispatches the resolved SOP when write policy allows.
// Non-task messages return handled=false so the normal model path continues.
func (h *assistantHandlers) handleDiscordTask(ctx context.Context, bot domain.NotificationBot, conv domain.BotConversation, item domain.BotInteraction, user domain.User) (string, bool) {
	cmd := botIdentityCommand(item.Content)
	desc, ok := discordTaskDescription(cmd)
	if !ok {
		return "", false
	}
	if desc == "" {
		return "Usage: `/task requirement description`\nThe requirement will be created in the current project and started by channel/default/project SOP. The description is treated as ordinary text and will not be executed as a command.", true
	}
	if utf8.RuneCountInString(desc) > discordTaskDescMax {
		desc = truncateRunes(desc, discordTaskDescMax)
	}
	// SOP map keys are Discord channel IDs; keep conv.ChatID as the channel
	// (Gateway never rewrites it to a thread id before bind).
	channelID := strings.TrimSpace(conv.ChatID)
	workflowID := discordTaskWorkflowID(bot, channelID)
	if workflowID == "" {
		if project, ok := h.repo.Project(bot.ProjectID); ok {
			workflowID = strings.TrimSpace(project.WorkflowID)
		}
	}
	title := truncateRunes(desc, discordTaskTitleMax)

	switch bot.EffectiveWriteApproval() {
	case domain.BotWriteReadOnly:
		return "Currently Bot is in read-only mode: `/task` needs to create requirements and start SOP. Please go to the platform page to operate, or ask the administrator to change the writing strategy to \"Webpage Confirmation\" or \"Automatic Execution\".", true
	case domain.BotWriteConfirm:
		body, err := json.Marshal(map[string]any{
			"projectId": bot.ProjectID, "title": title, "description": desc,
			"kind": "requirement", "source": "local", "workflowId": workflowID,
			"assigneeUserId": user.ID, "priority": "medium", "status": "todo",
		})
		if err != nil {
			return "Failed to prepare the requirement draft, please try again later or go to the platform page to create it manually.", true
		}
		head := "Ready to create requirement \"" + title + "\"."
		return head + h.confirmBotDrafts(ctx, bot, user, item, []assistantDraft{{Tool: "issues_save", Body: body}}), true
	}

	issue := domain.Issue{
		ID:             fmt.Sprintf("issue-%d", time.Now().UnixNano()),
		ProjectID:      bot.ProjectID,
		Title:          title,
		Description:    desc,
		Status:         "todo",
		Priority:       "medium",
		Kind:           "requirement",
		Source:         "local",
		WorkflowID:     workflowID,
		AssigneeUserID: user.ID,
	}
	actor := strings.TrimSpace(user.ChineseName)
	if actor == "" {
		actor = user.LoginName
	}
	issue.AppendOperation(domain.IssueOperation{
		Actor: actor, ActorUserID: user.ID, Action: "create",
		Detail: "Discord /task created requirement",
		ActorChannel: bot.ChannelKind(), ActorSender: item.SenderID, ActorSenderName: item.SenderName,
	})
	if err := h.repo.PutIssue(issue); err != nil {
		return "Failed to create the requirement, please try again later or go to the platform page to create it manually.", true
	}
	stored, ok := h.repo.Issue(issue.ID)
	if !ok {
		stored = issue
	}
	progressChatID := channelID
	threadKey := strings.TrimSpace(item.PlatformEventID)
	if threadKey == "" {
		threadKey = item.ID
	}
	if threadID := h.discordOpenTaskThread(ctx, bot, channelID, threadKey); threadID != "" {
		progressChatID = threadID
	}
	origin := domain.BotChatOrigin{
		ConfigID: bot.ID, ProjectID: bot.ProjectID, ConversationID: conv.ID,
		ChatType: conv.ChatType, ChatID: progressChatID, SenderID: item.SenderID, UserID: user.ID,
	}
	h.recordBotOrigin(origin, true, stored.ID)
	task, err := dispatchIssue(h.deps, dispatchRequest{
		IssueID: stored.ID, WorkflowID: workflowID, TriggerUserID: user.ID, ChatOrigin: &origin,
	})
	label := h.botIssueTitle(stored)
	if err != nil {
		return "Created requirement " + label + ", but failed to start SOP: " + truncateRunes(err.Error(), 200) + ". You can start it manually on the platform.", true
	}
	runURL, issueURL := discordTaskLinks(h, stored, task)
	steps := []string{"Created requirement " + label, "Started SOP " + botRunLabel(task.RunID)}
	return FormatDiscordTaskProgress(steps, runURL, issueURL, ""), true
}

// discordOpenTaskThread creates a public progress thread after bind. Empty on
// any failure so /task still replies ephemerally in-channel.
func (h *assistantHandlers) discordOpenTaskThread(ctx context.Context, bot domain.NotificationBot, channelID, interactionID string) string {
	if h == nil || h.repo == nil || strings.TrimSpace(channelID) == "" {
		return ""
	}
	secret, err := h.repo.BotCredential(bot.ID)
	if err != nil || strings.TrimSpace(secret) == "" {
		return ""
	}
	threadID, err := botinteraction.StartDiscordTaskThread(ctx, "", secret, channelID, interactionID)
	if err != nil || threadID == "" {
		return ""
	}
	return threadID
}

func discordTaskDescription(cmd string) (desc string, ok bool) {
	switch {
	case cmd == "/task":
		return "", true
	case strings.HasPrefix(cmd, "/task "):
		return strings.TrimSpace(strings.TrimPrefix(cmd, "/task ")), true
	default:
		return "", false
	}
}

func discordTaskWorkflowID(bot domain.NotificationBot, chatID string) string {
	chatID = strings.TrimSpace(chatID)
	if chatID != "" && bot.ChannelWorkflowIDs != nil {
		if wf := strings.TrimSpace(bot.ChannelWorkflowIDs[chatID]); wf != "" {
			return wf
		}
	}
	return strings.TrimSpace(bot.DefaultWorkflowID)
}

func discordTaskLinks(h *assistantHandlers, issue domain.Issue, task domain.Task) (runURL, issueURL string) {
	base := ""
	if h.notifications != nil && h.notifications.service != nil {
		base = h.notifications.service.PublicAddress()
	}
	if !domain.UsablePublicURL(base) {
		return "", ""
	}
	base = strings.TrimRight(base, "/")
	if issue.ID != "" {
		issueURL = base + "/?view=issues&issue=" + issue.ID
	}
	if task.RunID != "" {
		runURL = base + "/?view=runs&run=" + task.RunID
	} else if task.ID != "" {
		runURL = base + "/?view=runs&task=" + task.ID
	}
	return runURL, issueURL
}

// FormatDiscordTaskProgress builds a Discord-safe progress reply (≤2000 runes).
func FormatDiscordTaskProgress(steps []string, runURL, prURL, errMsg string) string {
	var b strings.Builder
	for _, step := range steps {
		step = strings.TrimSpace(step)
		if step == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("• ")
		b.WriteString(step)
	}
	if u := strings.TrimSpace(runURL); u != "" {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("Run: ")
		b.WriteString(u)
	}
	if u := strings.TrimSpace(prURL); u != "" {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("Link: ")
		b.WriteString(u)
	}
	if msg := strings.TrimSpace(errMsg); msg != "" {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("Error: ")
		b.WriteString(msg)
	}
	out := b.String()
	if out == "" {
		out = "The task has been accepted."
	}
	chunks := botinteraction.ChunkDiscordMessage(out, botinteraction.DiscordMaxTextLength)
	if len(chunks) == 0 {
		return ""
	}
	return chunks[0]
}
