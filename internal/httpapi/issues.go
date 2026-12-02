package httpapi

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/tracker"

	"github.com/gin-gonic/gin"
)

const (
	issueListMaxLimit     = 200
	issueListDefaultLimit = 50
)

type issueListPage struct {
	Items   []issueDeletionView `json:"items"`
	Total   int                 `json:"total"`
	Offset  int                 `json:"offset"`
	Limit   int                 `json:"limit"`
	HasMore bool                `json:"hasMore"`
}

// issuesHandlers rely on tasks (list/details trigger task status synchronization) and stream (initiate clarification).
type issuesHandlers struct {
	*deps
	tasks  *tasksHandlers
	stream *streamHandlers
}

func (h issuesHandlers) importTAPD(c *gin.Context) {
	var req struct {
		ProjectID          string            `json:"projectId"`
		URL                string            `json:"url"`
		WorkflowID         string            `json:"workflowId"`
		RepositoryID       string            `json:"repositoryId"`
		RepositoryIDs      []string          `json:"repositoryIds"`
		BaseBranch         *string           `json:"baseBranch"`
		RepositoryBranches map[string]string `json:"repositoryBranches"`
	}
	if !decode(c, &req) {
		return
	}
	if strings.TrimSpace(req.ProjectID) == "" || strings.TrimSpace(req.URL) == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "projectId and url are required"})
		return
	}
	if _, err := tracker.ParseTAPDStoryURL(req.URL); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if _, ok := h.repo.Project(req.ProjectID); !ok {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "project not found"})
		return
	}
	ids := tapdImportRepositoryIDs(req.RepositoryID, req.RepositoryIDs)
	if len(ids) == 0 {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "Please select at least one code repository"})
		return
	}
	probe := domain.Issue{ProjectID: req.ProjectID, RepositoryIDs: ids, RepositoryID: ids[0], RepositoryBranches: req.RepositoryBranches}
	if req.BaseBranch != nil {
		probe.BaseBranch = *req.BaseBranch
	}
	if err := h.bindIssueRepositories(&probe); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if h.sync == nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "TAPD Synchronization not configured"})
		return
	}
	h.configureSync(h.repo.SyncConfig())
	var fallbackUserID int64
	if current, ok := h.requestUser(c.Request, true); ok {
		fallbackUserID = current.ID
	}
	issue, err := h.sync.ImportTAPDStory(h.repo, req.ProjectID, req.URL, fallbackUserID)
	if err != nil {
		respond(c, err)
		return
	}
	previous := issue
	if err := h.assignIssueWorkflow(&issue, req.WorkflowID); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	h.bindRequirementPlaybook(&issue)
	h.applyTAPDImportRepositories(&issue, previous, probe, req.BaseBranch != nil || req.RepositoryBranches != nil)
	if err := h.bindIssueRepositories(&issue); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	h.invalidateIssueClarifySessionOnRepositoryChange(&issue, previous)
	if err := h.repo.PutIssue(issue); err != nil {
		respond(c, err)
		return
	}
	stored, _ := h.repo.Issue(issue.ID)
	c.JSON(http.StatusOK, stored)
}

