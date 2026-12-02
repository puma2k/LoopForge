package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

type catalogHandlers struct {
	*deps
	notifications *notificationHandlers
}

// canManageProjectRepositories mirrors project settings: only the project
// owner or a platform administrator may change its repositories.
func (h *catalogHandlers) canManageProjectRepositories(c *gin.Context, projectID string) bool {
	if !authRequired() {
		return true
	}
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(401, gin.H{"error": "Please sign in first"})
		return false
	}
	if h.isPlatformAdmin(c.Request) {
		return true
	}
	if project, ok := h.repo.Project(projectID); ok && project.OwnerID == user.ID {
		return true
	}
	c.JSON(403, gin.H{"error": "Only the project Owner or a platform admin can manage project repositories"})
	return false
}

func (h *catalogHandlers) repositories(c *gin.Context) {
	if c.Request.Method == http.MethodGet {
		c.JSON(200, domain.PublicRepositories(h.filterRepositoriesByReadAccess(c, h.repo.Repositories())))
		return
	}
	if c.Request.Method == http.MethodDelete {
		id := strings.TrimSpace(c.Query("id"))
		if id == "" {
			c.JSON(400, map[string]string{"error": "id is required"})
			return
		}
		if existing, ok := h.repo.Repository(id); ok && !h.canManageProjectRepositories(c, existing.ProjectID) {
			return
		}
		if err := h.repo.DeleteRepository(id); err != nil {
			respond(c, err)
			return
		}
		// Clear project default-repository settings that referenced this repository
		for _, p := range h.repo.Projects() {
			if p.DefaultRepositoryID == id {
				p.DefaultRepositoryID = ""
				_ = h.repo.PutProject(p)
			}
		}
		c.JSON(200, map[string]string{"status": "deleted"})
		return
	}
	if c.Request.Method != http.MethodPost && c.Request.Method != http.MethodPut {
		return
	}
	var body struct {
		domain.Repository
		RepoURL string `json:"repoUrl"`
		URL     string `json:"url"`
	}
	if !decode(c, &body) {
		return
	}
	v := body.Repository
	if v.ID == "" {
		v.ID = fmt.Sprintf("repo-%d", time.Now().UnixNano())
	}
	v.ID = strings.TrimSpace(v.ID)
	v.ProjectID = strings.TrimSpace(v.ProjectID)
	v.Name = strings.TrimSpace(v.Name)
	v.GongfengProjectID = strings.TrimSpace(v.GongfengProjectID)
	v.DefaultBranch = strings.TrimSpace(v.DefaultBranch)
	v.WebURL = strings.TrimSpace(v.WebURL)
	v.CloneURL = strings.TrimSpace(v.CloneURL)
	v.IntegrateBranch = domain.NormalizeIntegrateBranch(v.IntegrateBranch)
	existing, exists := h.repo.Repository(v.ID)
	if exists && !h.canManageProjectRepositories(c, existing.ProjectID) {
		return
	}
	if !h.canManageProjectRepositories(c, v.ProjectID) {
		return
	}
	if v.WorkBranchNaming != nil {
		naming, err := repo.NormalizeRepositoryWorkBranchNaming(*v.WorkBranchNaming)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		v.WorkBranchNaming = &naming
	} else if exists {
		v.WorkBranchNaming = existing.WorkBranchNaming
	}
	// localPath copies a directory from the executing host into the task
	// workspace, so only platform administrators may set it.
	if authRequired() && !h.isPlatformAdmin(c.Request) {
		v.LocalPath = ""
		if existing, ok := h.repo.Repository(v.ID); ok {
			v.LocalPath = existing.LocalPath
		}
	}
	primary := strings.TrimSpace(body.RepoURL)
	if primary == "" {
		primary = strings.TrimSpace(body.URL)
	}
	sshReference := primary
	if sshReference == "" {
		sshReference = v.CloneURL
	}
	// An explicitly supplied SSH clone address keeps SSH transport.
	githubShorthand := primary != "" && strings.HasPrefix(strings.TrimPrefix(primary, "git clone "), "github:")
	if v.Provider == domain.RepositoryProviderSSH || (gitwork.IsSSHReference(sshReference) && !githubShorthand) {
		remote, err := gitwork.ParseSSHRemote(sshReference)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		// Repository definitions can be saved before SSH is configured. Actual
		// Git operations validate the user's key and the pinned host keys.
		if body.RepoURL != "" && body.URL != "" {
			if other, err := gitwork.ParseSSHRemote(body.URL); err != nil || other.URL != remote.URL {
				c.JSON(http.StatusBadRequest, gin.H{"error": "repoUrl and url point to different repositories"})
				return
			}
		}
		if !validCLIBaseURL(v.WebURL) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "The repository web URL must be an HTTP(S) address without credentials"})
			return
		}
		v.Provider, v.CloneURL, v.GongfengProjectID = domain.RepositoryProviderSSH, remote.URL, ""
		if v.Name == "" {
			v.Name = strings.TrimSuffix(remote.Path[strings.LastIndex(remote.Path, "/")+1:], ".git")
		}
		if v.DefaultBranch == "" {
			v.DefaultBranch = "main"
		}
		h.saveRepository(c, v)
		return
	}
	// One pasted repository reference (web / SSH / clone / git clone)
	// A generic web Git URL uses Git transport without a hosting adapter.
	reference, cloneCommand := strings.CutPrefix(sshReference, "git clone ")
	reference = strings.ToLower(strings.TrimSpace(reference))
	plainHTTP := strings.HasPrefix(reference, "http://")
	_, knownHost := domain.ParseRepositoryURL(sshReference)
	if v.Provider == domain.RepositoryProviderHTTPS || v.Provider == domain.RepositoryProviderHTTP ||
		plainHTTP && cloneCommand || !knownHost && (plainHTTP || strings.HasPrefix(reference, "https://")) {
		remote, name, err := gitwork.GitHTTPRepositoryURL(sshReference)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		for _, candidate := range []string{body.RepoURL, body.URL, v.CloneURL} {
			if candidate == "" {
				continue
			}
			other, _, err := gitwork.GitHTTPRepositoryURL(candidate)
			if err != nil || other != remote {
				c.JSON(http.StatusBadRequest, gin.H{"error": "Repository URL does not match cloneUrl"})
				return
			}
		}
		if !validCLIBaseURL(v.WebURL) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "The repository web URL must be an HTTP(S) address without credentials"})
			return
		}
		endpoint, _ := gitwork.GitHTTPRemoteEndpoint(remote)
		if (v.Provider == domain.RepositoryProviderHTTPS || v.Provider == domain.RepositoryProviderHTTP) && v.Provider != endpoint.Scheme {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Repository URL does not match the selected HTTP(S) protocol"})
			return
		}
		v.Provider, v.CloneURL, v.GongfengProjectID = endpoint.Scheme, remote, ""
		if v.WebURL == "" {
			v.WebURL = strings.TrimSuffix(remote, ".git")
		}
		if v.Name == "" {
			v.Name = name
		}
		if v.DefaultBranch == "" {
			v.DefaultBranch = "main"
		}
		h.saveRepository(c, v)
		return
	}
	// One pasted repository reference (web / SSH / clone / git clone)
	// is enough. Prefer repoUrl so an SSH paste keeps an SSH clone URL.
	var parsed domain.GongfengRepoInfo
	var parsedOK bool
	for _, candidate := range []string{strings.TrimSpace(body.RepoURL), strings.TrimSpace(body.URL), v.CloneURL, v.WebURL, v.GongfengProjectID} {
		if info, ok := domain.ParseRepositoryURL(candidate); ok {
			parsed, parsedOK = info, true
			break
		}
	}
	// An explicit pasted URL is authoritative. Generated identity/web/clone
	// fields must not silently redirect a correct URL to another repository.
	if primary != "" {
		info, ok := domain.ParseRepositoryURL(primary)
		if !ok {
			c.JSON(400, gin.H{"error": "Provide a complete GitHub, HTTP(S), or Git SSH repository URL"})
			return
		}
		if body.RepoURL != "" && body.URL != "" {
			other, ok := domain.ParseRepositoryURL(body.URL)
			if !ok || other.Project != info.Project {
				c.JSON(400, gin.H{"error": "repoUrl and url point to different repositories"})
				return
			}
		}
		parsed, parsedOK = info, true
		v.GongfengProjectID = info.Project
		v.WebURL = info.WebURL
		v.CloneURL = info.CloneURL
	}
	// A link-shaped project id that fails to parse (github.com, malformed URL)
	// is rejected loudly: storing it as a project path would silently break
	// sync, branching and MR calls. Bare paths and numeric ids stay compatible.
	if v.GongfengProjectID != "" {
		if info, ok := domain.ParseRepositoryURL(v.GongfengProjectID); ok {
			v.GongfengProjectID = info.Project
		} else if info, ok := domain.ParseGongfengRepoURL(v.GongfengProjectID); ok && !strings.ContainsAny(v.GongfengProjectID, ":@") {
			// An explicit legacy project ID is different from a pasted repoUrl.
			v.GongfengProjectID = info.Project
			if !parsedOK {
				parsed, parsedOK = info, true
			}
		} else if !strings.HasPrefix(v.GongfengProjectID, "github:") && !domain.IsSafeGongfengProjectID(v.GongfengProjectID) {
			c.JSON(400, map[string]string{"error": "Unrecognized repository link: provide a valid GitHub repository URL"})
			return
		}
	}
	if parsedOK {
		if v.GongfengProjectID == "" {
			v.GongfengProjectID = parsed.Project
		}
		if v.WebURL == "" {
			v.WebURL = parsed.WebURL
		}
		if v.CloneURL == "" {
			v.CloneURL = parsed.CloneURL
		}
		if v.Name == "" {
			v.Name = parsed.Name
		}
	}
	if v.GongfengProjectID != "" {
		if v.WebURL == "" {
			v.WebURL = "https://" + domain.GongfengRepositoryHost() + "/" + v.GongfengProjectID
		}
		if v.CloneURL == "" {
			v.CloneURL = v.WebURL + ".git"
		}
		if v.Name == "" {
			v.Name = v.GongfengProjectID[strings.LastIndex(v.GongfengProjectID, "/")+1:]
		}
	}
	if v.ProjectID == "" || v.Name == "" || v.GongfengProjectID == "" {
		c.JSON(400, map[string]string{"error": "Provide projectId and GitHub repository URL repoUrl; name and repository id are detected automatically"})
		return
	}
	if strings.HasPrefix(v.GongfengProjectID, "github:") {
		v.Provider = "github"
		if v.DefaultBranch == "" {
			v.DefaultBranch = "main"
		}
	}
	if v.Provider == "" {
		v.Provider = "gongfeng"
	}
	if v.Provider != "gongfeng" && v.Provider != "github" {
		c.JSON(400, map[string]string{"error": "provider must be github or gongfeng"})
		return
	}
	if v.DefaultBranch == "" {
		v.DefaultBranch = "master"
	}
	if domain.URLHasCredentials(v.WebURL) {
		c.JSON(400, map[string]string{"error": "webUrl must not include username, password, or token; remove the part before @"})
		return
	}
	if v.CloneURL != "" {
		if domain.URLHasCredentials(v.CloneURL) {
			c.JSON(400, map[string]string{"error": "cloneUrl must not include username, password, or token; remove the part before @ and set a Git token in personal settings"})
			return
		}
		if err := gitwork.ValidateRemoteURL(v.CloneURL, !authRequired() || h.isPlatformAdmin(c.Request)); err != nil {
			c.JSON(400, map[string]string{"error": "Invalid cloneUrl: " + err.Error()})
			return
		}
	}
	h.saveRepository(c, v)
}

