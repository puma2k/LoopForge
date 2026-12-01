package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

// Approval mode for platform writes and out-of-sandbox writes (external MCP, git push, etc.); in-sandbox workspace ops run by default.
// confirm  Request approval: platform drafts run after user confirmation (default).
// assisted Approve for me: pure AI final review via rule fast-path or independent reviewer allow/deny,
// with no human confirmation card.
//
// auto     Full access: platform executes all drafts directly with no approval card.
const (
	AssistantApprovalConfirm  = "confirm"
	AssistantApprovalAssisted = "assisted"
	AssistantApprovalAuto     = "auto"
)

func normalizeAssistantApprovalMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case AssistantApprovalAssisted:
		return AssistantApprovalAssisted
	case AssistantApprovalAuto:
		return AssistantApprovalAuto
	default:
		return AssistantApprovalConfirm
	}
}

// Check the account attached by the browser against the account that
// authenticated this request. Existing API clients may omit the field.
func requireAssistantApprovalUser(c *gin.Context, currentID, approvalUserID int64) bool {
	if approvalUserID != 0 && approvalUserID != currentID {
		c.JSON(http.StatusConflict, gin.H{"error": "Signed-in account changed; refresh the page and retry"})
		return false
	}
	return true
}

var assistantRiskyToolPattern = regexp.MustCompile(`(_delete|_publish|_dispatch|_start|_cancel|_reject|_run|_restore|_pass|_retry|_pause|_resume|_reopen)$`)

// assistantRiskyToolName reports whether a platform write tool is dangerous
// (delete/publish/dispatch/start). In assisted mode the gateway intercepts these into drafts.
func assistantRiskyToolName(tool string) bool {
	tool = strings.TrimSpace(tool)
	if tool == "sync_start" {
		return true
	}
	return assistantRiskyToolPattern.MatchString(tool)
}

// assistantDraftRisky retains the legacy tool-name classification. Assisted
// approval uses the independent reviewer instead.
func assistantDraftRisky(d assistantDraft) bool {
	return assistantRiskyToolName(d.Tool)
}

// resolveAssistantDrafts does two things before a reply is delivered:
//  1. Run dependency prechecks (assistantDraftWarnings) on each draft so
//     inevitable failures are shown before the user clicks save and gets 409;
//  2. Route by approval mode: confirm keeps all drafts for human confirmation;
//     assisted lets AI/rules give a final verdict (allow auto-executes; deny or
//     conflict marks AI denied with no human card); auto executes. Auto-handled
//     drafts set Auto so the UI shows a read-only receipt instead of an approval card.
func (h *assistantHandlers) resolveAssistantDrafts(ctx context.Context, user domain.User, projectID string, drafts []assistantDraft, mode string) []assistantDraft {
	out := make([]assistantDraft, 0, len(drafts))
	auto := make([]assistantDraft, 0, len(drafts))
	for _, draft := range drafts {
		// Review receipts are host-generated, never accepted from model output.
		draft.Review = nil
		draft.Decision = ""
		draft.Body = injectAssistantDraftProjectID(draft.Tool, draft.Body, projectID)
		draft.Warnings = h.assistantDraftWarnings(draft)
		if mode == AssistantApprovalAssisted {
			draft.Auto = true
			if len(draft.Warnings) > 0 {
				draft.Review = &assistantApprovalReview{
					Outcome:           "deny",
					RiskLevel:         "medium",
					UserAuthorization: "unknown",
					Model:             assistantApprovalRuleModel,
					Rationale:         truncateRunes(strings.Join(draft.Warnings, "; "), 120),
				}
				draft.Decision = domain.AssistantDraftRejected
				out = append(out, draft)
				continue
			}
			args := map[string]any{"path": draft.Path, "query": draft.Query}
			if len(draft.Body) > 0 {
				var body any
				_ = json.Unmarshal(draft.Body, &body)
				args["body"] = body
			}
			review := reviewAssistantAction(withApprovalActionSource(ctx, approvalSourceBuiltinPlatform), draft.Tool, assistantPublicOperations[draft.Tool].Description, args)
			draft.Review = &review
			if review.allows() {
				auto = append(auto, draft)
				continue
			}
			draft.Decision = domain.AssistantDraftRejected
			out = append(out, draft)
			continue
		}
		// Drafts with warnings (dependency conflicts, unbound roles, etc.) are not
		// auto-executed even in auto mode; they fall back to a warned confirm card.
		if len(draft.Warnings) == 0 && mode == AssistantApprovalAuto {
			draft.Auto = true
			auto = append(auto, draft)
			continue
		}
		out = append(out, draft)
	}
	if len(auto) > 0 {
		applied := h.applyAssistantDrafts(withAssistantExecMode(ctx, assistantExecMode{AutoWrite: true}), user, projectID, auto)
		out = append(out, applied...)
	}
	return out
}