// tapdImportRepositoryIDs trims and deduplicates the requested repositories,
// keeping their order. The legacy single repository goes first when it is not
// already listed.
func tapdImportRepositoryIDs(primary string, ids []string) []string {
	out := make([]string, 0, len(ids)+1)
	seen := map[string]bool{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	if id := strings.TrimSpace(primary); id != "" && !seen[id] {
		out = append([]string{id}, out...)
	}
	return out
}

// applyTAPDImportRepositories writes the validated repository selection back
// onto the imported issue. Explicit branches from the request win; otherwise
// branches are inherited from the previously stored issue.
func (h issuesHandlers) applyTAPDImportRepositories(issue *domain.Issue, previous, probe domain.Issue, explicitBranches bool) {
	if explicitBranches || issue.RepositoryID != probe.RepositoryID {
		issue.BaseBranch = probe.BaseBranch
	}
	issue.RepositoryIDs = probe.RepositoryIDs
	issue.RepositoryID = probe.RepositoryID
	if explicitBranches {
		issue.RepositoryBranches = probe.RepositoryBranches
	} else {
		h.inheritIssueRepositoryBranches(issue, previous)
		h.normalizeLegacyIssueBaseBranch(issue)
	}
}

func (h issuesHandlers) issues(c *gin.Context) {
	r := c.Request
	if r.Method == http.MethodGet {
		h.tasks.syncTasks()
		projectID := strings.TrimSpace(c.Query("projectId"))
		if projectID != "" && !h.projectReadable(c, projectID) {
			c.JSON(http.StatusNotFound, gin.H{"error": projectNotFoundMessage})
			return
		}
		items := filterIssues(h.filterIssuesByReadAccess(c, h.repo.Issues()), issueListQuery{
			ProjectID: projectID,
			Status:    strings.TrimSpace(c.Query("status")),
			Source:    strings.TrimSpace(c.Query("source")),
			Q:         strings.TrimSpace(c.Query("q")),
			Assignee:  strings.TrimSpace(c.Query("assignee")),
		})
		if _, ok := c.GetQuery("limit"); !ok {
			views, err := h.issueDeletionViews(items)
			if err != nil {
				respond(c, err)
				return
			}
			c.JSON(200, views)
			return
		}
		limit, err := parseIssueListInt(c.Query("limit"), issueListDefaultLimit)
		if err != nil {
			c.JSON(400, gin.H{"error": "limit must be an integer"})
			return
		}
		if limit < 1 {
			limit = issueListDefaultLimit
		}
		if limit > issueListMaxLimit {
			limit = issueListMaxLimit
		}
		offset := 0
		if raw, exists := c.GetQuery("offset"); exists && strings.TrimSpace(raw) != "" {
			offset, err = parseIssueListInt(raw, 0)
			if err != nil || offset < 0 {
				c.JSON(400, gin.H{"error": "offset must be a non-negative integer"})
				return
			}
		}
		total := len(items)
		if offset > total {
			offset = total
		}
		end := offset + limit
		if end > total {
			end = total
		}
		page := items[offset:end]
		if page == nil {
			page = []domain.Issue{}
		}
		views, err := h.issueDeletionViews(page)
		if err != nil {
			respond(c, err)
			return
		}
		c.JSON(200, issueListPage{Items: views, Total: total, Offset: offset, Limit: limit, HasMore: end < total})
		return
	}
	if r.Method == http.MethodPut || r.Method == http.MethodPost {
		var req issueWriteRequest
		files, ok := decodeIssueWrite(c, &req)
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		if !ok {
			return
		}
		v := req.Issue
		branchesProvided := v.RepositoryBranches != nil
		existing, found := h.repo.Issue(v.ID)
		// Only a conversation workspace records which conversation created a
		// requirement, and deleting that conversation may delete the
		// requirement with it, so a client cannot set or move it.
		v.ConversationSessionID = ""
		if found {
			v.ConversationSessionID = existing.ConversationSessionID
		}
		if !v.Clarification.StartedAt.IsZero() && v.Clarification.StartedAt.After(time.Now().UTC().Add(time.Minute)) {
			c.JSON(http.StatusBadRequest, map[string]string{"error": "Clarify that the start time cannot be later than the current time"})
			return
		}
		if req.TapdID != nil {
			v.TapdID = strings.TrimSpace(*req.TapdID)
		} else if found {
			v.TapdID = existing.TapdID
		}
		if found {
			if !h.requireProjectWriter(c, v.ProjectID, existing.ProjectID) {
				return
			}
			v = mergeIssueEdit(v, existing)
		} else if !h.requireProjectWriter(c, v.ProjectID) {
			return
		}
		if len(files) > 0 && (v.ID != "" || (req.SyncTarget != "" && !strings.EqualFold(req.SyncTarget, "local"))) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Images can only be saved to the platform along with new requirements"})
			return
		}
		// Clients such as the AI assistant echo a fetched issue back. Resending
		// the stored branch is not a new selection, so legacy records holding a
		// shared branch normalize below instead of failing validation.
		if found && req.BaseBranch != nil && strings.TrimSpace(*req.BaseBranch) != "" && strings.TrimSpace(*req.BaseBranch) == strings.TrimSpace(existing.BaseBranch) {
			req.BaseBranch = nil
		}
		// An explicit empty branch restores automatic branch creation; an omitted
		// field preserves the selection on edits made by older clients.
		if req.BaseBranch != nil {
			v.BaseBranch = *req.BaseBranch
			if !branchesProvided {
				v.RepositoryBranches = nil
			}
		}
		if found && req.BaseBranch == nil && !branchesProvided {
			h.inheritIssueRepositoryBranches(&v, existing)
		}
		if found && req.BaseBranch == nil {
			h.normalizeLegacyIssueBaseBranch(&v)
		}
		if !found && v.AssigneeUserID == 0 {
			if current, ok := h.requestUser(c.Request, true); ok && current != nil && current.ID > 0 {
				v.AssigneeUserID = current.ID
			}
		}
		if v.ProjectID == "" || v.Title == "" {
			c.JSON(400, map[string]string{"error": "projectId and title are required"})
			return
		}
		if v.Status == "" {
			v.Status = "backlog"
		}
		if v.Priority == "" {
			v.Priority = "medium"
		}
		if _, ok := h.repo.Project(v.ProjectID); !ok {
			c.JSON(400, map[string]string{"error": "project not found"})
			return
		}
		h.bindRequirementPlaybook(&v)
		if v.AssigneeUserID > 0 {
			if _, ok := h.repo.User(v.AssigneeUserID); !ok {
				c.JSON(400, map[string]string{"error": "assignee must reference an existing user"})
				return
			}
		}
		if err := h.bindIssueRepositories(&v); err != nil {
			c.JSON(400, map[string]string{"error": err.Error()})
			return
		}
		if found {
			h.invalidateIssueClarifySessionOnRepositoryChange(&v, existing)
		}
		if strings.EqualFold(req.SyncTarget, "tapd") && v.Kind == "" {
			v.Kind = "requirement"
		}
		if err := validateManualTapdID(v, req.SyncTarget); err != nil {
			respond(c, err)
			return
		}
		// Clarification is optional: saving a ticket never scores it or starts
		// a round. Binding LOOP or repositories must not invent a status.
		if found {
			keepExistingTrackerBinding(&v, existing)
		} else {
			// Only the server records audit entries for a newly created issue.
			v.Operations = nil
			keepExistingTrackerBinding(&v, domain.Issue{})
		}
		if !found && !repo.IssueBoundToTracker(v) {
			target := strings.ToLower(strings.TrimSpace(req.SyncTarget))
			switch target {
			case "gongfeng", "tapd":
				created, err := h.createIssueOnTracker(v, target)
				if err != nil {
					respond(c, err)
					return
				}
				stored, _ := h.repo.Issue(created.ID)
				if stored.ID != "" {
					h.recordIssueOperation(c, &stored, "create", "Create requirements")
					if err := h.repo.PutIssue(stored); err != nil {
						respond(c, err)
						return
					}
					stored, _ = h.repo.Issue(stored.ID)
				}
				h.writeIssueView(c, 200, stored)
				return
			case "", "local":
				if v.Kind == "" {
					v.Kind = "requirement"
				}
				v.Source = "local"
				v.ExternalRef = nil
			default:
				c.JSON(400, map[string]string{"error": "syncTarget can only be local, gongfeng or tapd"})
				return
			}
		}
		if v.ID == "" {
			v.ID = fmt.Sprintf("issue-%d", time.Now().UnixNano())
		}
		if !found {
			h.recordIssueOperation(c, &v, "create", "Create requirements")
		} else if detail := issueChangeDetail(existing, v); detail != "" {
			h.recordIssueOperation(c, &v, "update", detail)
		}
		var err error
		if len(files) > 0 {
			images, ok := readIssueImages(c, files)
			if !ok {
				return
			}
			err = h.repo.CreateIssueWithImages(v, images)
		} else {
			err = h.repo.PutIssue(v)
		}
		if err != nil {
			respond(c, err)
			return
		}
		stored, _ := h.repo.Issue(v.ID)
		h.writeIssueView(c, 200, stored)
		return
	}
}

