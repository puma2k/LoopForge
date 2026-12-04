package engine

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"

	"github.com/go-sql-driver/mysql"
)

func (e *Engine) waitApproval(runID string, node domain.WorkflowNode, msg string) {
	e.updateRun(runID, func(r *domain.Run) {
		nr := r.Nodes[node.ID]
		nr.Status = "waiting_approval"
		nr.RecoveryState = domain.RunRecoveryNone
		nr.FinishedAt = time.Now().UTC()
		e.event(r, node.ID, "gate.waiting", msg)
	})
}

func (e *Engine) nodeFailed(runID string, node domain.WorkflowNode, err error, allowReject bool) {
	r, ok := e.repo.RunState(runID)
	if !ok || r.Nodes[node.ID] == nil {
		return
	}
	e.nodeFailedAt(runID, node, r.Nodes[node.ID].Attempt, r.Generation, err, allowReject)
}

// shouldCommitNodeOutcome is the exclusive-execute write fence for one node.
// Generation mismatch means another instance took the lease. Either outcome
// needs the node still in flight: with parallel branches a rework or retry can
// reset a running sibling to pending, and its late result must neither
// overwrite the reset nor let it be scheduled twice. A successful outcome may
// still land after retries bumped Attempt, so a live agent that passed gates
// is not dropped for an attempt mismatch. Failures stay attempt-scoped.
func shouldCommitNodeOutcome(r domain.Run, nr *domain.NodeRun, generation, attempt int, success bool) bool {
	if r.Generation != generation || nr == nil {
		return false
	}
	if nr.Status != "running" && nr.Status != "pending_input" {
		return false
	}
	if success {
		return true
	}
	return nr.Attempt == attempt
}

func (e *Engine) nodeFailedAt(runID string, node domain.WorkflowNode, attempt, generation int, err error, allowReject bool) {
	var rejectFrom NodeExpectation
	// A skipped executor (missing credential) can never succeed or be waved
	// through by a human: end the node failed.
	configurationFailure := errors.Is(err, ErrWorkspaceControlConfiguration) || isCredentialFailure(err)
	storeFailure := func(r *domain.Run) {
		nr := r.Nodes[node.ID]
		if !shouldCommitNodeOutcome(*r, nr, generation, attempt, false) {
			return
		}
		previousStatus := nr.Status
		nr.Error = err.Error()
		nr.RecoveryState = domain.RunRecoveryForError(err)
		nr.FinishedAt = time.Now().UTC()
		reworkBudget := node.RejectTo != "" && r.Nodes[node.RejectTo] != nil && r.Nodes[node.RejectTo].ReworkCount >= max(1, node.MaxReworks)
		if shouldRetryFailedAttempt(node, nr.Attempt, err) && !gateReworkReject(allowReject, nr) {
			// The retry gets a clean workspace, so carry the concrete failure into
			// {{feedback}} instead of making the next attempt rediscover it.
			nr.Feedback = err.Error()
			nr.Status = "pending"
			nr.ChildRunID = ""
			e.event(r, node.ID, "node.retry", "Execution failed; preparing to retry: "+err.Error())
		} else if !configurationFailure && gateReworkReject(allowReject, nr) && reworkBudget {
			// The agent keeps asking for upstream rework but the RejectTo node
			// has burned its MaxReworks budget. Terminating as failed would hide
			// a routing-capable verdict behind an infrastructure cap, so park
			// the node on a human gate instead: approve accepts the current
			// upstream output and continues; anything else stays a human call.
			nr.Status = "waiting_approval"
			nr.RecoveryState = domain.RunRecoveryNone
			nr.Activity = "Rework budget exhausted; awaiting human decision"
			nr.Error = fmt.Sprintf("Upstream node %s has no rework attempts left (MaxReworks=%d); cannot reject again. Awaiting human decision (approve = accept current result and continue downstream). Agent reason: %s", node.RejectTo, max(1, node.MaxReworks), err.Error())
			e.event(r, node.ID, "gate.waiting", "Rework budget exhausted; awaiting human decision: "+err.Error())
		} else if !configurationFailure && hardFailureRoutesToHuman(node, r.WorkflowSnapshot) {
			// Opt-in: node onFailure=human, or SOP HardFailureHuman when the
			// node did not explicitly choose fail/reject. Crash and exhausted
			// maxAttempts then open the same waiting gate as other human paths.
			nr.Status = "waiting_approval"
			nr.RecoveryState = domain.RunRecoveryNone
			nr.Activity = hardFailureActivity
			nr.Error = err.Error()
			e.event(r, node.ID, "gate.waiting", "Hard failure routed to human: "+err.Error())
		} else {
			nr.Status = "failed"
			e.event(r, node.ID, "node.failed", err.Error())
		}
		if !configurationFailure && allowReject && nr.Status == "failed" && node.RejectTo != "" &&
			r.Nodes[node.RejectTo] != nil && !reworkBudget {
			rejectFrom = NodeExpectation{NodeID: node.ID, Status: previousStatus, Attempt: nr.Attempt, ReworkCount: nr.ReworkCount}
		}
	}
	// Every attempt reloads the run and checks the lease, generation and attempt.
	writeFailure := func() error {
		rejectFrom = NodeExpectation{}
		return e.updateRunErr(runID, storeFailure)
	}
	writeErr := repo.RetryDeadlock(writeFailure)
	if runWriteLockErrorCode(writeErr) == mysqlLockWaitTimeout {
		// PutRun rolls back the transaction on a lock wait timeout.
		writeErr = repo.RetryDeadlock(writeFailure)
	}
	if errors.Is(writeErr, repo.ErrRunLeaseLost) || errors.Is(writeErr, repo.ErrRunLeaseHeld) {
		// Another worker owns the run now; it decides what happens next.
		return
	}
	// Any other write failure keeps the auto-reject: Reject reloads the run
	// and resets this node with its upstream, so the run still moves on
	// instead of leaving a running node that nobody executes.
	if rejectFrom.NodeID != "" {
		if writeErr == nil {
			rejectFrom.Status = "failed"
		}
		req := domain.RejectRequest{NodeID: node.ID, TargetID: node.RejectTo, Reason: "Automatic reject after node failure: " + err.Error()}
		if rejectErr := e.Reject(runID, req, rejectFrom); rejectErr != nil {
			log.Printf("automatically reject run %s node %s: %v", runID, node.ID, rejectErr)
		}
	}
}