func (h *catalogHandlers) saveRepository(c *gin.Context, v domain.Repository) {
	if _, ok := h.repo.Project(v.ProjectID); !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "project not found"})
		return
	}
	if err := h.repo.PutRepository(v); err != nil {
		respond(c, err)
		return
	}
	stored, _ := h.repo.Repository(v.ID)
	c.JSON(200, domain.PublicRepository(stored))
}

func (h *catalogHandlers) repository(c *gin.Context) {
	repository, ok := h.repo.Repository(c.Param("id"))
	if !ok || !h.projectReadable(c, repository.ProjectID) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}
	c.JSON(http.StatusOK, domain.PublicRepository(repository))
}

func (h *catalogHandlers) agents(c *gin.Context) {
	if c.Request.Method == http.MethodGet {
		agents := h.filterAgentsByReadAccess(c, h.repo.Agents())
		if projectID := strings.TrimSpace(c.Query("projectId")); projectID != "" {
			if !h.projectReadable(c, projectID) {
				c.JSON(http.StatusNotFound, gin.H{"error": projectNotFoundMessage})
				return
			}
			agents = filterAgentsForProject(agents, projectID)
		}
		c.JSON(200, agents)
		return
	}
	if c.Request.Method == http.MethodPut {
		var v domain.AgentDefinition
		if decode(c, &v) && v.ID != "" {
			v.ID, v.ProjectID = strings.TrimSpace(v.ID), strings.TrimSpace(v.ProjectID)
			if existing, ok := h.repo.Agent(v.ID); ok {
				// A role without a project is platform-wide: every project can
				// use it, so only administrators may change it, as for rules
				// and skills (assetWriteGuard).
				if strings.TrimSpace(existing.ProjectID) == "" && !h.requirePlatformAdmin(c) {
					return
				}
				if v.ProjectID == "" {
					v.ProjectID = strings.TrimSpace(existing.ProjectID)
				}
				if existing.ProjectID != "" && existing.ProjectID != v.ProjectID {
					c.JSON(http.StatusConflict, map[string]string{"error": "Role id is already used by another project"})
					return
				}
			} else if err := domain.ValidateResourceID(v.ID); err != nil {
				c.JSON(http.StatusBadRequest, map[string]string{"error": "Role " + err.Error()})
				return
			}
			if v.ProjectID == "" {
				c.JSON(http.StatusBadRequest, map[string]string{"error": "Role requires projectId"})
				return
			}
			if _, ok := h.repo.Project(v.ProjectID); !ok {
				c.JSON(http.StatusNotFound, map[string]string{"error": "project not found"})
				return
			}
			if !h.requireProjectWriter(c, v.ProjectID) {
				return
			}
			if err := validateCatalogAgentExecutor(&v); err != nil {
				c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			if err := domain.ValidateVerificationGates(v.Verification); err != nil {
				c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			existing, hadExisting := h.repo.Agent(v.ID)
			if hadExisting && existing.Shared && !v.Shared && h.sharedScheduleReferences("agent", v.ID) {
				c.JSON(http.StatusConflict, map[string]string{"error": "This role is still referenced by shared jobs and cannot be unshared"})
				return
			}
			if v.Version == 0 {
				v.Version = 1
			}
			if err := h.repo.PutAgentWithSharing(v); err != nil {
				respond(c, err)
				return
			}
			if hadExisting && existing.Prompt != v.Prompt {
				source, note := catalogEditSource(c.Request.Context())
				var uid int64
				if user, ok := h.requestUser(c.Request, true); ok {
					uid = user.ID
				}
				_, _, _ = h.repo.RecordAssetEdit(domain.EvoAssetAgent, v.ID, existing.Prompt, v.Prompt, source, note, uid)
			}
			stored, _ := h.repo.Agent(v.ID)
			c.JSON(200, stored)
		}
	}
}

// requireAgentWriter allows changes to a stored role. Project roles follow
// project write access; platform-wide roles (no project) are shared by every
// project and are limited to platform administrators.
func (h *catalogHandlers) requireAgentWriter(c *gin.Context, agent domain.AgentDefinition) bool {
	if strings.TrimSpace(agent.ProjectID) == "" {
		return h.requirePlatformAdmin(c)
	}
	return h.requireProjectWriter(c, agent.ProjectID)
}

func validateCatalogAgentExecutor(agent *domain.AgentDefinition) error {
	agent.ExecutorID = strings.TrimSpace(agent.ExecutorID)
	agent.Model = strings.TrimSpace(agent.Model)
	agent.Effort = strings.TrimSpace(agent.Effort)
	if agent.ExecutorID == "" {
		if (agent.Model == "" || agent.Model == "default") && agent.Effort == "" {
			agent.Model = ""
			return nil
		}
		// Old API callers could pin a CodeBuddy model or effort using only its ID.
		agent.ExecutorID = "codebuddy"
	}
	executor, ok := repo.BuiltInExecutor(agent.ExecutorID)
	if !ok {
		return fmt.Errorf("Unsupported CLI: %s", agent.ExecutorID)
	}
	return domain.ValidateAgentEffort(agent.Effort, executor.Kind)
}

func filterAgentsForProject(agents []domain.AgentDefinition, projectID string) []domain.AgentDefinition {
	out := make([]domain.AgentDefinition, 0, len(agents))
	for _, agent := range agents {
		owner := strings.TrimSpace(agent.ProjectID)
		if owner == projectID || (owner != "" && agent.Shared) {
			out = append(out, agent)
		}
	}
	return out
}

func (h *catalogHandlers) validateWorkflowAgentScopes(workflow domain.WorkflowDefinition) error {
	return h.repo.ValidateWorkflowAgentScopes(workflow)
}

func (h *catalogHandlers) agent(c *gin.Context) {
	id := c.Param("id")
	current, ok := h.repo.Agent(id)
	if !ok {
		c.JSON(404, map[string]string{"error": "agent not found"})
		return
	}
	if c.Request.Method == http.MethodGet && !h.catalogItemReadable(c, current.ProjectID, current.Shared, false) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "agent not found"})
		return
	}
	if c.Request.Method != http.MethodGet && c.FullPath() != "/api/agents/:id/clone" && !h.requireAgentWriter(c, current) {
		return
	}
	switch c.FullPath() {
	case "/api/agents/:id":
		if c.Request.Method == http.MethodDelete {
			v, _ := h.repo.Agent(id)
			if v.Shared {
				c.JSON(http.StatusConflict, map[string]string{"error": "A shared role cannot be deleted; unshare it first"})
				return
			}
			if referencing := h.repo.WorkflowNamesUsingAgent(v); len(referencing) > 0 {
				c.JSON(http.StatusConflict, map[string]string{"error": fmt.Sprintf("Role is still referenced by %d workflows (%s); remove the references first", len(referencing), strings.Join(referencing, ", "))})
				return
			}
			if err := h.repo.DeleteAgent(id); err != nil {
				respond(c, err)
				return
			}
			c.Status(http.StatusNoContent)
			return
		}
		v, _ := h.repo.Agent(id)
		c.JSON(200, v)
	case "/api/agents/:id/revisions":
		c.JSON(200, h.repo.Revisions("agent", id))
	case "/api/agents/:id/revisions/:rev":
		revision, ok := h.repo.Revision(c.Param("rev"))
		if !ok || revision.Kind != "agent" || revision.EntityID != id {
			c.JSON(http.StatusNotFound, map[string]string{"error": "agent revision not found"})
			return
		}
		c.JSON(http.StatusOK, revision)
	case "/api/agents/:id/revisions/:rev/restore":
		revision, ok := h.repo.Revision(c.Param("rev"))
		if !ok || revision.Kind != "agent" || revision.EntityID != id {
			c.JSON(http.StatusBadRequest, map[string]string{"error": "agent revision not found"})
			return
		}
		var restored domain.AgentDefinition
		if json.Unmarshal(revision.Payload, &restored) != nil {
			c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid agent revision"})
			return
		}
		if current.Shared && !restored.Shared && h.sharedScheduleReferences("agent", id) {
			c.JSON(http.StatusConflict, map[string]string{"error": "This role is still referenced by shared jobs and cannot be unshared"})
			return
		}
		stored, err := h.repo.RestoreAgentRevision(c.Param("rev"))
		if err != nil {
			respond(c, err)
			return
		}
		c.JSON(200, stored)
	case "/api/agents/:id/clone":
		var req struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			ProjectID string `json:"projectId"`
		}
		if !decode(c, &req) {
			return
		}
		if req.ID == "" || req.Name == "" {
			c.JSON(400, map[string]string{"error": "id and name are required"})
			return
		}
		if _, exists := h.repo.Agent(req.ID); !exists {
			if err := domain.ValidateResourceID(req.ID); err != nil {
				c.JSON(http.StatusBadRequest, map[string]string{"error": "Role " + err.Error()})
				return
			}
		}
		v := current
		targetProject := strings.TrimSpace(req.ProjectID)
		if _, ok := h.repo.Project(targetProject); !ok {
			c.JSON(http.StatusNotFound, map[string]string{"error": "project not found"})
			return
		}
		if !h.requireProjectWriter(c, targetProject) {
			return
		}
		if taken, exists := h.repo.Agent(req.ID); exists && !h.requireAgentWriter(c, taken) {
			return
		}
		userID := int64(0)
		if user, ok := h.requestUser(c.Request, true); ok {
			userID = user.ID
		}
		sourceWritable := h.projectWriterAllowed(c, v.ProjectID, userID)
		if !v.Shared && !sourceWritable {
			project, ok := h.repo.Project(v.ProjectID)
			if !ok || userID <= 0 || !slices.ContainsFunc(project.Members, func(member domain.ProjectMember) bool {
				return member.UserID == userID
			}) {
				c.JSON(http.StatusForbidden, gin.H{"error": "Not allowed to copy an unshared role from the source project"})
				return
			}
		}
		if v.Shared && sourceWritable {
			if err := h.shareAgentAssets(v); err != nil {
				respond(c, err)
				return
			}
		}
		mcpServers, err := h.cloneAgentMCPServers(v.MCPServers, targetProject, userID, func(projectID string) bool {
			_, exists := h.repo.Project(projectID)
			return exists && h.projectWriterAllowed(c, projectID, userID)
		})
		if err != nil {
			if errors.Is(err, errPersonalMCPCloneRequiresLogin) {
				c.JSON(http.StatusUnauthorized, gin.H{"error": err.Error()})
			} else {
				respondMCPWriteError(c, err)
			}
			return
		}
		v.ID, v.Name = req.ID, req.Name
		v.ProjectID = targetProject
		v.MCPServers = mcpServers
		v.Shared = false
		v.Version = 1
		v.UpdatedAt = time.Time{}
		if err := h.repo.PutAgent(v); err != nil {
			respond(c, err)
			return
		}
		stored, _ := h.repo.Agent(v.ID)
		c.JSON(201, stored)
	default:
		c.Status(http.StatusNotFound)
	}
}