// mergeIssueEdit fills fields the editor left empty from the stored issue.
// The editor payload does not round-trip the audit log, so the server copy
// of Operations always wins.
func mergeIssueEdit(v, existing domain.Issue) domain.Issue {
	if v.ProjectID == "" {
		v.ProjectID = existing.ProjectID
	}
	if v.Title == "" {
		v.Title = existing.Title
	}
	if v.LatestTaskID == "" {
		v.LatestTaskID = existing.LatestTaskID
	}
	if v.Source == "" {
		v.Source = existing.Source
	}
	if v.ExternalRef == nil {
		v.ExternalRef = existing.ExternalRef
	}
	if len(v.RepositoryIDs) == 0 && v.RepositoryID == "" {
		v.RepositoryIDs = existing.RepositoryIDs
		v.RepositoryID = existing.RepositoryID
	}
	if v.BaseBranch == "" {
		v.BaseBranch = existing.BaseBranch
	}
	if v.Kind == "" {
		v.Kind = existing.Kind
	}
	if strings.TrimSpace(v.SOPMode) == "" {
		v.SOPMode = existing.SOPMode
	}
	if v.AssigneeID == "" {
		v.AssigneeID = existing.AssigneeID
	}
	if v.AssigneeType == "" {
		v.AssigneeType = existing.AssigneeType
	}
	if v.AssigneeUserID == 0 {
		v.AssigneeUserID = existing.AssigneeUserID
	}
	if v.WorkflowID == "" {
		v.WorkflowID = existing.WorkflowID
	}
	if v.SOPBindings == nil && existing.SOPBindings != nil {
		v.SOPBindings = existing.SOPBindings
	}
	if v.PlaybookID == "" {
		v.PlaybookID = existing.PlaybookID
	}
	if v.Clarification.Status == "" && strings.TrimSpace(v.Clarification.Summary) == "" && len(v.Clarification.History) == 0 {
		v.Clarification = existing.Clarification
	}
	v.Operations = append([]domain.IssueOperation(nil), existing.Operations...)
	return v
}

