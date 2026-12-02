package httpapi

import (
	"net/http"
	"strings"

	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

const projectNotFoundMessage = "project not found"

// projectReadUnrestricted keeps today's open read model when auth is off or
// the caller is a service token / automation identity without a user.
func (d deps) projectReadUnrestricted(c *gin.Context) bool {
	if !authRequired() {
		return true
	}
	_, ok := d.requestUser(c.Request, true)
	return !ok
}

// projectReadable reports whether the caller may see a project and its nested
// resources. Platform admins, the owner, every member (including viewers) and
// legacy open projects (no owner and no members) keep access. When auth is
// disabled or the request has no user identity, existing projects stay
// readable so MCP tokens, runners and internal jobs keep working. A missing
// project id is never readable.
func (d deps) projectReadable(c *gin.Context, projectID string) bool {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return true
	}
	p, found := d.repo.Project(projectID)
	if !found {
		return false
	}
	if d.projectReadUnrestricted(c) || d.isPlatformAdmin(c.Request) {
		return true
	}
	user, ok := d.requestUser(c.Request, true)
	if !ok {
		return true
	}
	return workbenchProjectAllowsUser(p, user.ID, false)
}

// requireProjectReadable aborts with the same 404 body as a missing project
// so non-members cannot probe existence.
func (d deps) requireProjectReadable(c *gin.Context, projectID string) bool {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return true
	}
	if d.projectReadable(c, projectID) {
		return true
	}
	c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": projectNotFoundMessage})
	return false
}

// visibleProjects keeps only projects the caller may read.
func (d deps) visibleProjects(c *gin.Context, projects []domain.Project) []domain.Project {
	if d.projectReadUnrestricted(c) || d.isPlatformAdmin(c.Request) {
		return projects
	}
	out := make([]domain.Project, 0, len(projects))
	for _, p := range projects {
		if d.projectReadable(c, p.ID) {
			out = append(out, p)
		}
	}
	return out
}

// readableProjectIDSet returns the set of project ids the caller may read.
// When reads are unrestricted the second result is false (no filtering).
func (d deps) readableProjectIDSet(c *gin.Context) (map[string]bool, bool) {
	if d.projectReadUnrestricted(c) || d.isPlatformAdmin(c.Request) {
		return nil, false
	}
	user, ok := d.requestUser(c.Request, true)
	if !ok {
		return nil, false
	}
	set := map[string]bool{}
	for _, p := range d.repo.Projects() {
		if workbenchProjectAllowsUser(p, user.ID, false) {
			set[p.ID] = true
		}
	}
	return set, true
}

// catalogItemReadable keeps empty-project / shared / generic catalog rows
// visible without exposing private projects the caller cannot read.
func (d deps) catalogItemReadable(c *gin.Context, projectID string, shared, generic bool) bool {
	if d.projectReadUnrestricted(c) || d.isPlatformAdmin(c.Request) {
		return true
	}
	projectID = strings.TrimSpace(projectID)
	if projectID == "" || shared || generic {
		return true
	}
	return d.projectReadable(c, projectID)
}

func (d deps) filterProjectsByReadAccess(c *gin.Context, projects []domain.Project) []domain.Project {
	return d.visibleProjects(c, projects)
}

func (d deps) filterRepositoriesByReadAccess(c *gin.Context, items []domain.Repository) []domain.Repository {
	set, filter := d.readableProjectIDSet(c)
	if !filter {
		return items
	}
	out := make([]domain.Repository, 0, len(items))
	for _, item := range items {
		id := strings.TrimSpace(item.ProjectID)
		if id == "" || set[id] {
			out = append(out, item)
		}
	}
	return out
}

func (d deps) filterIssuesByReadAccess(c *gin.Context, items []domain.Issue) []domain.Issue {
	set, filter := d.readableProjectIDSet(c)
	if !filter {
		return items
	}
	out := make([]domain.Issue, 0, len(items))
	for _, item := range items {
		id := strings.TrimSpace(item.ProjectID)
		if id == "" || set[id] {
			out = append(out, item)
		}
	}
	return out
}

func (d deps) filterWorkflowsByReadAccess(c *gin.Context, items []domain.WorkflowDefinition) []domain.WorkflowDefinition {
	set, filter := d.readableProjectIDSet(c)
	if !filter {
		return items
	}
	out := make([]domain.WorkflowDefinition, 0, len(items))
	for _, item := range items {
		if item.Generic || item.Shared || strings.TrimSpace(item.ProjectID) == "" || set[strings.TrimSpace(item.ProjectID)] {
			out = append(out, item)
		}
	}
	return out
}

func (d deps) filterAgentsByReadAccess(c *gin.Context, items []domain.AgentDefinition) []domain.AgentDefinition {
	set, filter := d.readableProjectIDSet(c)
	if !filter {
		return items
	}
	out := make([]domain.AgentDefinition, 0, len(items))
	for _, item := range items {
		if item.Shared || strings.TrimSpace(item.ProjectID) == "" || set[strings.TrimSpace(item.ProjectID)] {
			out = append(out, item)
		}
	}
	return out
}

func (d deps) filterRulesByReadAccess(c *gin.Context, items []domain.RuleDefinition) []domain.RuleDefinition {
	set, filter := d.readableProjectIDSet(c)
	if !filter {
		return items
	}
	out := make([]domain.RuleDefinition, 0, len(items))
	for _, item := range items {
		if item.Shared || strings.TrimSpace(item.ProjectID) == "" || set[strings.TrimSpace(item.ProjectID)] {
			out = append(out, item)
		}
	}
	return out
}

