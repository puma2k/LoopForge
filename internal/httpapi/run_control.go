package httpapi

import (
	"agentflow/internal/domain"
	"context"
	"github.com/gin-gonic/gin"
)

type assistantControlScopeKey struct{}
type assistantControlScope struct {
	RunID, SessionID, GenerationID string
	MessageIndex                   int
}

func assistantControlScopeFrom(ctx context.Context) assistantControlScope {
	if ctx != nil {
		scope, _ := ctx.Value(assistantControlScopeKey{}).(assistantControlScope)
		return scope
	}
	return assistantControlScope{}
}

func (h *runsHandlers) runControl(c *gin.Context) {
	run, ok := h.repo.RunState(c.Param("id"))
	if !ok {
		c.JSON(404, gin.H{"error": "Task does not exist"})
		return
	}
	if _, ok := h.projectRunUser(c, run.ExecutionContext.ProjectID); !ok {
		return
	}
	c.JSON(200, h.runControlPayload(run))
}
func (h *runsHandlers) runControlPayload(run domain.Run) gin.H {
	mode, reason := "sop", ""
	actions := []string{}
	switch {
	case run.IsWorkspace():
		mode = "workspace"
		reason = "The conversation workspace is used on demand and LOOP nodes are not executed"
	case run.HistoricalGroup():
		reason = "Historical role collaboration records, no LOOP nodes to continue"
	default:
		for _, n := range run.Nodes {
			if n != nil && n.Status == "waiting_approval" {
				actions = append(actions, "runs_approve", "runs_reject")
				reason = "There are nodes waiting for manual approval"
				break
			}
		}
		if run.PauseRequested {
			actions = append(actions, "runs_resume")
			reason = "LOOP is paused"
		}
	}
	return gin.H{"runId": run.ID, "projectId": run.ExecutionContext.ProjectID, "mode": mode, "status": run.Status, "pauseRequested": run.PauseRequested, "waitingReason": reason, "allowedActions": actions, "acceptance": run.WorkflowSnapshot.GroupCompletion, "notice": "Completion of node execution does not equal test passing or user acceptance; the actual record shall prevail."}
}
func (h *runsHandlers) rejectNonSOPControl(c *gin.Context, id string) bool {
	run, ok := h.repo.RunState(id)
	if !ok || (!run.IsWorkspace() && !run.HistoricalGroup()) {
		return false
	}
	if _, ok := h.projectRunUser(c, run.ExecutionContext.ProjectID); !ok {
		return true
	}
	c.JSON(409, gin.H{"code": "NON_SOP_RUN", "error": "This record does not execute the LOOP node, please use the normal conversation workspace or create a new LOOP to run", "control": h.runControlPayload(run)})
	return true
}
