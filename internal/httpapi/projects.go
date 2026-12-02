package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"errors"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type projectsHandlers struct{ *deps }

func (h *projectsHandlers) projects(c *gin.Context) {
	r := c.Request
	if r.Method == http.MethodGet {
		c.JSON(200, domain.PublicProjects(h.visibleProjects(c, h.repo.Projects())))
		return
	}
	if r.Method == http.MethodPut || r.Method == http.MethodPost {
		var body struct {
			domain.Project
			TAPDClear bool `json:"tapdClear"`
		}
		if !decode(c, &body) {
			return
		}
		if body.ID == "" || body.Name == "" {
			c.JSON(400, map[string]string{"error": "id and name are required"})
			return
		}
		v := body.Project
		existing, exists := h.repo.Project(v.ID)
		if !exists {
			if err := domain.ValidateResourceID(v.ID); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "project" + err.Error()})
				return
			}
		}
		if v.BusinessDomainID != "" && (!exists || v.BusinessDomainID != existing.BusinessDomainID) {
			c.JSON(400, gin.H{"error": "Please adjust the project ownership through the business domain ownership interface."})
			return
		}
		if exists {
			v.BusinessDomainID = existing.BusinessDomainID
		}
		if exists && existing.ArchivedAt != nil {
			c.JSON(http.StatusConflict, gin.H{"error": "Project \"" + existing.Name + "\" was deleted; id " + existing.ID + " is still occupied—choose another id or restore the project first"})
			return
		}
		v.ArchivedAt, v.ArchivedBy = nil, 0
		if authRequired() {
			user, ok := h.requestUser(r, true)
			if !ok {
				c.JSON(401, gin.H{"error": "Please log in first"})
				return
			}
			if !h.isPlatformAdmin(r) {
				if exists && existing.OwnerID != user.ID {
					c.JSON(403, gin.H{"error": "Only project owners or platform administrators can modify project settings"})
					return
				}
				if !exists {
					if v.OwnerID == 0 {
						v.OwnerID = user.ID
					}
					if v.OwnerID != user.ID {
						c.JSON(403, gin.H{"error": "The new project Owner must be the current user"})
						return
					}
				}
			}
		}
		isNew := true
		if existing, ok := h.repo.Project(v.ID); ok {
			isNew = false
			if v.OwnerID == 0 {
				v.OwnerID = existing.OwnerID
			}
			if v.SOPBindings == nil {
				v.SOPBindings = existing.SOPBindings
			}
			if v.SOPPlaybooks == nil {
				v.SOPPlaybooks = existing.SOPPlaybooks
			}
		}
		if err := h.applyProjectPlaybook(&v); err != nil {
			c.JSON(400, map[string]string{"error": err.Error()})
			return
		}
		// A brand-new project starts with the built-in LoopForge backend
		// delivery LOOP when none was picked, so synced and newly created
		// requirements run out of the box (see repo.bindDefaultWorkflow).
		if isNew && strings.TrimSpace(v.WorkflowID) == "" {
			v.WorkflowID = repo.GenericBackendDeliveryWorkflowID
		}
		if v.OwnerID > 0 {
			if _, ok := h.repo.User(v.OwnerID); !ok {
				c.JSON(400, map[string]string{"error": "project owner must reference an existing user"})
				return
			}
		}
		seenMembers := map[int64]bool{}
		for i, member := range v.Members {
			role, ok := domain.NormalizeProjectMemberRole(member.Role)
			if !ok {
				c.JSON(400, map[string]string{"error": "project member role must be maintainer, member or viewer"})
				return
			}
			v.Members[i].Role = role
			if member.UserID <= 0 || seenMembers[member.UserID] {
				c.JSON(400, map[string]string{"error": "project members must reference unique existing users"})
				return
			}
			if _, ok := h.repo.User(member.UserID); !ok {
				c.JSON(400, map[string]string{"error": "project member must reference an existing user"})
				return
			}
			seenMembers[member.UserID] = true
		}
		if v.DefaultRepositoryID != "" {
			repo, ok := h.repo.Repository(v.DefaultRepositoryID)
			if !ok || repo.ProjectID != v.ID {
				c.JSON(400, map[string]string{"error": "default repository must belong to project"})
				return
			}
		}
		if v.Key == "" {
			v.Key = strings.ToUpper(v.ID)
		}
		v.TAPDWorkspaceID = strings.TrimSpace(v.TAPDWorkspaceID)
		v.TAPDIterationID = strings.TrimSpace(v.TAPDIterationID)
		if existing, ok := h.repo.Project(v.ID); ok {
			if body.TAPDClear {
				v.TAPDWorkspaceID = ""
				v.TAPDIterationID = ""
			} else {
				if v.TAPDWorkspaceID == "" {
					v.TAPDWorkspaceID = existing.TAPDWorkspaceID
				}
				if v.TAPDIterationID == "" {
					v.TAPDIterationID = existing.TAPDIterationID
				}
			}
		} else {
			if body.TAPDClear {
				v.TAPDWorkspaceID = ""
				v.TAPDIterationID = ""
			}
		}
		if existing, ok := h.repo.Project(v.ID); ok && v.RunEval.IsZero() {
			v.RunEval = existing.RunEval
		} else if !v.RunEval.IsZero() {
			v.RunEval = domain.EffectiveRunEvalPolicy(v.RunEval)
		}
		if exists && v.Members != nil && v.MembersVersion == "" {
			c.JSON(http.StatusConflict, gin.H{"error": "Updating the member list requires membersVersion, please refresh the project and try again"})
			return
		}
		if err := h.repo.PutProject(v); err != nil {
			respond(c, err)
			return
		}
		if isNew {
			if err := ensureDefaultProjectMCPs(h.repo, v.ID); err != nil {
				log.Printf("ensure default MCPs for project %s: %v", v.ID, err)
			} else {
				h.configureSync(h.repo.SyncConfig())
			}
		}
		stored, _ := h.repo.Project(v.ID)
		c.JSON(200, domain.PublicProject(stored))
		return
	}
}

