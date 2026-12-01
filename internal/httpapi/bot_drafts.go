package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// WeCom "confirm" write mode (stage G). The assistant runs with platform
// writes blocked and submits drafts; the drafts are frozen in
// bot_pending_drafts and the chat reply carries a summary and a link to
// /bot-approve.html#draft=<id>. Only the bound platform user can open and
// confirm it, after the server re-checks the binding, the Bot configuration,
// project permission, expiry and the frozen parameters. The confirmation
// moves the draft from pending to executing in one statement, then runs the
// drafts through the same preflight and execution as the web assistant.

var (
	botDraftResources = map[string]string{"issues": "issue", "workflows": "LOOP", "agents": "role", "projects": "project", "rules": "rule", "skills": "skill", "schedule_jobs": "scheduled job", "runs": "run", "assistant_tasks": "AI assistant task", "sandboxes": "sandbox", "dockerfiles": "Dockerfile", "environments": "environment install script", "business_domains": "business domain", "repositories": "repository"}
	botDraftVerbs     = map[string]string{"save": "Save ", "delete": "Delete ", "dispatch": "Dispatch ", "start": "Start ", "cancel": "Cancel ", "reject": "Rework ", "run": "Run ", "restore": "Restore ", "pass": "Pass ", "retry": "Retry ", "pause": "Pause ", "resume": "Resume ", "reopen": "Reopen ", "publish": "Publish ", "clone": "Copy "}
)

// botDraftLabel names a platform write in English ("Save issue"), falling back
// to the operation description and then the tool name.
func botDraftLabel(tool string) string {
	tool = strings.TrimSpace(tool)
	if i := strings.LastIndex(tool, "_"); i > 0 {
		if verb, ok := botDraftVerbs[tool[i+1:]]; ok {
			if resource, ok := botDraftResources[tool[:i]]; ok {
				return verb + resource
			}
		}
	}
	if op, ok := assistantPublicOperations[tool]; ok && strings.TrimSpace(op.Description) != "" {
		return truncateRunes(strings.TrimSpace(strings.SplitN(op.Description, ".", 2)[0]), 40)
	}
	return tool
}