const (
	mysqlLockWaitTimeout = 1205
	mysqlDeadlock        = 1213
)

func runWriteLockErrorCode(err error) uint16 {
	var sqlErr *mysql.MySQLError
	if errors.As(err, &sqlErr) {
		return sqlErr.Number
	}
	return 0
}

var errNodeArtifactCommit = errors.New("failed to save node terminal state and artifacts")

func shouldRetryFailedAttempt(node domain.WorkflowNode, attempt int, err error) bool {
	// A failed artifact write follows a completed execution, which may have side effects.
	if errors.Is(err, ErrWorkspaceControlConfiguration) || isCredentialFailure(err) || errors.Is(err, errSOPArtifactWrite) || errors.Is(err, errNodeArtifactCommit) || isArtifactHandoffFailure(err) {
		return false
	}
	if err != nil && (isMaxTurnsErr(err) || strings.Contains(err.Error(), "verification ") || runtime.IsCwdMountFailure(err)) {
		return false
	}
	return attempt < max(1, node.MaxAttempts)
}

func isArtifactHandoffFailure(err error) bool {
	return errors.Is(err, errArtifactTransfer) || errors.Is(err, errOutputTooLarge) || errors.Is(err, errLegacyOutputTooLarge)
}

// gateReworkReject reports whether this failure is the node's explicit
// submit_gate_result "rework" verdict and the engine can actually route it
// upstream. The agent already concluded the fix belongs to the RejectTo node,
// so retrying this node would burn local attempts on a terminal decision
// instead of sending the work back.
func gateReworkReject(allowReject bool, nr *domain.NodeRun) bool {
	return allowReject && nr != nil && nr.GateResult != nil && strings.EqualFold(strings.TrimSpace(nr.GateResult.Decision), "rework")
}