func (h *projectsHandlers) applyProjectPlaybook(project *domain.Project) error {
	if project == nil {
		return nil
	}
	if project.SOPPlaybooks != nil {
		books := domain.NormalizeSOPPlaybooks(project.SOPPlaybooks)
		for i := range books {
			bindings, err := normalizeSOPBindings(h.repo, project.ID, books[i].Bindings)
			if err != nil {
				return err
			}
			books[i].Bindings = bindings
		}
		project.SOPPlaybooks = books
		if book, ok := project.DefaultPlaybook(); ok && len(book.Bindings) > 0 {
			project.WorkflowID = book.Bindings[0].WorkflowID
		}
		return nil
	}
	if project.SOPBindings == nil {
		return nil
	}
	bindings, err := normalizeSOPBindings(h.repo, project.ID, project.SOPBindings)
	if err != nil {
		return err
	}
	if len(bindings) == 0 {
		project.SOPBindings = nil
		return nil
	}
	project.SOPBindings = bindings
	project.WorkflowID = bindings[0].WorkflowID
	return nil
}

func (h *projectsHandlers) project(c *gin.Context) {
	project, ok := h.repo.Project(c.Param("id"))
	if !ok || !h.projectReadable(c, project.ID) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "project not found"})
		return
	}
	c.JSON(http.StatusOK, domain.PublicProject(project))
}

// deleteProject hides a project (soft delete). Requirements, runs, settings
// and members are kept so restoreProject can bring it back. Running work and
// enabled schedules must be stopped first so nothing keeps acting on a
// project nobody can see.
func (h *projectsHandlers) deleteProject(c *gin.Context) {
	p, uid, ok := h.projectForArchive(c)
	if !ok {
		return
	}
	if p.ArchivedAt != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "The item does not exist or has been deleted"})
		return
	}
	if blockers := h.projectDeleteBlockers(p.ID); len(blockers) > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "Project \"" + p.Name + "\" still has " + strings.Join(blockers, ", ") + "; stop them before deleting"})
		return
	}
	now := time.Now().UTC()
	if err := h.repo.SetProjectArchived(p.ID, &now, uid); err != nil {
		respond(c, err)
		return
	}
	stored, _ := h.repo.Project(p.ID)
	c.JSON(http.StatusOK, domain.PublicProject(stored))
}