// validateManualTapdID checks a hand-entered TAPD ID, which only applies to
// platform-native issues.
func validateManualTapdID(v domain.Issue, syncTarget string) error {
	if v.TapdID == "" {
		return nil
	}
	if v.ExternalRef != nil || strings.EqualFold(v.Source, "tapd") || strings.EqualFold(v.Source, "gongfeng") || strings.EqualFold(syncTarget, "tapd") || strings.EqualFold(syncTarget, "gongfeng") {
		return HTTPError{Status: http.StatusBadRequest, Message: "Manual TAPD ID is only used for platform requirements; please use the original external ID for synchronization orders"}
	}
	for _, digit := range v.TapdID {
		if digit < '0' || digit > '9' {
			return HTTPError{Status: http.StatusBadRequest, Message: "TAPD ID can only contain numbers"}
		}
	}
	return nil
}

// issueRoute is one /api/issues/:id sub-resource. Routes are registered with
// Any, so unsupported methods fall back to http.NotFound (404 text/plain).
type issueRoute struct {
	handle  func(issuesHandlers, *gin.Context, domain.Issue)
	methods []string
}

var issueRoutes = map[string]issueRoute{
	"/api/issues/:id":                     {handle: issuesHandlers.issueDetail, methods: []string{http.MethodGet, http.MethodDelete}},
	"/api/issues/:id/images/:imageId":     {handle: issuesHandlers.issueImage, methods: []string{http.MethodGet}},
	"/api/issues/:id/comments":            {handle: issuesHandlers.addIssueComment, methods: []string{http.MethodPost}},
	"/api/issues/:id/runs":                {handle: issuesHandlers.issueRuns, methods: []string{http.MethodGet}},
	"/api/issues/:id/clarification":       {handle: issuesHandlers.submitIssueClarification, methods: []string{http.MethodPost}},
	"/api/issues/:id/chat-clarify":        {handle: issuesHandlers.chatClarifyIssue, methods: []string{http.MethodGet, http.MethodPost}},
	"/api/issues/:id/clarify-models":      {handle: issuesHandlers.clarifyModels, methods: []string{http.MethodGet}},
	"/api/issues/:id/chat-clarify/cancel": {handle: issuesHandlers.cancelChatClarifyIssue, methods: []string{http.MethodPost}},
	"/api/issues/:id/reopen":              {handle: issuesHandlers.reopenIssue, methods: []string{http.MethodPost}},
	"/api/issues/:id/close":               {handle: issuesHandlers.closeIssue, methods: []string{http.MethodPost}},
	"/api/issues/:id/resync-tapd":         {handle: issuesHandlers.resyncTAPDIssue, methods: []string{http.MethodPost}},
	"/api/issues/:id/requirement":         {handle: issuesHandlers.issueRequirement, methods: []string{http.MethodGet}},
	"/api/issues/:id/sops":                {handle: issuesHandlers.issueSOPs, methods: []string{http.MethodGet, http.MethodPut}},
	"/api/issues/:id/dispatch":            {handle: issuesHandlers.dispatchIssueRoute, methods: []string{http.MethodPost}},
}