func resolveGateOnFailure(gateOnFailure, fallback string) string {
	for _, candidate := range []string{gateOnFailure, fallback} {
		switch strings.ToLower(strings.TrimSpace(candidate)) {
		case "loop", "reject", "fail", "human":
			return strings.ToLower(strings.TrimSpace(candidate))
		}
	}
	return "fail"
}

func isMaxTurnsErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, runtime.ErrMaxTurns) || domain.RunRecoveryForError(err) == domain.RunRecoveryRetryDecision {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "max turns") || strings.Contains(msg, "executor reached max turns")
}

var errGongfengIssueClosed = fmt.Errorf("Gongfeng Issue is closed; cannot trigger a LOOP")

func forbidClosedGongfengIssue(st *repo.Store, r domain.Run) error {
	id := strings.TrimSpace(r.ExecutionContext.IssueID)
	if id == "" {
		return nil
	}
	issue, ok := st.Issue(id)
	if ok && issue.GongfengClosed() {
		return errGongfengIssueClosed
	}
	return nil
}

func nodeRejects(node domain.WorkflowNode) bool {
	return node.RejectTo != "" && (node.OnFailure == "" || node.OnFailure == "reject")
}

// hardFailureRoutesToHuman reports whether a crash / exhausted-attempts failure
// should park as waiting_approval. Explicit node onFailure fail|reject wins
// over the SOP HardFailureHuman flag.
func hardFailureRoutesToHuman(node domain.WorkflowNode, wf domain.WorkflowDefinition) bool {
	switch strings.ToLower(strings.TrimSpace(node.OnFailure)) {
	case "human":
		return true
	case "fail", "reject":
		return false
	}
	return wf.HardFailureHuman
}

func allowRejectOnFailure(node domain.WorkflowNode, err error, gateRejected bool) bool {
	if gateRejected {
		return true
	}
	if !nodeRejects(node) || err == nil {
		return false
	}
	if node.Type == "script" || node.Type == "command" {
		return true
	}
	msg := err.Error()
	if strings.Contains(msg, "without a terminal result") {
		return false
	}
	if isMaxTurnsErr(err) {
		return false
	}
	return strings.Contains(msg, "verification ")
}

func mergeArtifactContracts(agentContracts, nodeContracts []domain.ArtifactContract) []domain.ArtifactContract {
	merged := make([]domain.ArtifactContract, 0, len(agentContracts)+len(nodeContracts))
	index := map[string]int{}
	for _, contract := range append(append([]domain.ArtifactContract{}, agentContracts...), nodeContracts...) {
		key := strings.TrimSpace(contract.Name)
		if key == "" {
			key = strings.TrimSpace(contract.Path)
		}
		if i, exists := index[key]; exists {
			merged[i] = contract // the LOOP node may refine an Agent-owned contract
			continue
		}
		index[key] = len(merged)
		merged = append(merged, contract)
	}
	return merged
}

func (e *Engine) nodeCancelled(runID string, node domain.WorkflowNode) {
	e.updateRun(runID, func(r *domain.Run) {
		nr := r.Nodes[node.ID]
		if r.PauseRequested {
			nr.Status = "waiting_approval"
			nr.RecoveryState = domain.RunRecoveryNone
			nr.Error = ""
			nr.Activity = "Paused by the user; waiting for more information"
			if isScriptNode(node) {
				nr.Activity = "Paused by the user; the script will restart from the beginning on continue"
			}
		} else {
			nr.Status = "cancelled"
			nr.Error = ""
			nr.Activity = "Cancelled by the user"
		}
		nr.FinishedAt = time.Now().UTC()
		if r.PauseRequested {
			e.event(r, node.ID, "node.paused", node.Name+" paused")
		} else {
			e.event(r, node.ID, "node.cancelled", node.Name+" cancelled")
		}
	})
}