func (h *projectsHandlers) restoreProject(c *gin.Context) {
	p, _, ok := h.projectForArchive(c)
	if !ok {
		return
	}
	if p.ArchivedAt != nil {
		if err := h.repo.SetProjectArchived(p.ID, nil, 0); err != nil {
			respond(c, err)
			return
		}
	}
	stored, _ := h.repo.Project(p.ID)
	c.JSON(http.StatusOK, domain.PublicProject(stored))
}

func (h *projectsHandlers) projectForArchive(c *gin.Context) (domain.Project, int64, bool) {
	p, ok := h.repo.Project(c.Param("id"))
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "Project does not exist"})
		return domain.Project{}, 0, false
	}
	if !authRequired() {
		return p, 0, true
	}
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Please log in first"})
		return domain.Project{}, 0, false
	}
	if p.OwnerID != user.ID && !h.isPlatformAdmin(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Only project owners or platform administrators can delete or restore projects"})
		return domain.Project{}, 0, false
	}
	return p, user.ID, true
}

func (h *projectsHandlers) projectDeleteBlockers(projectID string) []string {
	var out []string
	runs, err := h.repo.RunSummariesFor(domain.AnalyticsFilter{ProjectIDs: []string{projectID}}, "")
	if err != nil {
		return []string{"The running record cannot be read"}
	}
	active := 0
	for _, run := range h.repo.FilterRunsByProject(runs, projectID) {
		if !domain.TerminalRunStatus(run.Status) {
			active++
		}
	}
	if active > 0 {
		out = append(out, strconv.Itoa(active)+" unfinished runs")
	}
	var jobs []string
	for _, job := range h.repo.ScheduleJobs() {
		if job.Enabled && job.ProjectID == projectID {
			jobs = append(jobs, "\""+job.Name+ "\"")
		}
	}
	if len(jobs) > 0 {
		out = append(out, "Active scheduled tasks "+strings.Join(jobs, ", "))
	}
	return out
}

func (h *projectsHandlers) businessDomainAssignment(c *gin.Context) {
	uid, admin := businessDomainIdentity(h.deps, c.Request)
	p, ok := h.repo.Project(c.Param("id"))
	if !ok {
		c.JSON(404, gin.H{"error": "Project does not exist"})
		return
	}
	if c.Request.Method == http.MethodGet {
		if !admin && p.OwnerID != uid {
			c.JSON(403, gin.H{"error": "Only platform administrators and project owners can view attribution history"})
			return
		}
		rows, err := h.repo.ProjectBusinessDomainHistory(p.ID)
		if err != nil {
			respond(c, err)
			return
		}
		c.JSON(200, rows)
		return
	}
	var body struct {
		BusinessDomainID string `json:"businessDomainId"`
		ExpectedDomainID string `json:"expectedDomainId"`
		Reason           string `json:"reason"`
	}
	if !decode(c, &body) {
		return
	}
	body.BusinessDomainID = strings.TrimSpace(body.BusinessDomainID)
	body.ExpectedDomainID = strings.TrimSpace(body.ExpectedDomainID)
	body.Reason = strings.TrimSpace(body.Reason)
	if !admin && (uid <= 0 || p.OwnerID != uid || p.BusinessDomainID != "") {
		c.JSON(403, gin.H{"error": "Project Owner can only set first-time ownership; migrating or clearing ownership requires a platform administrator"})
		return
	}
	if len([]rune(body.Reason)) > 500 {
		c.JSON(400, gin.H{"error": "Reason for attribution adjustment cannot exceed 500 words"})
		return
	}
	err := h.repo.SetProjectBusinessDomain(p.ID, body.ExpectedDomainID, body.BusinessDomainID, uid, body.Reason, !admin)
	if err != nil {
		switch {
		case errors.Is(err, repo.ErrBusinessAssignmentForbidden):
			c.JSON(403, gin.H{"error": err.Error()})
		case errors.Is(err, repo.ErrBusinessAssignmentConflict):
			c.JSON(409, gin.H{"error": err.Error()})
		case errors.Is(err, gorm.ErrRecordNotFound):
			c.JSON(404, gin.H{"error": "Project or business domain does not exist"})
		default:
			c.JSON(400, gin.H{"error": err.Error()})
		}
		return
	}
	p, ok = h.repo.Project(p.ID)
	if !ok {
		c.JSON(500, gin.H{"error": "The business ownership has been updated, but failed to read the project. Please refresh and try again."})
		return
	}
	c.JSON(200, domain.PublicProject(p))
}