func (h issuesHandlers) issue(c *gin.Context) {
	issue, ok := h.repo.Issue(c.Param("id"))
	if !ok {
		c.JSON(404, map[string]string{"error": "issue not found"})
		return
	}
	route, ok := issueRoutes[c.FullPath()]
	if !ok || !slices.Contains(route.methods, c.Request.Method) {
		http.NotFound(c.Writer, c.Request)
		return
	}
	if c.Request.Method != http.MethodGet && !h.requireProjectWriter(c, issue.ProjectID) {
		return
	}
	if c.FullPath() == "/api/issues/:id" && c.Request.Method == http.MethodDelete {
		h.deleteIssue(c, issue)
		return
	}
	route.handle(h, c, issue)
}

// Use the account that will execute the clarification. This catalog is only
// available to callers allowed to start the clarification.
func (h issuesHandlers) clarifyModels(c *gin.Context, issue domain.Issue) {
	if !h.requireProjectWriter(c, issue.ProjectID) {
		return
	}
	user, err := h.repo.ResponsibleUser(issue)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	ctx := c.Request.Context()
	catalog := personalCodeBuddyCatalog(ctx, user)
	catalog.Engines = assistantEngineOptions(user, false)
	if user.AssistantDefaults != (domain.AssistantDefaults{}) {
		catalog.Preferences = &user.AssistantDefaults
	}
	models, _ := assistantEngineModels(ctx, user, nil)
	catalog.Models = append(selectableCodeBuddyModels(catalog.Models), models...)
	c.Header("Cache-Control", "private, no-store")
	c.JSON(http.StatusOK, catalog)
}

func actorLabel(user *auth.User) (string, int64) {
	if user == nil {
		return "", 0
	}
	name := strings.TrimSpace(user.LoginName)
	cn := strings.TrimSpace(user.ChineseName)
	switch {
	case name != "" && cn != "":
		return name + "(" + cn + ")", user.ID
	case cn != "":
		return cn, user.ID
	default:
		return name, user.ID
	}
}

// recordIssueOperation appends one audit entry. Actor is always the platform
// account whose permissions were used; a call made for a chat turn also
// records the IM sender that asked for it (see botChatActor).
func (h issuesHandlers) recordIssueOperation(c *gin.Context, issue *domain.Issue, action, detail string) {
	if issue == nil {
		return
	}
	user, _ := h.requestUser(c.Request, true)
	actor, id := actorLabel(user)
	op := domain.IssueOperation{Actor: actor, ActorUserID: id, Action: action, Detail: detail}
	if chat, ok := botChatActorFrom(c.Request.Context()); ok {
		op.ActorChannel, op.ActorSender, op.ActorSenderName = chat.Channel, chat.SenderID, chat.SenderName
	}
	issue.AppendOperation(op)
}