func (d deps) filterSkillsByReadAccess(c *gin.Context, items []domain.SkillDefinition) []domain.SkillDefinition {
	set, filter := d.readableProjectIDSet(c)
	if !filter {
		return items
	}
	out := make([]domain.SkillDefinition, 0, len(items))
	for _, item := range items {
		if item.Shared || strings.TrimSpace(item.ProjectID) == "" || set[strings.TrimSpace(item.ProjectID)] {
			out = append(out, item)
		}
	}
	return out
}

func (d deps) filterSandboxesByReadAccess(c *gin.Context, items []domain.SandboxProfile) []domain.SandboxProfile {
	set, filter := d.readableProjectIDSet(c)
	if !filter {
		return items
	}
	out := make([]domain.SandboxProfile, 0, len(items))
	for _, item := range items {
		if item.Shared || strings.TrimSpace(item.ProjectID) == "" || set[strings.TrimSpace(item.ProjectID)] {
			out = append(out, item)
		}
	}
	return out
}

func (d deps) filterScheduleJobsByReadAccess(c *gin.Context, items []domain.ScheduleJob) []domain.ScheduleJob {
	set, filter := d.readableProjectIDSet(c)
	if !filter {
		return items
	}
	out := make([]domain.ScheduleJob, 0, len(items))
	for _, item := range items {
		id := strings.TrimSpace(item.ProjectID)
		if id == "" || set[id] {
			out = append(out, item)
		}
	}
	return out
}

func (d deps) filterMCPServersByReadAccess(c *gin.Context, items []domain.MCPServerDefinition) []domain.MCPServerDefinition {
	set, filter := d.readableProjectIDSet(c)
	if !filter {
		return items
	}
	out := make([]domain.MCPServerDefinition, 0, len(items))
	for _, item := range items {
		scope := strings.ToLower(strings.TrimSpace(item.Scope))
		id := strings.TrimSpace(item.ProjectID)
		if scope != "project" || id == "" || set[id] {
			out = append(out, item)
		}
	}
	return out
}

func (d deps) filterRunsByReadAccess(c *gin.Context, runs []domain.Run) []domain.Run {
	set, filter := d.readableProjectIDSet(c)
	if !filter {
		return runs
	}
	out := make([]domain.Run, 0, len(runs))
	for _, run := range runs {
		projectID := strings.TrimSpace(run.ExecutionContext.ProjectID)
		if projectID == "" {
			if issue, found := d.repo.Issue(run.ExecutionContext.IssueID); found {
				projectID = strings.TrimSpace(issue.ProjectID)
			}
		}
		if projectID == "" || set[projectID] {
			out = append(out, run)
		}
	}
	return out
}

// restrictAnalyticsFilter scopes collection queries to readable projects.
// A concrete projectId the caller cannot read becomes a 404.
func (d deps) restrictAnalyticsFilter(c *gin.Context, filter *domain.AnalyticsFilter) bool {
	if filter == nil {
		return true
	}
	if id := strings.TrimSpace(filter.ProjectID); id != "" {
		if !d.projectReadable(c, id) {
			c.JSON(http.StatusNotFound, gin.H{"error": projectNotFoundMessage})
			return false
		}
		return true
	}
	set, limited := d.readableProjectIDSet(c)
	if !limited {
		return true
	}
	ids := make([]string, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	filter.ProjectIDs = ids
	return true
}

// projectReadGuard blocks GET/HEAD detail routes for projects the caller
// cannot read. Writes keep their existing 403/404 handlers. Join-request
// creation is a POST and is intentionally not covered. Missing nested ids
// use the same 404 body as unreadable ones so outsiders cannot probe
// existence via distinct error messages.
func (d deps) projectReadGuard() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			c.Next()
			return
		}
		if d.projectReadUnrestricted(c) || d.isPlatformAdmin(c.Request) {
			c.Next()
			return
		}
		path := c.FullPath()
		projectID, missing := d.guardProjectID(c, path)
		if missing {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": projectNotFoundMessage})
			return
		}
		if projectID == "" {
			c.Next()
			return
		}
		if !d.requireProjectReadable(c, projectID) {
			return
		}
		c.Next()
	}
}

// guardProjectID resolves the owning project for a detail route. missing is
// true when the nested resource id does not exist; callers subject to read
// filtering must treat that like an unreadable project (same 404 body).
func (d deps) guardProjectID(c *gin.Context, path string) (projectID string, missing bool) {
	switch {
	case strings.HasPrefix(path, "/api/projects/:id"):
		return strings.TrimSpace(c.Param("id")), false
	case strings.HasPrefix(path, "/api/issues/:id"):
		issue, ok := d.repo.Issue(c.Param("id"))
		if !ok {
			return "", true
		}
		return strings.TrimSpace(issue.ProjectID), false
	case strings.HasPrefix(path, "/api/runs/:id"):
		run, err := d.repo.RunHeader(c.Param("id"))
		if err != nil || run.ID == "" {
			return "", true
		}
		if run.IsPersonalWorkspace() {
			return "", false
		}
		issueProject := ""
		if issue, found := d.repo.Issue(run.ExecutionContext.IssueID); found {
			issueProject = issue.ProjectID
		}
		return domain.RunProjectID(run, issueProject), false
	case path == "/api/repositories/:id":
		repo, ok := d.repo.Repository(c.Param("id"))
		if !ok {
			return "", true
		}
		return strings.TrimSpace(repo.ProjectID), false
	case strings.HasPrefix(path, "/api/workflows/:id"):
		wf, ok := d.repo.Workflow(c.Param("id"))
		if !ok {
			return "", true
		}
		if wf.Generic || wf.Shared || strings.TrimSpace(wf.ProjectID) == "" {
			return "", false
		}
		return strings.TrimSpace(wf.ProjectID), false
	default:
		return "", false
	}
}
