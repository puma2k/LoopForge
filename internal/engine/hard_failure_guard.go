package engine

import (
	"errors"
	"fmt"
	"strings"

	"agentflow/internal/domain"
)

const hardFailureActivity = "Execution failed; awaiting human decision"

// ErrHardFailureApproval is returned when a human approves a parked hard
// failure of an agent node whose executor never produced its outputs.
var ErrHardFailureApproval = errors.New("Cannot approve a failed agent node without its required artifacts; retry the node instead")

// HardFailureApprovalError carries the missing required artifacts so the UI and
// chat replies can list them.
type HardFailureApprovalError struct {
	NodeID  string
	Missing []string
}

func (e *HardFailureApprovalError) Error() string {
	if len(e.Missing) == 0 {
		return fmt.Sprintf("Cannot approve node %s: its executor failed or never ran. Retry the node instead.", e.NodeID)
	}
	return fmt.Sprintf("Cannot approve node %s: its executor failed or never ran and required artifacts are missing (%s). Retry the node instead.", e.NodeID, strings.Join(e.Missing, ", "))
}

func (e *HardFailureApprovalError) Unwrap() error { return ErrHardFailureApproval }

// isCredentialFailure reports an executor that was skipped because the owner has
// no usable credential. Retrying or passing it cannot succeed.
func isCredentialFailure(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, " has no ") && strings.Contains(msg, "API Key")
}

// hardFailureApprovalBlocker returns a non-nil error when approving the parked
// node would mark an agent node succeeded although it failed without running or
// without its required artifacts.
func hardFailureApprovalBlocker(r domain.Run, wf domain.WorkflowDefinition, e *Engine, nodeID string) error {
	n := r.Nodes[nodeID]
	// Only the parked crash / exhausted-attempts state (see nodeFailedAt); other
	// human gates (verification, turn limits) ran the executor to completion.
	if n == nil || strings.TrimSpace(n.Error) == "" || n.GateResult != nil || n.Activity != hardFailureActivity {
		return nil
	}
	// A verification failure means the executor ran to completion.
	if strings.Contains(n.Error, "verification ") && !isCredentialFailure(errors.New(n.Error)) {
		return nil
	}
	var def domain.WorkflowNode
	found := false
	for _, node := range wf.Nodes {
		if node.ID == nodeID {
			def, found = node, true
			break
		}
	}
	if !found || def.Type != "agent" {
		return nil
	}
	contracts := def.ArtifactOutputs
	if e != nil && e.repo != nil {
		if agent, ok := workflowAgent(e.repo, wf, def.AgentID); ok {
			contracts = mergeArtifactContracts(agent.ArtifactOutputs, def.ArtifactOutputs)
		}
	}
	var missing []string
	for _, c := range contracts {
		if !c.Required {
			continue
		}
		present := false
		for _, a := range r.Artifacts {
			if a.NodeID == nodeID && a.Attempt == n.Attempt && (a.Name == c.Name || (c.Name == "" && a.Path == c.Path)) {
				present = true
				break
			}
		}
		if !present {
			name := c.Name
			if name == "" {
				name = c.Path
			}
			missing = append(missing, name)
		}
	}
	neverRan := n.Usage.TotalTokens == 0 && n.ToolCalls == 0 && strings.TrimSpace(n.Output) == "" && n.SessionID == ""
	if len(missing) > 0 || neverRan || isCredentialFailure(errors.New(n.Error)) {
		return &HardFailureApprovalError{NodeID: nodeID, Missing: missing}
	}
	return nil
}