// setDraftBodyField returns body with key set to value.
func setDraftBodyField(body json.RawMessage, key string, value any) json.RawMessage {
	obj := map[string]any{}
	if len(body) > 0 {
		_ = json.Unmarshal(body, &obj)
	}
	if value == nil {
		delete(obj, key)
	} else {
		obj[key] = value
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return out
}

// botDraftCreatedIssue is the ID of the requirement an executed draft
// created, or "".
func botDraftCreatedIssue(d assistantDraft) string {
	var created struct {
		ID string `json:"id"`
	}
	if strings.TrimSpace(d.Tool) != "issues_save" || json.Unmarshal([]byte(d.Result), &created) != nil {
		return ""
	}
	return strings.TrimSpace(created.ID)
}

// startBotDraftIssue dispatches the LOOP of a requirement the draft created
// and returns the run.
func (h *assistantHandlers) startBotDraftIssue(ctx context.Context, user domain.User, projectID string, d assistantDraft) (string, error) {
	id := botDraftCreatedIssue(d)
	if id == "" {
		return "", errors.New("Could not get the new issue ID; start it manually on the platform")
	}
	return h.dispatchBotIssue(ctx, user, projectID, id)
}

// dispatchBotIssue starts the LOOP of a requirement as user and returns the
// run ID (empty when the answer names none).
func (h *assistantHandlers) dispatchBotIssue(ctx context.Context, user domain.User, projectID, issueID string) (string, error) {
	result, err := h.dispatchAssistantMCPCall(withAssistantExecMode(ctx, assistantExecMode{AutoWrite: true}), user, projectID, assistantMCPCall{Server: "agentflow", Tool: "issues_dispatch", Arguments: map[string]any{"path": map[string]any{"id": issueID}, "body": map[string]any{}}})
	if err != nil {
		return "", err
	}
	return botResultRunID(result), nil
}

// botResultRunID reads the run ID from an operation result.
func botResultRunID(result string) string {
	var task struct {
		RunID string `json:"runId"`
	}
	if json.Unmarshal([]byte(result), &task) == nil {
		return strings.TrimSpace(task.RunID)
	}
	return ""
}

func botRunLabel(runID string) string {
	if runID == "" {
		return ""
	}
	return " (run " + runID + ")"
}

// botDraftOrigin is the chat a draft was requested in.
func (h *assistantHandlers) botDraftOrigin(draft domain.BotPendingDraft) (domain.BotChatOrigin, bool) {
	item, err := h.repo.BotInteraction(draft.InteractionID)
	if err != nil {
		return domain.BotChatOrigin{}, false
	}
	conv, err := h.repo.BotConversation(item.ConversationID)
	if err != nil || conv.BotID != draft.ConfigID {
		return domain.BotChatOrigin{}, false
	}
	return domain.BotChatOrigin{ConfigID: draft.ConfigID, ProjectID: draft.ProjectID, ConversationID: conv.ID, ChatType: conv.ChatType, ChatID: conv.ChatID, SenderID: draft.SenderID, UserID: draft.UserID}, true
}

// recordBotOrigin remembers that a requirement came from a chat, so that
// "clarify this issue" finds it. Runs record their own origin when they start
// (withBotStartOrigin). Failures only lose the lookup.
func (h *assistantHandlers) recordBotOrigin(origin domain.BotChatOrigin, ok bool, issueID string) {
	if !ok || issueID == "" {
		return
	}
	origin.IssueID, origin.RunID = issueID, ""
	if err := h.repo.RecordBotChatOrigin(origin); err != nil {
		log.Printf("bot chat origin of issue not recorded: %v", err)
	}
}

// botDraftSummaryLine describes one draft for the chat and the page.
func botDraftSummaryLine(d assistantDraft) string {
	return botDraftSummaryLineSOP(d, "")
}

// botDraftSummaryLineSOP adds the LOOP a new requirement will be bound to.
func botDraftSummaryLineSOP(d assistantDraft, sop string) string {
	return botDraftSummaryLineFor(d, "", sop)
}

// botDraftSummaryLineFor adds the repository and the LOOP of a new
// requirement.
func botDraftSummaryLineFor(d assistantDraft, repository, sop string) string {
	line := botDraftSummaryText(d)
	if repository != "" {
		line += " (repository: " + repository + ")"
	}
	if sop != "" {
		line += " (LOOP: " + sop + ")"
	}
	return line
}

func botDraftSummaryText(d assistantDraft) string {
	label := botDraftLabel(d.Tool)
	target := ""
	var body map[string]any
	if len(d.Body) > 0 && json.Unmarshal(d.Body, &body) == nil {
		for _, key := range []string{"title", "name", "id"} {
			if v, ok := body[key].(string); ok && strings.TrimSpace(v) != "" {
				target = truncateRunes(strings.TrimSpace(v), 60)
				break
			}
		}
	}
	if target == "" {
		target = assistantDraftRefID(d)
	}
	if target != "" {
		return label + ": " + target
	}
	return label
}

// confirmBotDrafts freezes write drafts for page confirmation and returns
// the text appended to the chat reply.
func (h *assistantHandlers) confirmBotDrafts(ctx context.Context, bot domain.NotificationBot, user domain.User, item domain.BotInteraction, drafts []assistantDraft) string {
	base := ""
	if h.notifications != nil && h.notifications.service != nil {
		base = h.notifications.service.PublicAddress()
	}
	if !domain.UsablePublicURL(base) {
		return "\n\nThis change needs to modify platform data, but the platform has no external access URL configured, so a confirmation link cannot be generated and nothing was executed. A platform admin must set one under Platform admin → External access URL, or finish this operation on the platform page."
	}
	drafts = h.resolveAssistantDrafts(ctx, user, bot.ProjectID, drafts, AssistantApprovalConfirm)
	raw, err := json.Marshal(drafts)
	if err != nil {
		return "\n\nCould not save the operation draft; nothing was executed. Finish it on the platform page."
	}
	lines := make([]string, 0, len(drafts))
	newIssues := 0
	for i, d := range drafts {
		sop, repository := "", ""
		if explicit, def, ok := h.botDraftIssueSOP(bot.ProjectID, d); ok {
			sop = h.botWorkflowName(explicit)
			if explicit == "" {
				sop = "Project default · " + h.botWorkflowName(def)
			}
			repository = h.botDraftRepositoryLabel(bot.ProjectID, botDraftIssueRepository(d))
			newIssues++
		} else if h.botDraftNewIssue(d) && botDraftWithoutSOP(d) {
			sop = "No LOOP"
			repository = h.botDraftRepositoryLabel(bot.ProjectID, botDraftIssueRepository(d))
		}
		line := fmt.Sprintf("%d. %s", i+1, botDraftSummaryLineFor(d, repository, sop))
		if len(d.Warnings) > 0 {
			line += " (note: " + truncateRunes(strings.Join(d.Warnings, "; "), 120) + ")"
		}
		lines = append(lines, line)
	}
	summary := strings.Join(lines, "\n")
	pending := domain.BotPendingDraft{ConfigID: bot.ID, IdentityScope: bot.IdentityScope(), SenderID: item.SenderID, ProjectID: bot.ProjectID, UserID: user.ID, InteractionID: item.ID, Summary: summary, Drafts: string(raw)}
	if issues := h.botDraftNewIssues(bot.ProjectID, drafts); len(issues) == 1 {
		// One new requirement: the chat card offers its LOOP as a selection.
		sop := &domain.BotDraftSOP{Index: issues[0].Index, WorkflowID: issues[0].WorkflowID, DefaultName: issues[0].DefaultWorkflowName, RepositoryID: issues[0].RepositoryID, DefaultRepositoryName: issues[0].DefaultRepositoryName}
		for _, r := range h.botDraftRepositories(bot.ProjectID) {
			if len(sop.Repositories) == botDraftCardSOPLimit {
				break
			}
			sop.Repositories = append(sop.Repositories, domain.BotDraftSOPOption{ID: r.ID, Name: r.Name})
		}
		for _, wf := range h.botDraftWorkflows(bot.ProjectID, issues[0].WorkflowID) {
			if len(sop.Workflows) == botDraftCardSOPLimit {
				break
			}
			sop.Workflows = append(sop.Workflows, domain.BotDraftSOPOption{ID: wf.ID, Name: wf.Name})
		}
		pending.SOP = sop
	}
	saved, err := h.repo.CreateBotPendingDraft(pending, time.Now().UTC())
	if err != nil {
		return "\n\nCould not save the operation draft; nothing was executed. Retry later or finish it on the platform page."
	}
	link := base + "/bot-approve.html#draft=" + saved.ID
	head := "\n\nThese operations run only after you confirm them on the platform (valid for " + fmt.Sprint(int(repo.BotDraftTTL.Minutes())) + " minutes):\n" + summary
	if newIssues > 0 {
		head += "\nOn the confirmation page you can change the repository and LOOP, and choose to start immediately after create."
	}
	if bot.ChannelKind() != domain.BotChannelWeCom {
		// Feishu and DingTalk replies are plain text: the URL stands on
		// its own line so auto-linking does not swallow other characters.
		return head + "\nConfirm these operations on the platform:\n" + link
	}
	return head + "\n[Confirm these operations on the platform](" + link + ")"
}

// botDraftCardSOPLimit caps the LOOPs listed in a chat card selection; the
// platform page lists all of them.
const botDraftCardSOPLimit = 60

// botDraftCardChoices turns the repository and LOOP picked on the chat card
// into the confirmation choices; nil when nothing was picked there. What
// was not picked keeps the model's choice (or the project default).
func botDraftCardChoices(d domain.BotPendingDraft, start bool) []botDraftChoice {
	if d.SOP == nil || (d.Choice == "" && d.RepoChoice == "") {
		return nil
	}
	pick := func(v string) string {
		if v == domain.BotDraftDefaultSOP {
			return ""
		}
		return v
	}
	repository := pick(d.SelectedRepository())
	return []botDraftChoice{{Index: d.SOP.Index, WorkflowID: pick(d.Selected()), RepositoryID: &repository, Start: start}}
}

type botDraftView struct {
	domain.BotPendingDraft
	BotName     string   `json:"botName,omitempty"`
	ProjectName string   `json:"projectName,omitempty"`
	Operations  []string `json:"operations"`
	Results     []string `json:"results,omitempty"`
	// NewIssues are the requirements this draft creates; the user picks
	// their LOOP and whether to start it right after creation.
	NewIssues []botDraftIssue    `json:"newIssues,omitempty"`
	Workflows []botDraftWorkflow `json:"workflows,omitempty"`
	// Repositories are the project's repositories a new requirement may
	// be bound to (the project default is offered separately).
	Repositories []botDraftWorkflow `json:"repositories,omitempty"`
}

type botDraftIssue struct {
	Index int    `json:"index"`
	Title string `json:"title"`
	// WorkflowID is the LOOP the model named; empty means the project
	// default, which is DefaultWorkflowID / DefaultWorkflowName.
	WorkflowID          string `json:"workflowId"`
	DefaultWorkflowID   string `json:"defaultWorkflowId"`
	DefaultWorkflowName string `json:"defaultWorkflowName"`
	// RepositoryID is the repository the model named; empty means the
	// project default repository (DefaultRepositoryName, empty when the
	// project has none).
	RepositoryID          string `json:"repositoryId"`
	DefaultRepositoryID   string `json:"defaultRepositoryId,omitempty"`
	DefaultRepositoryName string `json:"defaultRepositoryName,omitempty"`
}

type botDraftWorkflow struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// botDraftChoice is the user's LOOP choice for one new requirement; an empty
// workflowId selects the project default LOOP.
type botDraftChoice struct {
	Index      int    `json:"index"`
	WorkflowID string `json:"workflowId"`
	// RepositoryID: "" is the project default repository; absent keeps
	// the draft's repository.
	RepositoryID *string `json:"repositoryId,omitempty"`
	Start        bool    `json:"start"`
}

// botDraftIssueWorkflow reports the LOOP a draft creating a new requirement
// binds to: the workflowId the model set, else the project default. Drafts
// that update an existing issue are not new requirements.
func (h *assistantHandlers) botDraftIssueWorkflow(projectID string, d assistantDraft) (string, bool) {
	explicit, def, ok := h.botDraftIssueSOP(projectID, d)
	if explicit != "" {
		return explicit, ok
	}
	return def, ok
}

// botDraftWithoutSOP reports whether the draft saves a requirement that opts
// out of LOOP delivery (sopMode none).
func botDraftWithoutSOP(d assistantDraft) bool {
	if strings.TrimSpace(d.Tool) != "issues_save" {
		return false
	}
	var body struct {
		SOPMode string `json:"sopMode"`
	}
	if len(d.Body) > 0 && json.Unmarshal(d.Body, &body) != nil {
		return false
	}
	return (domain.Issue{SOPMode: body.SOPMode}).WithoutSOP()
}

// botDraftNewIssue reports whether the draft creates a requirement; drafts
// that update an existing issue are not new requirements.
func (h *assistantHandlers) botDraftNewIssue(d assistantDraft) bool {
	if strings.TrimSpace(d.Tool) != "issues_save" {
		return false
	}
	var body map[string]any
	if len(d.Body) > 0 && json.Unmarshal(d.Body, &body) != nil {
		return false
	}
	if id, _ := body["id"].(string); strings.TrimSpace(id) != "" {
		if _, exists := h.repo.Issue(strings.TrimSpace(id)); exists {
			return false
		}
	}
	return true
}

// botDraftIssueSOP returns the LOOP the model named for a new requirement
// (empty when none) and the project default it would otherwise get. A
// requirement without a LOOP has none to choose or to start, so ok is false.
func (h *assistantHandlers) botDraftIssueSOP(projectID string, d assistantDraft) (string, string, bool) {
	if !h.botDraftNewIssue(d) || botDraftWithoutSOP(d) {
		return "", "", false
	}
	var body map[string]any
	_ = json.Unmarshal(d.Body, &body)
	source, _ := body["source"].(string)
	kind, _ := body["kind"].(string)
	explicit, _ := body["workflowId"].(string)
	return strings.TrimSpace(explicit), h.repo.DefaultIssueWorkflow(projectID, source, kind), true
}

func (h *assistantHandlers) botWorkflowName(id string) string {
	if wf, ok := h.repo.Workflow(id); ok && strings.TrimSpace(wf.Name) != "" {
		return wf.Name
	}
	if id == "" {
		return "Unbound"
	}
	return id
}

// botDraftWorkflows lists the LOOPs a requirement of the project may be bound
// to, like the requirement form on the platform: the project's own LOOPs,
// shared LOOPs and the platform generic templates (archived ones excluded),
// plus the current choices. The project default is offered separately.
func (h *assistantHandlers) botDraftWorkflows(projectID string, include ...string) []botDraftWorkflow {
	seen := map[string]bool{}
	out := []botDraftWorkflow{}
	add := func(id, name string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, botDraftWorkflow{ID: id, Name: name})
	}
	generic := []domain.WorkflowDefinition{}
	for _, wf := range h.repo.Workflows() {
		if wf.Status == "archived" {
			continue
		}
		switch {
		case wf.Generic:
			generic = append(generic, wf)
		case wf.ProjectID == projectID || wf.ProjectID == "" || wf.Shared:
			add(wf.ID, wf.Name)
		}
	}
	for _, id := range include {
		add(id, h.botWorkflowName(id))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	for _, wf := range generic {
		add(wf.ID, "Generic · "+wf.Name)
	}
	return out
}

func (h *assistantHandlers) botDraftNewIssues(projectID string, drafts []assistantDraft) []botDraftIssue {
	out := []botDraftIssue{}
	defRepo, defRepoName := h.botDefaultRepository(projectID)
	for i, d := range drafts {
		explicit, def, ok := h.botDraftIssueSOP(projectID, d)
		if !ok {
			continue
		}
		out = append(out, botDraftIssue{Index: i, Title: botDraftSummaryText(d), WorkflowID: explicit, DefaultWorkflowID: def, DefaultWorkflowName: h.botWorkflowName(def), RepositoryID: botDraftIssueRepository(d), DefaultRepositoryID: defRepo, DefaultRepositoryName: defRepoName})
	}
	return out
}

// botDraftIssueRepository is the repository the model set on a new
// requirement draft (repositoryIds first, then repositoryId), or "".
func botDraftIssueRepository(d assistantDraft) string {
	var body map[string]any
	if len(d.Body) == 0 || json.Unmarshal(d.Body, &body) != nil {
		return ""
	}
	if ids, ok := body["repositoryIds"].([]any); ok {
		for _, id := range ids {
			if v, ok := id.(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	v, _ := body["repositoryId"].(string)
	return strings.TrimSpace(v)
}

// botDefaultRepository is the project's default repository and its name.
func (h *assistantHandlers) botDefaultRepository(projectID string) (string, string) {
	project, ok := h.repo.Project(projectID)
	if !ok || strings.TrimSpace(project.DefaultRepositoryID) == "" {
		return "", ""
	}
	id := strings.TrimSpace(project.DefaultRepositoryID)
	return id, h.botRepositoryName(id)
}

func (h *assistantHandlers) botRepositoryName(id string) string {
	if r, ok := h.repo.Repository(id); ok && strings.TrimSpace(r.Name) != "" {
		return r.Name
	}
	return id
}

// botDraftRepositoryLabel describes the repository a new requirement will
// be bound to: the named one, else "Project default · name", else "Unbound"; empty
// when the project has no repository at all.
func (h *assistantHandlers) botDraftRepositoryLabel(projectID, explicit string) string {
	if explicit != "" {
		return h.botRepositoryName(explicit)
	}
	if _, name := h.botDefaultRepository(projectID); name != "" {
		return "Project default · " + name
	}
	if len(h.botDraftRepositories(projectID)) == 0 {
		return ""
	}
	return "Unbound"
}

// botDraftRepositories lists the repositories of the project, by name.
func (h *assistantHandlers) botDraftRepositories(projectID string) []botDraftWorkflow {
	out := []botDraftWorkflow{}
	for _, r := range h.repo.Repositories() {
		if r.ProjectID == projectID {
			name := strings.TrimSpace(r.Name)
			if name == "" {
				name = r.ID
			}
			out = append(out, botDraftWorkflow{ID: r.ID, Name: name})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (h *assistantHandlers) botDraftUser(c *gin.Context) (domain.User, bool) {
	if _, ok := bearerToken(c.Request); ok {
		c.JSON(401, gin.H{"error": "Sign in on the platform web UI to confirm"})
		return domain.User{}, false
	}
	current, ok := h.requestUser(c.Request, false)
	if !ok || current == nil || current.IsGuest || current.ID <= 0 {
		c.JSON(401, gin.H{"error": "Sign in to the platform first"})
		return domain.User{}, false
	}
	user, ok := h.repo.User(current.ID)
	if !ok {
		c.JSON(401, gin.H{"error": "Sign in to the platform first"})
		return domain.User{}, false
	}
	return user, true
}

func (h *assistantHandlers) botDraftView(d domain.BotPendingDraft) botDraftView {
	view := botDraftView{BotPendingDraft: d, Operations: strings.Split(d.Summary, "\n")}
	if bot, err := h.repo.NotificationBot(d.ConfigID); err == nil {
		view.BotName = bot.Name
	}
	if project, ok := h.repo.Project(d.ProjectID); ok {
		view.ProjectName = project.Name
	}
	if d.Result != "" {
		view.Results = strings.Split(d.Result, "\n")
	}
	if d.Status == repo.BotDraftPending {
		var drafts []assistantDraft
		if json.Unmarshal([]byte(d.Drafts), &drafts) == nil {
			view.NewIssues = h.botDraftNewIssues(d.ProjectID, drafts)
			// Start from the LOOP already picked on the chat card.
			for _, choice := range botDraftCardChoices(d, false) {
				for i := range view.NewIssues {
					if view.NewIssues[i].Index == choice.Index {
						view.NewIssues[i].WorkflowID = choice.WorkflowID
						if choice.RepositoryID != nil {
							view.NewIssues[i].RepositoryID = *choice.RepositoryID
						}
					}
				}
			}
			if len(view.NewIssues) > 0 {
				view.Repositories = h.botDraftRepositories(d.ProjectID)
				ids := make([]string, 0, len(view.NewIssues))
				for _, issue := range view.NewIssues {
					ids = append(ids, issue.WorkflowID)
				}
				view.Workflows = h.botDraftWorkflows(d.ProjectID, ids...)
			}
		}
	}
	return view
}

// botDraft serves GET /api/bot-drafts/:id and the confirm/cancel actions.
// Drafts of other users answer 404, like unknown IDs.
func (h *assistantHandlers) botDraft(c *gin.Context) {
	user, ok := h.botDraftUser(c)
	if !ok {
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	now := time.Now().UTC()
	draft, err := h.repo.BotPendingDraft(id, now)
	if err != nil || draft.UserID != user.ID {
		c.JSON(404, gin.H{"error": "Confirmation link is invalid or does not belong to the current account"})
		return
	}
	if c.Request.Method == "GET" {
		c.JSON(200, h.botDraftView(draft))
		return
	}
	if !botBindingSameOrigin(c) {
		c.JSON(403, gin.H{"error": "Use the platform page for this action"})
		return
	}
	if strings.HasSuffix(c.Request.URL.Path, "/cancel") {
		if err := h.repo.CancelBotPendingDraft(id, user.ID, "Cancelled by the user on the platform page", now); err != nil && !errors.Is(err, repo.ErrBotDraftNotPending) {
			respond(c, err)
			return
		}
		draft, _ = h.repo.BotPendingDraft(id, now)
		c.JSON(200, h.botDraftView(draft))
		return
	}
	if draft.Status != repo.BotDraftPending {
		// A repeated click returns the current state.
		c.JSON(200, h.botDraftView(draft))
		return
	}
	var req struct {
		Choices []botDraftChoice `json:"choices"`
	}
	if c.Request.ContentLength != 0 && !decodeLimit(c, &req, 64<<10) {
		return
	}
	current, invalid, err := h.executeBotDraft(c.Request.Context(), user, draft, req.Choices, nil)
	switch {
	case err != nil:
		respond(c, err)
	case invalid != "":
		c.JSON(409, gin.H{"error": "Operation invalidated: " + invalid, "code": "draft_invalidated", "draft": h.botDraftView(current)})
	default:
		c.JSON(200, h.botDraftView(current))
	}
}

// executeBotDraft re-checks and runs a pending draft for user (the platform
// page and the Feishu confirmation card share it). choices set the LOOP of
// new requirements; startAll, when set, starts every new requirement's LOOP.
// A failed re-check cancels the draft and returns the reason in invalid.
func (h *assistantHandlers) executeBotDraft(ctx context.Context, user domain.User, draft domain.BotPendingDraft, choices []botDraftChoice, startAll *bool) (domain.BotPendingDraft, string, error) {
	id := draft.ID
	now := time.Now().UTC()
	invalidate := func(reason string) (domain.BotPendingDraft, string, error) {
		if err := h.repo.CancelBotPendingDraft(id, user.ID, reason, now); err != nil && !errors.Is(err, repo.ErrBotDraftNotPending) && !errors.Is(err, gorm.ErrRecordNotFound) {
			return draft, "", err
		}
		current, _ := h.repo.BotPendingDraft(id, now)
		return current, reason, nil
	}
	bot, err := h.repo.NotificationBot(draft.ConfigID)
	if err != nil || !bot.Enabled || !bot.InteractionEnabled || bot.EffectiveWriteApproval() != domain.BotWriteConfirm {
		return invalidate("Bot is disabled, deleted, or no longer using web confirmation")
	}
	binding, err := h.repo.BotUserBinding(bot.IdentityScope(), draft.SenderID)
	if err != nil || binding.UserID != user.ID {
		return invalidate("Chat account binding was revoked or changed")
	}
	if _, err := h.botExecutionUser(bot, draft.SenderID); err != nil {
		return invalidate(err.Error())
	}
	begun, err := h.repo.BeginBotPendingDraft(id, user.ID, now)
	if errors.Is(err, repo.ErrBotDraftNotPending) {
		return begun, "", nil
	}
	if err != nil {
		return draft, "", err
	}
	finish := func(status, result string) (domain.BotPendingDraft, string, error) {
		if err := h.repo.FinishBotPendingDraft(id, status, result, time.Now().UTC()); err != nil {
			return begun, "", err
		}
		current, _ := h.repo.BotPendingDraft(id, time.Now().UTC())
		return current, "", nil
	}
	var drafts []assistantDraft
	if err := json.Unmarshal([]byte(begun.Drafts), &drafts); err != nil {
		return finish(repo.BotDraftFailed, "Draft content could not be read; nothing was executed")
	}
	for i := range drafts {
		drafts[i].Saved, drafts[i].Auto, drafts[i].SaveError = false, false, ""
	}
	// Apply the LOOP choices of new requirements. Only LOOPs offered on the
	// page are accepted; the frozen draft itself is unchanged.
	start := map[int]bool{}
	sops := map[int]string{}
	repos := map[int]string{}
	newIssues := h.botDraftNewIssues(draft.ProjectID, drafts)
	defaults := map[int]string{}
	for _, issue := range newIssues {
		sops[issue.Index] = issue.WorkflowID
		if issue.WorkflowID == "" {
			sops[issue.Index] = issue.DefaultWorkflowID
		}
		repos[issue.Index] = issue.RepositoryID
		defaults[issue.Index] = issue.DefaultWorkflowID
		if startAll != nil {
			start[issue.Index] = *startAll
		}
	}
	if len(choices) > 0 {
		ids := []string{}
		for _, issue := range newIssues {
			ids = append(ids, issue.WorkflowID)
		}
		allowed := map[string]bool{}
		for _, wf := range h.botDraftWorkflows(draft.ProjectID, ids...) {
			allowed[wf.ID] = true
		}
		for _, choice := range choices {
			current, ok := sops[choice.Index]
			if !ok {
				continue
			}
			wf := strings.TrimSpace(choice.WorkflowID)
			if wf == "" {
				// The project default: drop any LOOP the model named so the
				// platform binds the requirement the usual way.
				wf = defaults[choice.Index]
				if wf != current {
					drafts[choice.Index].Body = setDraftBodyField(drafts[choice.Index].Body, "workflowId", nil)
				}
			} else if !allowed[wf] {
				return finish(repo.BotDraftFailed, "Selected LOOP is not available for this project; nothing was executed")
			} else if wf != current {
				drafts[choice.Index].Body = setDraftBodyField(drafts[choice.Index].Body, "workflowId", wf)
			}
			sops[choice.Index] = wf
			start[choice.Index] = choice.Start
			if choice.RepositoryID == nil {
				continue
			}
			// The repository: "" is the project default (drop what the
			// model set), otherwise one of the project's repositories.
			repository := strings.TrimSpace(*choice.RepositoryID)
			if repository != "" {
				if r, ok := h.repo.Repository(repository); !ok || r.ProjectID != draft.ProjectID {
					return finish(repo.BotDraftFailed, "Selected repository does not belong to this project; nothing was executed")
				}
			}
			if repository != repos[choice.Index] {
				body := setDraftBodyField(drafts[choice.Index].Body, "repositoryIds", nil)
				body = setDraftBodyField(body, "repositoryId", nil)
				body = setDraftBodyField(body, "repositoryBranches", nil)
				if repository != "" {
					body = setDraftBodyField(body, "repositoryIds", []string{repository})
					body = setDraftBodyField(body, "repositoryId", repository)
				}
				drafts[choice.Index].Body = body
			}
			repos[choice.Index] = repository
		}
	}
	// Same preflight and execution as the web assistant: drafts with
	// warnings are not executed. The context is detached so a closed tab or
	// a dropped connection cannot interrupt the writes halfway.
	execCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	execCtx = withBotChatActor(execCtx, bot.ChannelKind(), draft.SenderID, h.botSenderName(bot, draft.SenderID, ""))
	origin, hasOrigin := h.botDraftOrigin(draft)
	if hasOrigin {
		execCtx = withBotStartOrigin(execCtx, origin)
	}
	applied := h.resolveAssistantDrafts(execCtx, user, draft.ProjectID, drafts, AssistantApprovalAuto)
	results := make([]string, 0, len(applied))
	status := repo.BotDraftExecuted
	for i, d := range applied {
		sop, repository := "", ""
		if wf, ok := sops[i]; ok {
			sop = h.botWorkflowName(wf)
			repository = h.botDraftRepositoryLabel(draft.ProjectID, repos[i])
		}
		line := botDraftSummaryLineFor(d, repository, sop)
		switch {
		case d.Saved:
			results = append(results, "Done: "+line)
			if created := botDraftCreatedIssue(d); created != "" && strings.TrimSpace(d.Tool) != "issues_dispatch" {
				h.recordBotOrigin(origin, hasOrigin, created)
			}
			if start[i] {
				if runID, err := h.startBotDraftIssue(execCtx, user, draft.ProjectID, d); err != nil {
					status = repo.BotDraftFailed
					results = append(results, "Not started: "+sop+" ("+truncateRunes(err.Error(), 200)+")")
				} else {
					results = append(results, "Started: "+sop+botRunLabel(runID))
				}
			}
		case d.SaveError != "":
			status = repo.BotDraftFailed
			results = append(results, "Incomplete: "+line+" ("+d.SaveError+")")
		default:
			status = repo.BotDraftFailed
			results = append(results, "Not executed: "+line+" ("+strings.Join(d.Warnings, "; ")+")")
		}
	}
	return finish(status, strings.Join(results, "\n"))
}

// botDraftCardAction handles the buttons of a Feishu confirmation card. Only
// the platform user bound to the sender who asked can use them; the result
// is the chat reply.
func (h *assistantHandlers) botDraftCardAction(ctx context.Context, bot domain.NotificationBot, item domain.BotInteraction) (string, error) {
	user, err := h.botExecutionUser(bot, item.SenderID)
	if err != nil {
		return err.Error(), botinteraction.ErrCardActionDeferred
	}
	now := time.Now().UTC()
	draft, err := h.repo.BotPendingDraft(strings.TrimSpace(item.DeliveryID), now)
	if err != nil || draft.UserID != user.ID || draft.ConfigID != bot.ID || draft.SenderID != item.SenderID {
		return "This operation does not exist, has expired, or was not started by you; nothing was executed.", nil
	}
	if draft.Status != repo.BotDraftPending {
		return botDraftStateReply(draft), nil
	}
	if item.Action == botinteraction.DraftActionCancel {
		if err := h.repo.CancelBotPendingDraft(draft.ID, user.ID, "Cancelled by the user in the chat card", now); err != nil && !errors.Is(err, repo.ErrBotDraftNotPending) {
			return "", err
		}
		return "Cancelled; these operations will not run.", nil
	}
	startAll := item.Action == botinteraction.DraftActionConfirmStart
	current, invalid, err := h.executeBotDraft(ctx, user, draft, botDraftCardChoices(draft, startAll), &startAll)
	if err != nil {
		return "", err
	}
	if invalid != "" {
		return "Operation invalidated: " + invalid + ". Nothing was executed.", nil
	}
	return botDraftStateReply(current), nil
}

// botDraftStateReply describes a draft that is no longer pending.
func botDraftStateReply(d domain.BotPendingDraft) string {
	head := map[string]string{repo.BotDraftExecuted: "Operations executed:", repo.BotDraftFailed: "Some or all operations incomplete:", repo.BotDraftExecuting: "This operation is still running; check the result on the platform shortly.", repo.BotDraftNeedsReview: "This operation was interrupted and needs review; the platform will not re-run it automatically.", repo.BotDraftExpired: "This operation expired and was not executed. Please start again.", repo.BotDraftCancelled: "This operation was cancelled and was not executed."}[d.Status]
	if head == "" {
		head = "This operation's status: " + d.Status
	}
	if d.Result != "" && (d.Status == repo.BotDraftExecuted || d.Status == repo.BotDraftFailed) {
		return head + "\n" + d.Result
	}
	if d.Reason != "" && d.Status == repo.BotDraftCancelled {
		return head + " (" + d.Reason + ")"
	}
	return head
}