func (e *Engine) finishInterruptedAt(runID string, generation int) {
	current, ok := e.repo.RunState(runID)
	if ok && current.PauseRequested {
		e.pauseAt(runID, generation, "Run paused by the user")
		return
	}
	if ok && current.CancelRequested {
		e.finishAt(runID, generation, "cancelled", "Pipeline cancelled")
		return
	}
	if ok {
		status, msg, reason, done := settleStatusForCompletedGraph(workflowForRun(e.repo, current), current)
		if done && !(status == "succeeded" && scheduledIntegratePending(current)) {
			e.finishAtReason(runID, generation, status, msg, reason)
			return
		}
	}
	e.parkForResumeAt(runID, generation, "Execution instance is exiting; parked awaiting takeover")
}

func (e *Engine) parkForResumeAt(runID string, generation int, message string) {
	e.stopRunScheduler(runID)
	parked := false
	e.updateRun(runID, func(r *domain.Run) {
		if r.Generation != generation || ((r.OwnerInstanceID != "" || r.Generation > 0) && !e.ownsRun(*r)) {
			return
		}
		if domain.TerminalRunStatus(r.Status) {
			return
		}
		resetInFlightNodesForResume(r, "Execution instance exited; waiting to recover")
		r.Status = "running"
		e.event(r, "", "run.parked", message)
		parked = true
	})
	if parked {
		e.detachRunEnvironment(runID)
		e.observe(runID, "", domain.TelemetryEvent{Category: "orchestration", Name: "run.parked", Phase: "finish", Message: message})
	}
}

func (e *Engine) requeueInterruptedNode(runID, nodeID string, attempt, generation int) {
	e.updateRun(runID, func(r *domain.Run) {
		nr := r.Nodes[nodeID]
		if !shouldCommitNodeOutcome(*r, nr, generation, attempt, false) {
			return
		}
		if nr.Status != "running" && nr.Status != "pending_input" {
			return
		}
		resetNodeForResume(r, nr, "Sandbox execution interrupted; waiting to recover")
		r.Status = "running"
		e.event(r, nodeID, "node.interrupted", "Execution interrupted; node parked awaiting recovery")
	})
}

func (e *Engine) pauseAt(runID string, generation int, message string) {
	e.stopRunScheduler(runID)
	e.updateRun(runID, func(r *domain.Run) {
		if r.Generation != generation || ((r.OwnerInstanceID != "" || r.Generation > 0) && !e.ownsRun(*r)) {
			return
		}
		now := time.Now().UTC()
		for nodeID, nr := range r.Nodes {
			if nr == nil || (nr.Status != "running" && nr.Status != "pending_input") {
				continue
			}
			nr.Status = "waiting_approval"
			nr.RecoveryState = domain.RunRecoveryNone
			nr.Error = ""
			nr.Activity = "Paused by the user; waiting for more information"
			for _, node := range r.WorkflowSnapshot.Nodes {
				if node.ID == nodeID && isScriptNode(node) {
					nr.Activity = "Paused by the user; the script will restart from the beginning on continue"
					break
				}
			}
			nr.FinishedAt = now
			e.event(r, nodeID, "node.paused", "Execution paused; waiting for human-provided information")
		}
		r.Status = "waiting"
		r.CancelRequested = false
		r.PauseRequested = true
		e.event(r, "", "run.paused", message)
	})
}

func (e *Engine) finish(id, status, msg string) {
	r, ok := e.repo.RunState(id)
	if !ok {
		return
	}
	e.finishAt(id, r.Generation, status, msg)
}

// staleGraphFailure prevents an outdated graph outcome from stopping a
// scheduler after a concurrent retry or completion changed the graph.
func (e *Engine) staleGraphFailure(id string, reason graphFinishReason) bool {
	if reason != finishFailedNode && reason != finishAllSinksSkipped {
		return false
	}
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	current, ok := e.repo.RunState(id)
	if !ok {
		return false
	}
	wf := workflowForRun(e.repo, current)
	if reason == finishFailedNode {
		return !hasFailed(wf, current)
	}
	return !allRoutingFinished(wf, current) || allSucceeded(wf, current)
}

func (e *Engine) finishAt(id string, generation int, status, msg string) {
	e.finishAtReason(id, generation, status, msg, finishOther)
}