func (h issuesHandlers) appendStoredOperation(c *gin.Context, issueID, action, detail string) (domain.Issue, error) {
	stored, ok := h.repo.Issue(issueID)
	if !ok {
		return domain.Issue{}, fmt.Errorf("issue not found")
	}
	h.recordIssueOperation(c, &stored, action, detail)
	if err := h.repo.PutIssue(stored); err != nil {
		return domain.Issue{}, err
	}
	saved, _ := h.repo.Issue(issueID)
	return saved, nil
}

func issueStatusName(status string) string {
	switch status {
	case "backlog":
		return "To be planned"
	case "todo":
		return "Pending"
	case "in_progress":
		return "in progress"
	case "in_review":
		return "Under review"
	case "done":
		return "succeeded"
	case "closed":
		return "Closed"
	case "blocked":
		return "blocked"
	case "cancelled":
		return "cancelled"
	default:
		if strings.TrimSpace(status) == "" {
			return "not set"
		}
		return status
	}
}

func issueChangeDetail(before, after domain.Issue) string {
	var parts []string
	if before.Status != after.Status && after.Status != "" {
		parts = append(parts, "state"+issueStatusName(before.Status)+" → "+issueStatusName(after.Status))
	}
	if strings.TrimSpace(before.Title) != strings.TrimSpace(after.Title) && strings.TrimSpace(after.Title) != "" {
		parts = append(parts, "title")
	}
	if strings.TrimSpace(before.Description) != strings.TrimSpace(after.Description) {
		parts = append(parts, "describe")
	}
	if before.AssigneeUserID != after.AssigneeUserID || before.AssigneeID != after.AssigneeID {
		parts = append(parts, "Responsible person")
	}
	if before.WorkflowID != after.WorkflowID && after.WorkflowID != "" {
		parts = append(parts, "Associated LOOP")
	}
	if before.TapdID != after.TapdID {
		if after.TapdID == "" {
			parts = append(parts, "Clear statistical association TAPD ID")
		} else {
			parts = append(parts, "Statistical Correlation TAPD ID"+after.TapdID)
		}
	}
	if before.BaseBranch != after.BaseBranch {
		if after.BaseBranch == "" {
			parts = append(parts, "Working branches are automatically created")
		} else {
			parts = append(parts, "Continue an existing work branch"+after.BaseBranch)
		}
	}
	if !maps.Equal(before.RepositoryBranches, after.RepositoryBranches) {
		parts = append(parts, "Each repository continues to develop branches")
	}
	if before.Priority != after.Priority && after.Priority != "" {
		parts = append(parts, "priority")
	}
	return strings.Join(parts, "、")
}

// promoteClarifiedIssueTodo After the clarification is completed, the requirements that have not yet entered the business flow are classified as "todo".
// The status already in the execution link (todo/in_progress/in_review/blocked/done/closed, etc.) will not be downgraded and rewritten.
func promoteClarifiedIssueTodo(issue *domain.Issue) {
	switch strings.ToLower(strings.TrimSpace(issue.Status)) {
	case "", "backlog":
		issue.Status = "todo"
	}
}

const (
	clarificationHeading       = "## LoopForge Clarify conclusion"
	legacyClarificationHeading = "## AgentFlow Clarification Conclusion"
)

func appendClarificationDescription(description, summary string) string {
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return description
	}
	block := clarificationHeading + "\n\n" + summary
	desc := strings.TrimRight(description, " \t\n")
	// Descriptions written before the rename still carry the old heading; replace
	// that block too so a re-clarified issue keeps a single conclusion.
	for _, heading := range []string{clarificationHeading, legacyClarificationHeading} {
		if i := strings.Index(desc, heading); i >= 0 {
			desc = strings.TrimRight(desc[:i], " \t\n")
		}
	}
	if desc == "" {
		return block
	}
	return desc + "\n\n" + block
}

func clarificationComment(issue domain.Issue, summary string) string {
	source := "work item"
	if issue.Source == "gongfeng" {
		source = "Gongfeng Issue"
	} else if issue.Source == "tapd" {
		source = "TAPD Requirements"
	}
	return fmt.Sprintf("%s\n\n%s\n\n---\nSource: %s `%s`, generated by LoopForge based on current description and user responses.", clarificationHeading, strings.TrimSpace(summary), source, issue.ID)
}