func (h *catalogHandlers) shareAgentAssets(agent domain.AgentDefinition) error {
	return h.repo.ShareAgentAssets(agent)
}

var errPersonalMCPCloneRequiresLogin = errors.New("Sign in before copying a role that includes personal MCP servers")

func (h *catalogHandlers) cloneAgentMCPServers(ids []string, projectID string, userID int64, canCopyProject func(string) bool) ([]string, error) {
	out := make([]string, 0, len(ids))
	var changes []repo.MCPServerChange
	for _, id := range ids {
		source, ok := h.repo.MCPServer(id)
		if !ok {
			continue
		}
		switch source.Scope {
		case "personal":
			if userID <= 0 {
				return nil, errPersonalMCPCloneRequiresLogin
			}
			if source.OwnerUserID == userID {
				out = append(out, source.ID)
			}
			continue
		case "project":
			if source.ProjectID == projectID {
				out = append(out, source.ID)
				continue
			}
		default:
			continue
		}
		if source.MarketID != "" {
			servers := h.repo.MCPServers()
			index := slices.IndexFunc(servers, func(existing domain.MCPServerDefinition) bool {
				return existing.Scope == "project" && existing.ProjectID == projectID && existing.MarketID == source.MarketID
			})
			if index >= 0 {
				out = append(out, servers[index].ID)
				continue
			}
		}
		if !canCopyProject(source.ProjectID) {
			// A market entry carries no project settings. Install it from
			// the catalog when the source project's copy is not readable.
			if source.MarketID != "" {
				if installed, _, err := installMarketMCP(h.repo, source.MarketID, projectID); err == nil {
					if !slices.Contains(out, installed.ID) {
						out = append(out, installed.ID)
					}
				} else if !errors.Is(err, errMCPMarketItemMissing) {
					return nil, err
				}
			}
			continue
		}
		source.ID = destinationMCPInstallID(h.repo, h.mcpInstallIDKey(), "clone-"+source.ID, "project", projectID)
		if slices.Contains(out, source.ID) {
			continue
		}
		if _, exists := h.repo.MCPServer(source.ID); !exists {
			source.ProjectID, source.OwnerUserID = projectID, 0
			changes = append(changes, repo.MCPServerChange{Definition: source})
		}
		out = append(out, source.ID)
	}
	if len(changes) > 0 {
		if _, err := h.repo.SaveMCPServers(changes...); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// normalizeGlobalRule keeps workflow bindings only while the rule is global.
// Each id must be a LOOP this project can run: its own, a shared LOOP, or a
// generic template. Turning the switch off drops the bindings.
func normalizeGlobalRule(st *repo.Store, v *domain.RuleDefinition) error {
	if v == nil {
		return nil
	}
	if !v.Global {
		v.WorkflowIDs = nil
		return nil
	}
	seen := map[string]struct{}{}
	ids := make([]string, 0, len(v.WorkflowIDs))
	for _, raw := range v.WorkflowIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		wf, ok := st.Workflow(id)
		if !ok {
			return fmt.Errorf("LOOP %q does not exist", id)
		}
		if !wf.Generic && wf.ProjectID != v.ProjectID && !wf.Shared {
			return fmt.Errorf("LOOP %q does not belong to the current project", id)
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	v.WorkflowIDs = ids
	return nil
}

func (h *catalogHandlers) rules(c *gin.Context) {
	if c.Request.Method == http.MethodGet {
		items := h.filterRulesByReadAccess(c, h.repo.Rules())
		if projectID := strings.TrimSpace(c.Query("projectId")); projectID != "" {
			if !h.projectReadable(c, projectID) {
				c.JSON(http.StatusNotFound, gin.H{"error": projectNotFoundMessage})
				return
			}
			items = filterOwnedByProject(items, projectID, func(item domain.RuleDefinition) string { return item.ProjectID })
		}
		c.JSON(200, items)
		return
	}
	if c.Request.Method == http.MethodDelete {
		h.deleteCatalogAsset(c, "rule", "rule not found", func(id string) (bool, bool) {
			item, ok := h.repo.Rule(id)
			return item.Shared, ok
		}, func(id string) []string { return h.agentNamesReferencing("rule", id) }, "role", h.repo.DeleteRule)
		return
	}
	if c.Request.Method == http.MethodPut {
		var v domain.RuleDefinition
		if decode(c, &v) {
			v.ID, v.ProjectID = strings.TrimSpace(v.ID), strings.TrimSpace(v.ProjectID)
			if v.ID == "" || v.Name == "" || v.ProjectID == "" {
				c.JSON(400, map[string]string{"error": "id, name and projectId are required"})
				return
			}
			if _, ok := h.repo.Project(v.ProjectID); !ok {
				c.JSON(404, map[string]string{"error": "project not found"})
				return
			}
			existing, hadExisting := h.repo.Rule(v.ID)
			if hadExisting && existing.ProjectID != "" && existing.ProjectID != v.ProjectID {
				c.JSON(409, map[string]string{"error": "rule id is already used by another project"})
				return
			} else if hadExisting && existing.Shared && !v.Shared && h.sharedAgentReferences("rule", v.ID) {
				c.JSON(409, map[string]string{"error": "This rule is still referenced by shared roles and cannot be unshared"})
				return
			}
			if err := normalizeGlobalRule(h.repo, &v); err != nil {
				c.JSON(400, map[string]string{"error": err.Error()})
				return
			}
			if err := h.repo.PutRule(v); err != nil {
				respond(c, err)
				return
			}
			if hadExisting && existing.Content != v.Content {
				source, note := catalogEditSource(c.Request.Context())
				var uid int64
				if user, ok := h.requestUser(c.Request, true); ok {
					uid = user.ID
				}
				_, _, _ = h.repo.RecordAssetEdit(domain.EvoAssetRule, v.ID, existing.Content, v.Content, source, note, uid)
			}
			respond(c, nil)
		}
	}
}
func (h *catalogHandlers) skills(c *gin.Context) {
	if c.Request.Method == http.MethodGet {
		items := h.filterSkillsByReadAccess(c, h.repo.Skills())
		if projectID := strings.TrimSpace(c.Query("projectId")); projectID != "" {
			if !h.projectReadable(c, projectID) {
				c.JSON(http.StatusNotFound, gin.H{"error": projectNotFoundMessage})
				return
			}
			items = filterOwnedByProject(items, projectID, func(item domain.SkillDefinition) string { return item.ProjectID })
		}
		c.JSON(200, items)
		return
	}
	if c.Request.Method == http.MethodDelete {
		h.deleteCatalogAsset(c, "skill", "skill not found", func(id string) (bool, bool) {
			item, ok := h.repo.Skill(id)
			return item.Shared, ok
		}, func(id string) []string { return h.agentNamesReferencing("skill", id) }, "role", h.repo.DeleteSkill)
		return
	}
	if c.Request.Method == http.MethodPut {
		var v domain.SkillDefinition
		if decode(c, &v) {
			v.ID, v.ProjectID = strings.TrimSpace(v.ID), strings.TrimSpace(v.ProjectID)
			if v.ID == "" || v.Name == "" || v.ProjectID == "" {
				c.JSON(400, map[string]string{"error": "id, name and projectId are required"})
				return
			}
			if _, ok := h.repo.Project(v.ProjectID); !ok {
				c.JSON(404, map[string]string{"error": "project not found"})
				return
			}
			existing, ok := h.repo.Skill(v.ID)
			if ok && existing.ProjectID != "" && existing.ProjectID != v.ProjectID {
				c.JSON(409, map[string]string{"error": "skill id is already used by another project"})
				return
			} else if ok && existing.Shared && !v.Shared && (h.sharedAgentReferences("skill", v.ID) || h.sharedScheduleReferences("skill", v.ID)) {
				c.JSON(409, map[string]string{"error": "This skill is still referenced by shared roles or shared jobs and cannot be unshared"})
				return
			}
			// Metadata updates preserve stored files and their source.
			if ok {
				v.FileRefs = existing.FileRefs
				v.Files = existing.Files
				v.Content = existing.Content
				v.Source = existing.Source
				respond(c, h.repo.PutSkill(v))
				return
			}
			v.Files = nil
			v.Source = nil
			err := h.repo.CreateSkill(v)
			if errors.Is(err, repo.ErrSkillExists) {
				c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
				return
			}
			respond(c, err)
		}
	}
}

func (h *catalogHandlers) sharedAgentReferences(kind, id string) bool {
	for _, agent := range h.repo.Agents() {
		if !agent.Shared {
			continue
		}
		refs := agent.Rules
		if kind == "skill" {
			refs = agent.Skills
		}
		if slices.Contains(refs, id) {
			return true
		}
	}
	return false
}

func (h *catalogHandlers) sharedScheduleReferences(kind, id string) bool {
	items, err := h.repo.SharedScheduleTasks()
	if err != nil {
		return true
	}
	for _, latest := range items {
		versions, err := h.repo.SharedScheduleVersions(latest.ID)
		if err != nil {
			return true
		}
		for _, item := range versions {
			if item.HasAsset(kind, id) {
				return true
			}
		}
	}
	return false
}

func (h *catalogHandlers) deleteCatalogAsset(c *gin.Context, kind, notFound string, lookup func(id string) (shared bool, ok bool), refs func(id string) []string, refKind string, del func(id string) error) {
	id := strings.TrimSpace(c.Query("id"))
	if id == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "id is required"})
		return
	}
	shared, ok := lookup(id)
	if !ok {
		c.JSON(http.StatusNotFound, map[string]string{"error": notFound})
		return
	}
	if kind == "sandbox" && (id == "local" || id == repo.GenericDockerSandboxID) {
		c.JSON(http.StatusConflict, map[string]string{"error": fmt.Sprintf("Built-in sandbox %s cannot be deleted", id)})
		return
	}
	if shared {
		c.JSON(http.StatusConflict, map[string]string{"error": fmt.Sprintf("A shared %s cannot be deleted; unshare it first", kind)})
		return
	}
	if names := refs(id); len(names) > 0 {
		c.JSON(http.StatusConflict, map[string]string{"error": fmt.Sprintf("%s is still referenced by %d %s (%s); remove the references first", kind, len(names), refKind, strings.Join(names, ", "))})
		return
	}
	if err := del(id); err != nil {
		respond(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *catalogHandlers) agentNamesReferencing(kind, id string) []string {
	var names []string
	for _, agent := range h.repo.Agents() {
		refs := agent.Rules
		if kind == "skill" {
			refs = agent.Skills
		}
		for _, ref := range refs {
			if ref == id {
				names = append(names, agent.Name)
				break
			}
		}
	}
	return names
}

func (h *catalogHandlers) workflowNamesReferencingSandbox(id string) []string {
	var names []string
	for _, workflow := range h.repo.Workflows() {
		if workflow.SandboxProfileID == id {
			names = append(names, workflow.Name)
		}
	}
	return names
}

func (h *catalogHandlers) executors(c *gin.Context) {
	c.JSON(200, repo.BuiltInExecutors())
}
func (h *catalogHandlers) sandboxes(c *gin.Context) {
	if c.Request.Method == http.MethodGet {
		items := h.filterSandboxesByReadAccess(c, h.repo.Sandboxes())
		if projectID := strings.TrimSpace(c.Query("projectId")); projectID != "" {
			if !h.projectReadable(c, projectID) {
				c.JSON(http.StatusNotFound, gin.H{"error": projectNotFoundMessage})
				return
			}
			items = filterEnvironmentAssets(items, projectID, func(item domain.SandboxProfile) (string, bool) { return item.ProjectID, item.Shared })
		}
		c.JSON(200, items)
		return
	}
	if c.Request.Method == http.MethodDelete {
		h.deleteCatalogAsset(c, "sandbox", "sandbox not found", func(id string) (bool, bool) {
			item, ok := h.repo.Sandbox(id)
			return item.Shared, ok
		}, func(id string) []string { return h.workflowNamesReferencingSandbox(id) }, "workflow", h.repo.DeleteSandbox)
		return
	}
	if c.Request.Method == http.MethodPut {
		var v domain.SandboxProfile
		if decode(c, &v) {
			v.ID, v.ProjectID = strings.TrimSpace(v.ID), strings.TrimSpace(v.ProjectID)
			reserved, err := h.repo.IsReservedSandboxID(v.ID)
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}
			existing, exists := h.repo.Sandbox(v.ID)
			if reserved {
				// The built-in profile exposes a synthetic platform owner.
				if v.ProjectID == "" {
					v.ProjectID = existing.ProjectID
				}
			} else if err := h.validateEnvironmentAsset(v.ID, v.Name, v.ProjectID, "sandbox"); err != nil {
				respond(c, err)
				return
			}
			if exists && existing.ProjectID != "" && existing.ProjectID != v.ProjectID {
				c.JSON(http.StatusConflict, map[string]string{"error": "Sandbox id is already used by another project"})
				return
			}
			if !v.Shared && (reserved || exists && existing.Shared && h.sharedWorkflowUsesSandbox(v.ID)) {
				c.JSON(http.StatusConflict, map[string]string{"error": "This sandbox is still referenced by shared LOOPs and cannot be unshared"})
				return
			}
			respond(c, h.repo.PutSandbox(v))
		}
	}
}

func filterEnvironmentAssets[T any](items []T, projectID string, scope func(T) (string, bool)) []T {
	out := make([]T, 0, len(items))
	for _, item := range items {
		owner, shared := scope(item)
		if owner == projectID || shared {
			out = append(out, item)
		}
	}
	return out
}

// filterOwnedByProject keeps only items owned by projectID. Unlike
// filterEnvironmentAssets it does not admit shared items from other projects.
// The result is never nil so list endpoints keep returning [] instead of null.
func filterOwnedByProject[T any](items []T, projectID string, owner func(T) string) []T {
	out := make([]T, 0, len(items))
	for _, item := range items {
		if owner(item) == projectID {
			out = append(out, item)
		}
	}
	return out
}

func (h *catalogHandlers) validateEnvironmentAsset(id, name, projectID, kind string) error {
	if id == "" || strings.TrimSpace(name) == "" || projectID == "" {
		return fmt.Errorf("%s requires id, name, and projectId", kind)
	}
	if _, ok := h.repo.Project(projectID); !ok {
		return fmt.Errorf("Project does not exist")
	}
	return nil
}

func (h *catalogHandlers) sharedWorkflowUsesSandbox(id string) bool {
	for _, workflow := range h.repo.Workflows() {
		if workflow.Shared && workflow.SandboxProfileID == id {
			return true
		}
	}
	return false
}
func (h *catalogHandlers) workflows(c *gin.Context) {
	if c.Request.Method == http.MethodGet {
		projectID := strings.TrimSpace(c.Query("projectId"))
		needle := strings.ToLower(strings.TrimSpace(c.Query("q")))
		all := h.filterWorkflowsByReadAccess(c, h.repo.Workflows())
		if projectID != "" && !h.projectReadable(c, projectID) {
			c.JSON(http.StatusNotFound, gin.H{"error": projectNotFoundMessage})
			return
		}
		if projectID == "" && needle == "" {
			c.JSON(200, all)
			return
		}
		out := make([]domain.WorkflowDefinition, 0, len(all))
		for _, wf := range all {
			if projectID != "" && wf.ProjectID != projectID && !wf.Generic {
				continue
			}
			if needle != "" && !strings.Contains(strings.ToLower(wf.ID+" "+wf.Name+" "+wf.Description), needle) {
				continue
			}
			out = append(out, wf)
		}
		c.JSON(200, out)
		return
	}
	if c.Request.Method == http.MethodPut {
		var v domain.WorkflowDefinition
		if decode(c, &v) && v.ID != "" {
			needsNotificationAccess := len(v.Notifications) > 0
			for _, node := range v.Nodes {
				if len(node.Notifications) > 0 {
					needsNotificationAccess = true
				}
			}
			projectID := v.ProjectID
			previousProjectID := ""
			if previous, exists := h.repo.Workflow(v.ID); exists {
				previousProjectID = previous.ProjectID
				if (needsNotificationAccess || len(previous.Notifications) > 0) && !h.notifications.access(c, previous.ProjectID, true) {
					return
				}
				if projectID == "" {
					projectID = previous.ProjectID
				}
				if len(previous.Notifications) > 0 {
					needsNotificationAccess = true
				}
				for _, node := range previous.Nodes {
					if len(node.Notifications) > 0 {
						needsNotificationAccess = true
					}
				}
			}
			if needsNotificationAccess && !h.notifications.access(c, projectID, true) {
				return
			}
			if !h.requireProjectWriter(c, v.ProjectID, previousProjectID) {
				return
			}
			if previous, exists := h.repo.Workflow(v.ID); exists && previous.Shared && !v.Shared && h.sharedScheduleReferences("sop", v.ID) {
				c.JSON(http.StatusConflict, map[string]string{"error": "This LOOP is still referenced by shared jobs and cannot be unshared"})
				return
			}

			if id := v.Preview.SelectedExecutorID(); v.Preview.Static() && id != "" {
				if _, supported := repo.BuiltInExecutor(id); !supported {
					c.JSON(http.StatusBadRequest, gin.H{"error": "Frontend preview uses an unsupported CLI: " + id})
					return
				}
			}
			if err := domain.ValidateWorkflowPreparation(v); err != nil {
				c.JSON(400, gin.H{"error": err.Error()})
				return
			}
			if err := domain.ValidateWorkflowMetricStages(v); err != nil {
				c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			if !h.validateWorkflowProjectCredentials(c, v) {
				return
			}
			if _, generic := h.repo.GenericTemplateByWorkflow(v.ID); generic {
				if !h.isPlatformAdmin(c.Request) {
					c.JSON(http.StatusConflict, map[string]string{"error": "Generic templates are read-only; copy to this project before editing"})
					return
				}
				if _, ok := h.requireWorkflowSandbox(c, v); !ok {
					return
				}
				v, err := domain.AttachPreviewBuild(v)
				if err != nil {
					c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
					return
				}
				stored, err := h.repo.UpdateGenericWorkflow(v)
				if err != nil {
					respondWorkflowSaveError(c, err)
					return
				}
				c.JSON(200, stored)
				return
			}
			if err := h.validateWorkflowAgentScopes(v); err != nil {
				c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			v, err := domain.AttachPreviewBuild(v)
			if err != nil {
				c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			if err := h.repo.ValidateWorkflowSharing(v); err != nil {
				c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			if v.Version == 0 {
				v.Version = 1
			}
			// A payload that already carries a revision is an update. PutWorkflow
			// treats a missing row as a create, which would resurrect a deleted
			// LOOP from a stale editor tab (and, with no projectId left on the
			// payload, list it in the shared catalog). Brand-new templates are
			// saved with revision 0. Internal callers may still seed a row with
			// a revision; only this client save is rejected.
			if v.Revision > 0 {
				if _, exists := h.repo.Workflow(v.ID); !exists {
					c.JSON(http.StatusConflict, map[string]string{"error": fmt.Sprintf("workflow %s not found", v.ID)})
					return
				}
			}
			if err := h.repo.PutWorkflow(v); err != nil {
				respondWorkflowSaveError(c, err)
				return
			}
			stored, _ := h.repo.Workflow(v.ID)
			c.JSON(200, stored)
		}
	}
}

// requireWorkflowSandbox validates a fixed sandbox: id is required and the profile must exist.
// On failure a 400 response is already written; the caller should return immediately.
func (h *catalogHandlers) requireWorkflowSandbox(c *gin.Context, wf domain.WorkflowDefinition) (domain.SandboxProfile, bool) {
	if wf.AutoSelectSandbox {
		return domain.SandboxProfile{}, true
	}
	if strings.TrimSpace(wf.SandboxProfileID) == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "workflow sandboxProfileId is required"})
		return domain.SandboxProfile{}, false
	}
	profile, exists := h.repo.Sandbox(wf.SandboxProfileID)
	if !exists {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "sandbox profile not found"})
		return domain.SandboxProfile{}, false
	}
	return profile, true
}