func (e *Engine) finishAtReason(id string, generation int, status, msg string, reason graphFinishReason) {
	if e.staleGraphFailure(id, reason) {
		return
	}
	e.stopRunScheduler(id)
	ignored := false
	var delivered *domain.Run
	var deliveredAt time.Time
	if !e.updateRunSettling(id, func(r *domain.Run) {
		unowned := (r.OwnerInstanceID != "" || r.Generation > 0) && !e.ownsRun(*r)
		if (r.Generation != generation || unowned) && !canSettleUnowned(*r, status) {
			ignored = true
			return
		}
		if domain.TerminalRunStatus(r.Status) {
			ignored = true
			return
		}
		if reason == finishFailedNode && !hasFailed(workflowForRun(e.repo, *r), *r) {
			ignored = true
			e.event(r, "", "run.finish_ignored", "Failed node was already rejected; ignoring stale failure finalization")
			return
		}
		if reason == finishAllSinksSkipped && (!allRoutingFinished(workflowForRun(e.repo, *r), *r) || allSucceeded(workflowForRun(e.repo, *r), *r)) {
			ignored = true
			return
		}
		if status == "failed" && hasActiveNode(*r) {
			ignored = true
			e.event(r, "", "run.finish_ignored", "Active nodes remain; ignoring stale failure finalization")
			return
		}
		if status == "cancelled" || status == "failed" {
			e.cancelRunningNodes(r)
		}
		r.Status = status
		e.event(r, "", "run."+status, msg)
		// A child LOOP shares the parent's issue; only the top-level run delivers it.
		// Evolution replays never deliver.
		if status == "succeeded" && r.ExecutionContext.IssueID != "" && r.ExecutionContext.ParentRunID == "" && !r.ExecutionContext.IsEvolutionReplay() {
			snapshot := *r
			delivered, deliveredAt = &snapshot, time.Now().UTC()
		}
	}) || ignored {
		return
	}
	// Resolving MRs calls Gongfeng, so it runs outside the run state lock.
	if delivered != nil {
		mrs := e.deliveryMRsFromRun(*delivered)
		_ = e.repo.MarkIssueDeliveredFromSOPMRs(delivered.ExecutionContext.IssueID, mrs, deliveredAt)
		_ = e.repo.EnqueuePROpenedNotifications(*delivered, mrs)
	}
	// Failed runs can be retried in the same workspace. Successful and
	// cancelled runs release their workspace immediately to keep control-plane
	// and low-capacity Runner disks bounded.
	if status == "succeeded" || status == "cancelled" {
		e.observe(id, "", domain.TelemetryEvent{Category: "sandbox", Name: "sandbox.closed", Phase: "finish", Message: "run sandbox released"})
		if status == "succeeded" && e.preview != nil {
			if current, ok := e.repo.RunState(id); ok && e.preview.BeginFinalization(current) {
				return
			}
		}
		e.cleanupRunWorkspace(id)
	}
}

// hasActiveNode reports whether any node is still executing or waiting on a
// person, which makes a late failure settlement stale.
func hasActiveNode(r domain.Run) bool {
	for _, nr := range r.Nodes {
		if nr != nil && (nr.Status == "running" || nr.Status == "waiting_approval" || nr.Status == "pending_input") {
			return true
		}
	}
	return false
}

// cancelRunningNodes converges nodes still "running" to cancelled when the run is cancelled or fails.
// Otherwise a stuck execution goroutine (e.g. a child process blocked without timeout) leaves the node running,
// so a later retry's resumeNodeID finds neither a failed/cancelled node nor a ready node,
// and eventually returns "retry node not found".
func (e *Engine) cancelRunningNodes(r *domain.Run) {
	for nodeID, nr := range r.Nodes {
		if nr == nil || nr.Status != "running" {
			continue
		}
		nr.Status = "cancelled"
		if nr.FinishedAt.IsZero() {
			nr.FinishedAt = time.Now().UTC()
		}
		if strings.TrimSpace(nr.Activity) == "" {
			nr.Activity = "Still running when the run terminated; converged to cancelled"
		}
		e.event(r, nodeID, "node.cancelled", "Run terminated; node converged from running to cancelled")
	}
}