func (h issuesHandlers) bindIssueRepositories(v *domain.Issue) error {
	ids := v.EffectiveRepositoryIDs()
	if len(ids) == 0 {
		if project, ok := h.repo.Project(v.ProjectID); ok && strings.TrimSpace(project.DefaultRepositoryID) != "" {
			ids = []string{project.DefaultRepositoryID}
		}
	}
	repositories := make([]domain.Repository, 0, len(ids))
	for _, id := range ids {
		repository, ok := h.repo.Repository(id)
		if !ok || repository.ProjectID != v.ProjectID {
			return fmt.Errorf("repository must belong to issue project")
		}
		repositories = append(repositories, repository)
	}
	if err := normalizeIssueRepositoryBranches(v, repositories); err != nil {
		return err
	}
	if len(ids) > 0 {
		v.RepositoryIDs = ids
		v.RepositoryID = ids[0]
	}
	return nil
}

type issueListQuery struct {
	ProjectID string
	Status    string
	Source    string
	Q         string
	Assignee  string
}

func filterIssues(items []domain.Issue, q issueListQuery) []domain.Issue {
	out := make([]domain.Issue, 0, len(items))
	needle := strings.ToLower(strings.TrimSpace(q.Q))
	for _, item := range items {
		if q.ProjectID != "" && item.ProjectID != q.ProjectID {
			continue
		}
		if !csvContainsFold(q.Status, item.Status) {
			continue
		}
		if !csvContainsFold(q.Source, item.Source) {
			continue
		}
		if q.Assignee != "" && !issueMatchesAssignee(item, q.Assignee) {
			continue
		}
		if q.Q != "" && !issueMatchesQuery(item, needle) {
			continue
		}
		out = append(out, item)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		if out[i].Number != out[j].Number {
			return out[i].Number > out[j].Number
		}
		return out[i].ID > out[j].ID
	})
	return out
}

// issueMatchesAssignee reports whether item matches a non-empty assignee
// filter: "unassigned" (case-insensitive) selects issues with no assignee,
// otherwise the value matches the numeric user ID or the AssigneeID.
func issueMatchesAssignee(item domain.Issue, assignee string) bool {
	if strings.EqualFold(assignee, "unassigned") {
		return item.AssigneeUserID == 0 && strings.TrimSpace(item.AssigneeID) == ""
	}
	if item.AssigneeUserID > 0 && strconv.FormatInt(item.AssigneeUserID, 10) == assignee {
		return true
	}
	return strings.EqualFold(item.AssigneeID, assignee)
}

// issueMatchesQuery reports whether the lower-cased, trimmed needle appears in
// the issue's searchable text or fuzzily matches its title.
func issueMatchesQuery(item domain.Issue, needle string) bool {
	hay := strings.ToLower(item.Title + " " + item.ID + " " + strconv.Itoa(item.Number) + " " + item.RequirementTAPDID())
	if item.ExternalRef != nil {
		hay += " " + strings.ToLower(item.ExternalRef.ExternalID)
	}
	return strings.Contains(hay, needle) || fuzzyIssueTitleMatch(item.Title, needle)
}

func fuzzyIssueTitleMatch(title, query string) bool {
	normalizedTitle := normalizeIssueTitleSearch(title)
	normalizedQuery := normalizeIssueTitleSearch(query)
	if normalizedQuery != "" && strings.Contains(normalizedTitle, normalizedQuery) {
		return true
	}
	tokens := strings.FieldsFunc(query, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
	if len(tokens) == 0 {
		return false
	}
	for _, token := range tokens {
		if normalized := normalizeIssueTitleSearch(token); normalized == "" || !strings.Contains(normalizedTitle, normalized) {
			return false
		}
	}
	return true
}

func normalizeIssueTitleSearch(value string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(value)) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func csvContainsFold(csv, value string) bool {
	csv = strings.TrimSpace(csv)
	if csv == "" {
		return true
	}
	value = strings.ToLower(strings.TrimSpace(value))
	for _, part := range strings.Split(csv, ",") {
		if strings.ToLower(strings.TrimSpace(part)) == value {
			return true
		}
	}
	return false
}

func parseIssueListInt(raw string, defaultVal int) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultVal, nil
	}
	return strconv.Atoi(raw)
}