// respondWorkflowSaveError maps LOOP save failures: version conflicts -> 409, others via respond.
func respondWorkflowSaveError(c *gin.Context, err error) {
	if strings.Contains(err.Error(), "revision conflict") {
		c.JSON(http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	respond(c, err)
}

func (h *catalogHandlers) workflow(c *gin.Context) {
	id := c.Param("id")
	// Generic template ids are reserved: the built-in catalog always wins so a
	// legacy store row with the same id can never shadow the template.
	v, ok := h.repo.Workflow(id)
	if !ok {
		c.JSON(404, map[string]string{"error": "workflow not found"})
		return
	}
	if c.Request.Method != http.MethodGet && workflowHasNotifications(v) && !h.notifications.access(c, v.ProjectID, true) {
		return
	}
	if c.Request.Method != http.MethodGet && c.FullPath() != "/api/workflows/:id/clone" && !h.requireProjectWriter(c, v.ProjectID) {
		return
	}
	switch c.FullPath() {
	case "/api/workflows/:id":
		if c.Request.Method == http.MethodGet {
			c.JSON(200, v)
			return
		}
		if v.Generic {
			// Ordinary users cannot edit or delete a platform template in place.
			// Platform admins save via PUT /api/workflows; delete stays forbidden.
			c.JSON(http.StatusConflict, map[string]string{"error": "Generic templates cannot be deleted; platform admins should save edits directly"})
			return
		}
		for _, run := range h.repo.Runs() {
			if run.WorkflowID == id && (run.Status == "running" || run.Status == "waiting") {
				c.JSON(409, map[string]string{"error": "This LOOP still has running executions; stop them before deleting"})
				return
			}
		}
		var boundIssues []string
		for _, issue := range h.repo.Issues() {
			if issue.WorkflowID == id && issue.Status != "closed" {
				boundIssues = append(boundIssues, issue.ID)
			}
		}
		if len(boundIssues) > 0 {
			c.JSON(409, map[string]string{"error": fmt.Sprintf("This LOOP is still bound to %d open issues (%s); rebind them first", len(boundIssues), strings.Join(boundIssues, ", "))})
			return
		}
		if err := h.repo.DeleteWorkflow(id); err != nil {
			respond(c, err)
			return
		}
		c.Status(http.StatusNoContent)
	case "/api/workflows/:id/revisions":
		c.JSON(200, h.repo.Revisions("workflow", id))
	case "/api/workflows/:id/revisions/:rev":
		rev, ok := h.repo.Revision(c.Param("rev"))
		if !ok || rev.EntityID != id {
			c.JSON(404, map[string]string{"error": "revision not found"})
			return
		}
		c.JSON(200, rev)
	case "/api/workflows/:id/revisions/:rev/restore":
		revision, exists := h.repo.Revision(c.Param("rev"))
		if !exists || revision.EntityID != id {
			c.JSON(404, gin.H{"error": "revision not found"})
			return
		}
		var restored domain.WorkflowDefinition
		if json.Unmarshal(revision.Payload, &restored) != nil {
			c.JSON(400, gin.H{"error": "invalid workflow revision"})
			return
		}
		if workflowHasNotifications(restored) && !h.notifications.access(c, v.ProjectID, true) {
			return
		}
		if !h.validateWorkflowProjectCredentials(c, restored) {
			return
		}
		if v.Shared && !restored.Shared && h.sharedScheduleReferences("sop", id) {
			c.JSON(http.StatusConflict, map[string]string{"error": "This LOOP is still referenced by shared jobs and cannot be unshared"})
			return
		}
		stored, err := h.repo.RestoreWorkflowRevision(c.Param("rev"))
		if err != nil {
			respond(c, err)
			return
		}
		c.JSON(200, stored)
	case "/api/workflows/:id/executor-requirements":
		if !v.Generic {
			c.JSON(http.StatusNotFound, gin.H{"error": "generic template not found"})
			return
		}
		var userID int64
		projectID := strings.TrimSpace(c.Query("projectId"))
		if user, ok := h.requestUser(c.Request, true); ok {
			userID = user.ID
		} else if project, ok := h.repo.Project(projectID); ok && !authRequired() {
			userID = project.OwnerID
		}
		rows, err := h.engine.SOPExecutorRequirements(v, userID, projectID)
		if err != nil {
			respond(c, err)
			return
		}
		c.Header("Cache-Control", "private, no-store")
		c.JSON(http.StatusOK, rows)
	case "/api/workflows/:id/agents":
		template, ok := h.repo.GenericTemplateByWorkflow(id)
		if !ok {
			c.JSON(http.StatusNotFound, map[string]string{"error": "generic template not found"})
			return
		}
		if c.Request.Method == http.MethodGet {
			c.JSON(200, template.Agents)
			return
		}
		if !h.isPlatformAdmin(c.Request) {
			c.JSON(http.StatusConflict, map[string]string{"error": "Only platform admins can edit generic template roles"})
			return
		}
		var agent domain.AgentDefinition
		if !decode(c, &agent) {
			return
		}
		if err := validateCatalogAgentExecutor(&agent); err != nil {
			c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := domain.ValidateVerificationGates(agent.Verification); err != nil {
			c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		saved, err := h.repo.UpdateGenericAgent(id, agent)
		if err != nil {
			if strings.Contains(err.Error(), "does not belong") {
				c.JSON(http.StatusNotFound, map[string]string{"error": err.Error()})
				return
			}
			respond(c, err)
			return
		}
		c.JSON(200, saved)
	case "/api/workflows/:id/publish":
		if !h.validateWorkflowProjectCredentials(c, v) {
			return
		}
		if v.Generic {
			if !h.isPlatformAdmin(c.Request) {
				c.JSON(http.StatusConflict, map[string]string{"error": "Generic templates are read-only; copy to this project before editing"})
				return
			}
			stored, err := h.repo.PublishGenericWorkflow(id)
			if err != nil {
				respond(c, err)
				return
			}
			c.JSON(200, stored)
			return
		}
		stored, err := h.repo.PublishWorkflow(id)
		if err != nil {
			respond(c, err)
			return
		}
		c.JSON(200, stored)
	case "/api/workflows/:id/clone":
		var req struct {
			ID                string `json:"id"`
			Name              string `json:"name"`
			Owner             string `json:"owner"`
			ProjectID         string `json:"projectId"`
			SandboxProfileID  string `json:"sandboxProfileId"`
			AutoSelectSandbox bool   `json:"autoSelectSandbox"`
		}
		if !decode(c, &req) {
			return
		}
		if req.ID == "" || req.Name == "" {
			c.JSON(400, map[string]string{"error": "id and name are required"})
			return
		}
		// A generic template id is reserved: no clone, whether its source is a
		// regular LOOP or the template itself, may occupy it, otherwise the
		// store row would shadow the built-in catalog entry.
		if _, taken := h.repo.GenericTemplateByWorkflow(req.ID); taken {
			c.JSON(http.StatusConflict, map[string]string{"error": "This id conflicts with a platform generic template; choose another id"})
			return
		}
		req.ProjectID = strings.TrimSpace(req.ProjectID)
		if req.ProjectID == "" {
			req.ProjectID = strings.TrimSpace(v.ProjectID)
		}
		taken, _ := h.repo.Workflow(req.ID)
		if !h.requireProjectWriter(c, req.ProjectID, taken.ProjectID) {
			return
		}
		if req.AutoSelectSandbox {
			v.AutoSelectSandbox, v.SandboxProfileID = true, ""
		} else if req.SandboxProfileID != "" {
			profile, ok := h.repo.Sandbox(req.SandboxProfileID)
			if !ok || !domain.CatalogVisible(profile.ProjectID, profile.Shared, req.ProjectID) {
				c.JSON(http.StatusBadRequest, map[string]string{"error": "The selected run sandbox is no longer available; refresh and choose again."})
				return
			}
			v.AutoSelectSandbox, v.SandboxProfileID = false, profile.ID
		} else if v.Generic && !v.AutoSelectSandbox {
			v.SandboxProfileID = h.genericTemplateSandbox(v.SandboxProfileID, req.ProjectID)
		}
		if v.Generic {
			stored, err := h.adoptGenericWorkflow(v, req.ID, req.Name, req.Owner, req.ProjectID)
			if err != nil {
				respond(c, err)
				return
			}
			c.JSON(http.StatusCreated, stored)
			return
		}
		v.ID, v.Name, v.Owner = req.ID, req.Name, req.Owner
		v.ProjectID = req.ProjectID
		v.Shared = false
		v.ProjectCredentialIDs = nil
		v.Status, v.Version, v.Revision = "draft", 1, 0
		v.CreatedAt, v.UpdatedAt = time.Time{}, time.Time{}
		if err := h.repo.PutWorkflow(v); err != nil {
			respond(c, err)
			return
		}
		stored, _ := h.repo.Workflow(v.ID)
		c.JSON(201, stored)
	default:
		c.Status(http.StatusNotFound)
	}
}

func (h *catalogHandlers) validateWorkflowProjectCredentials(c *gin.Context, wf domain.WorkflowDefinition) bool {
	if len(wf.ProjectCredentialIDs) == 0 {
		return true
	}
	if _, generic := h.repo.GenericTemplateByWorkflow(wf.ID); generic || wf.Generic {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Copy the generic template into the current project before binding project credentials"})
		return false
	}
	user, ok := h.requestUser(c.Request, true)
	use, _ := h.projectCredentialAccess(c.Request, wf.ProjectID, user.ID)
	if !ok || !use {
		c.JSON(http.StatusForbidden, gin.H{"error": "Not allowed to bind project credentials on this LOOP"})
		return false
	}
	if _, err := h.repo.ProjectCredentialVariableNames(c.Request.Context(), wf.ProjectID, wf.ProjectCredentialIDs); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return false
	}
	return true
}

func workflowHasNotifications(workflow domain.WorkflowDefinition) bool {
	if len(workflow.Notifications) > 0 {
		return true
	}
	for _, node := range workflow.Nodes {
		if len(node.Notifications) > 0 {
			return true
		}
	}
	return false
}