// assistantGlobalSaveTool reports whether a save targets a platform-level resource
// that belongs to no project. Projects, domains, and sync configs have no projectId.
func assistantGlobalSaveTool(tool string) bool {
	switch strings.TrimSpace(tool) {
	case "projects_save", "business_domains_save", "sync_config_save":
		return true
	default:
		return false
	}
}

// injectAssistantDraftProjectID fills missing projectId and name on save drafts.
// Models sometimes omit these (validation only compares when present) but platform
// save endpoints require them; injecting before auto-exec avoids inevitable failures.
// Platform-level resources do not belong to the session project: do not inject, and
// strip a model-filled projectId so the confirm card does not show
// "Project: <current project>" for a new top-level project.
func injectAssistantDraftProjectID(tool string, body json.RawMessage, projectID string) json.RawMessage {
	tool = strings.TrimSpace(tool)
	projectID = strings.TrimSpace(projectID)
	if tool == "assistant_tasks_save" || (!strings.HasSuffix(tool, "_save") && tool != "workflows_clone") || len(body) == 0 {
		return body
	}
	var obj map[string]any
	if json.Unmarshal(body, &obj) != nil || obj == nil {
		return body
	}
	changed := false
	if assistantGlobalSaveTool(tool) {
		if _, exists := obj["projectId"]; exists {
			delete(obj, "projectId")
			changed = true
		}
	} else if projectID != "" {
		if raw, exists := obj["projectId"]; !exists || func() bool { s, _ := raw.(string); return strings.TrimSpace(s) == "" }() {
			obj["projectId"] = projectID
			changed = true
		}
	}
	if raw, exists := obj["name"]; !exists || func() bool { s, _ := raw.(string); return strings.TrimSpace(s) == "" }() {
		if id, _ := obj["id"].(string); strings.TrimSpace(id) != "" {
			obj["name"] = id
			changed = true
		}
	}
	if !changed {
		return body
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return out
}

// workflowDraftNodeWarnings checks workflows_save draft node completeness:
// agent nodes must bind an existing role; script nodes need a script. Unbound
// LOOPs cannot run after save—surface that before user confirmation, not at runtime.
func (h *assistantHandlers) workflowDraftNodeWarnings(d assistantDraft) []string {
	if len(d.Body) == 0 {
		return nil
	}
	var wf struct {
		ProjectID string                `json:"projectId"`
		Nodes     []domain.WorkflowNode `json:"nodes"`
	}
	if json.Unmarshal(d.Body, &wf) != nil {
		return nil
	}
	var warns []string
	for _, node := range wf.Nodes {
		name := node.Name
		if name == "" {
			name = node.ID
		}
		switch strings.ToLower(strings.TrimSpace(node.Type)) {
		case "", "agent":
			if strings.TrimSpace(node.AgentID) == "" {
				warns = append(warns, fmt.Sprintf("Node %s is an agent node without a bound role (missing agentId); it cannot run after save", name))
				continue
			}
			// The static-site build node binds a platform role that has no
			// catalog row; the engine injects it when preview is enabled.
			if domain.IsPreviewBuildNode(node.ID) && domain.IsPreviewBuildAgent(node.AgentID) {
				continue
			}
			role, ok := h.repo.Agent(strings.TrimSpace(node.AgentID))
			if !ok {
				warns = append(warns, fmt.Sprintf("Node %s binds role %s which does not exist; create that role first or switch to an existing one", name, node.AgentID))
			} else if strings.TrimSpace(wf.ProjectID) != "" && !workflowCanUseRole(role, wf.ProjectID) {
				warns = append(warns, fmt.Sprintf("Node %s binds role %q, which is neither in this project nor shared—save will fail; switch to a project role, or copy it into this project first", name, role.Name))
			}
		case "script":
			if strings.TrimSpace(node.Script) == "" {
				warns = append(warns, fmt.Sprintf("Node %s is a script node without script content; it cannot run after save", name))
			}
		case "sop":
			if strings.TrimSpace(node.SOPWorkflowID) == "" {
				warns = append(warns, fmt.Sprintf("Node %s is an sop node but does not reference a workflow (missing sopWorkflowId)", name))
			}
		}
	}
	return warns
}

// assistantDraftRefID extracts the draft target resource id (path/query/body).
func assistantDraftRefID(d assistantDraft) string {
	for _, value := range []string{
		assistantPathValue(d.Path, "id"),
		assistantPathValue(d.Query, "id"),
		assistantPathValue(d.Path, "workflowId"),
		assistantPathValue(d.Query, "workflowId"),
	} {
		if value != "" {
			return value
		}
	}
	if len(d.Body) == 0 {
		return ""
	}
	var obj map[string]any
	if json.Unmarshal(d.Body, &obj) != nil {
		return ""
	}
	for _, key := range []string{"id", "workflowId"} {
		if v, ok := obj[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// assistantDraftWarnings mirrors catalog delete-endpoint reference checks and
// surfaces dependency conflicts before user confirmation. Empty means no known conflicts.
func (h *assistantHandlers) assistantDraftWarnings(d assistantDraft) []string {
	if h == nil || h.repo == nil {
		return nil
	}
	if tool := strings.TrimSpace(d.Tool); tool == "workflows_save" {
		if warns := append(h.workflowDraftNodeWarnings(d), workflowDraftGraphWarnings(d.Body)...); len(warns) > 0 {
			return warns
		}
	}
	id := assistantDraftRefID(d)
	if id == "" {
		if strings.HasSuffix(strings.TrimSpace(d.Tool), "_delete") {
			return []string{"Draft is missing the target resource id; execution will fail"}
		}
		return nil
	}
	switch strings.TrimSpace(d.Tool) {
	case "projects_delete":
		project, ok := h.repo.Project(id)
		if !ok || project.ArchivedAt != nil {
			return []string{fmt.Sprintf("Project %s does not exist or was deleted; execution will fail", id)}
		}
		ph := &projectsHandlers{deps: h.deps}
		if blockers := ph.projectDeleteBlockers(id); len(blockers) > 0 {
			return []string{"project also has" + strings.Join(blockers, ", ") + "; stop it first or execution will fail"}
		}
		return []string{"After delete the project leaves the list; issues, runs, and settings are kept and can be restored"}
	case "agents_delete":
		agent, ok := h.repo.Agent(id)
		if !ok {
			return []string{fmt.Sprintf("Role %s does not exist; execution will fail", id)}
		}
		out := []string{}
		if agent.Shared {
			out = append(out, "A shared role cannot be deleted; unshare it first")
		}
		if names := h.repo.WorkflowNamesUsingAgent(agent); len(names) > 0 {
			out = append(out, fmt.Sprintf("The role is still referenced by %d workflows (%s); unlink first", len(names), strings.Join(names, ", ")))
		}
		return out
	case "rules_delete":
		rule, ok := h.repo.Rule(id)
		if !ok {
			return []string{fmt.Sprintf("Rule %s does not exist; execution will fail", id)}
		}
		return sharedAssetWarnings("rule", rule.Shared, h.agentNamesReferencing("rule", id), "role")
	case "skills_delete":
		skill, ok := h.repo.Skill(id)
		if !ok {
			return []string{fmt.Sprintf("Skill %s does not exist; execution will fail", id)}
		}
		return sharedAssetWarnings("skill", skill.Shared, h.agentNamesReferencing("skill", id), "role")
	case "sandboxes_delete":
		if id == repo.GenericDockerSandboxID {
			return []string{fmt.Sprintf("Built-in sandbox %s cannot be deleted", id)}
		}
		item, ok := h.repo.Sandbox(id)
		if !ok {
			return []string{fmt.Sprintf("Sandbox %s does not exist; execution will fail", id)}
		}
		return sharedAssetWarnings("sandbox", item.Shared, h.workflowNamesReferencingSandbox(id), "flow")
	case "workflows_delete":
		return h.workflowDeleteWarnings(id)
	default:
		return nil
	}
}

// workflowDeleteWarnings summarizes conflicts before deleting a LOOP: built-in
// templates cannot be deleted, in-progress runs remain, or open Issues still bind it.
func (h *assistantHandlers) workflowDeleteWarnings(id string) []string {
	workflow, ok := h.repo.Workflow(id)
	if !ok {
		return []string{fmt.Sprintf("LOOP %s does not exist; execution will fail", id)}
	}
	out := []string{}
	if workflow.Generic {
		out = append(out, "Built-in templates cannot be deleted; save a new version to change them")
	}
	running := 0
	for _, run := range h.repo.Runs() {
		if run.WorkflowID == id && (run.Status == "running" || run.Status == "waiting") {
			running++
		}
	}
	if running > 0 {
		out = append(out, fmt.Sprintf("This LOOP still has %d in-progress runs; stop them before deleting", running))
	}
	var boundIssues []string
	for _, issue := range h.repo.Issues() {
		if issue.WorkflowID == id && issue.Status != "closed" {
			boundIssues = append(boundIssues, issue.ID)
		}
	}
	if len(boundIssues) > 0 {
		out = append(out, fmt.Sprintf("This LOOP is still bound by %d open Issues (%s); rebind them first", len(boundIssues), strings.Join(boundIssues, ", ")))
	}
	return out
}

func sharedAssetWarnings(kind string, shared bool, refNames []string, refKind string) []string {
	out := []string{}
	if shared {
		out = append(out, fmt.Sprintf("Shared %s cannot be deleted; unshare it first", kind))
	}
	if len(refNames) > 0 {
		out = append(out, fmt.Sprintf("%s is still referenced by %d %s (%s); unlink first", kind, len(refNames), refKind, strings.Join(refNames, ", ")))
	}
	return out
}

func (h *assistantHandlers) agentNamesReferencing(kind, id string) []string {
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

func (h *assistantHandlers) workflowNamesReferencingSandbox(id string) []string {
	var names []string
	for _, workflow := range h.repo.Workflows() {
		if workflow.SandboxProfileID == id {
			names = append(names, workflow.Name)
		}
	}
	return names
}