func keepExistingTrackerBinding(v *domain.Issue, existing domain.Issue) {
	repo.RestoreTrackerBinding(v, existing)
}

func (h issuesHandlers) normalizeIssueSOPBindings(projectID string, in []domain.IssueSOPBinding) ([]domain.IssueSOPBinding, error) {
	return normalizeSOPBindings(h.repo, projectID, in)
}

func normalizeSOPBindings(store *repo.Store, projectID string, in []domain.IssueSOPBinding) ([]domain.IssueSOPBinding, error) {
	bindings := domain.NormalizeSOPBindings(in)
	for i, binding := range bindings {
		if !knownWorkflow(store, binding.WorkflowID) {
			return nil, fmt.Errorf("LOOP %s does not exist", binding.WorkflowID)
		}
		if binding.AssigneeUserID > 0 {
			if _, ok := store.User(binding.AssigneeUserID); !ok {
				return nil, fmt.Errorf("The step owner must be a valid user")
			}
		}
		if wf, ok := store.Workflow(binding.WorkflowID); ok && strings.TrimSpace(wf.ProjectID) != "" && wf.ProjectID != projectID && !wf.Shared && !wf.Generic {
			return nil, fmt.Errorf("LOOP %s does not belong to the current project", binding.WorkflowID)
		}
		bindings[i] = binding
	}
	return bindings, nil
}

func (h issuesHandlers) bindRequirementPlaybook(issue *domain.Issue) {
	if issue == nil || !domain.IsRequirementWorkItem(*issue) || issue.WithoutSOP() {
		return
	}
	project, ok := h.repo.Project(issue.ProjectID)
	if !ok {
		return
	}
	if id := strings.TrimSpace(issue.PlaybookID); id != "" {
		if _, found := project.Playbook(id); !found {
			issue.PlaybookID = ""
		}
	}
	if strings.TrimSpace(issue.PlaybookID) == "" {
		if book, found := project.DefaultPlaybook(); found {
			issue.PlaybookID = book.ID
		}
	}
	book, found := project.Playbook(issue.PlaybookID)
	if !found {
		book, found = project.DefaultPlaybook()
	}
	if !found || len(book.Bindings) == 0 {
		return
	}
	if strings.TrimSpace(issue.WorkflowID) == "" {
		issue.WorkflowID = book.Bindings[0].WorkflowID
	}
}

func (h issuesHandlers) assignIssueWorkflow(issue *domain.Issue, workflowID string) error {
	if issue == nil {
		return nil
	}
	workflowID = strings.TrimSpace(workflowID)
	if workflowID == "" {
		return nil
	}
	if !knownWorkflow(h.repo, workflowID) {
		return fmt.Errorf("workflow not found")
	}
	issue.WorkflowID = workflowID
	return nil
}

func (h issuesHandlers) knownWorkflow(id string) bool {
	return knownWorkflow(h.repo, id)
}

func knownWorkflow(store *repo.Store, id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	if _, ok := store.Workflow(id); ok {
		return true
	}
	return id == repo.DefaultWorkflowID("tapd", "requirement") || id == repo.DefaultWorkflowID("gongfeng", "issue")
}

func (h issuesHandlers) createIssueOnTracker(v domain.Issue, target string) (domain.Issue, error) {
	if v.ID == "" {
		v.ID = fmt.Sprintf("issue-%d", time.Now().UnixNano())
	}
	h.configureSync(h.repo.SyncConfig())
	switch target {
	case "gongfeng":
		if v.RepositoryID == "" {
			return v, fmt.Errorf("Synchronizing to Gongfeng Issue requires binding the code repository first")
		}
		return h.sync.CreateGongfengIssue(h.repo, v)
	case "tapd":
		return h.sync.CreateTAPDStory(h.repo, v)
	default:
		return v, fmt.Errorf("syncTarget must be gongfeng or tapd")
	}
}
