package engine

import (
	"fmt"
	"strings"

	"agentflow/internal/domain"
)

// Each LOOP checks only its own assets at admission. A parent node binding
// authorizes traversal, not access to another project's private dependencies.
// The sandbox carries its own Dockerfile or environment variables, so checking
// the sandbox covers its configuration.
func (e *Engine) validateSharedScheduleWorkflow(wf domain.WorkflowDefinition, projectID string, profile domain.SandboxProfile) error {
	if err := sharedScheduleAssetVisible(projectID, "LOOP", wf.ProjectID, wf.Shared || wf.Generic); err != nil {
		return err
	}
	if err := sharedScheduleAssetVisible(projectID, "sandbox", profile.ProjectID, profile.Shared); err != nil {
		return err
	}
	for _, node := range wf.Nodes {
		if node.Type != "agent" || domain.IsPreviewBuildAgent(node.AgentID) {
			continue
		}
		agent, ok := workflowAgent(e.repo, wf, node.AgentID)
		if !ok {
			return fmt.Errorf("The role used by the shared task does not exist")
		}
		if err := sharedScheduleAssetVisible(projectID, "role", agent.ProjectID, agent.Shared); err != nil {
			return err
		}
	}
	return nil
}

func sharedScheduleAssetVisible(projectID, kind, owner string, shared bool) error {
	projectID, owner = strings.TrimSpace(projectID), strings.TrimSpace(owner)
	if shared || projectID != "" && owner == projectID {
		return nil
	}
	return fmt.Errorf("Shared task %s is not in the current project and has not been shared", kind)
}
