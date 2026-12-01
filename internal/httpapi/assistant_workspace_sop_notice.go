package httpapi

import (
	"fmt"

	"agentflow/internal/domain"
)

// sopStopped mirrors the repo's workspace write rule for LOOP runs.
func sopStopped(run domain.Run) bool {
	if domain.TerminalRunStatus(run.Status) {
		return true
	}
	if run.Status != "waiting" || !run.PauseRequested || run.CancelRequested {
		return false
	}
	for _, node := range run.Nodes {
		if node != nil && node.Status == "running" {
			return false
		}
	}
	return true
}

// borrowedSOPNotice explains why a conversation bound to a LOOP workspace can
// or cannot write, and how to take the run over. Main Bot controls the run with
// the platform run tools; there is no separate LOOP tool.
func borrowedSOPNotice(run domain.Run) string {
	switch {
	case domain.TerminalRunStatus(run.Status):
		return fmt.Sprintf("LOOP run %s finished (%s): you can edit files and run commands directly; reclaimed workspaces restore from snapshot first. When done, git push and open a PR yourself—the platform registers it to that LOOP's issue at turn end.", run.ID, run.Status)
	case sopStopped(run):
		return fmt.Sprintf("LOOP run %s is paused: you can edit files and run commands directly. When done, call runs_resume so the LOOP continues with your changes and delivers, or runs_cancel and submit yourself.", run.ID)
	case run.CancelRequested:
		return fmt.Sprintf("LOOP run %s is canceling; once the current node stops you can edit files—try again shortly.", run.ID)
	case run.PauseRequested:
		return fmt.Sprintf("LOOP run %s is pausing; once the current node stops you can edit files—try again shortly.", run.ID)
	default:
		return fmt.Sprintf("LOOP run %s (%s) is executing; the workspace is read-only. To edit code, runs_pause first then edit and runs_resume when done; or runs_cancel and take over to submit yourself.", run.ID, run.Status)
	}
}
