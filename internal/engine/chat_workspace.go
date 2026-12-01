package engine

import (
	"context"
	"fmt"
	"strings"

	"agentflow/internal/domain"
)

// StartConversationWorkspace allocates an idle workspace, never a LOOP scheduler
// or a group of role tasks. Docker definitions are frozen by the normal run builder.
func (e *Engine) StartConversationWorkspace(input string, actor domain.TelemetryContext, sandboxID string) (domain.Run, error) {
	if strings.TrimSpace(input) == "" {
		return domain.Run{}, fmt.Errorf("Provide a workspace target")
	}
	actor.ProjectID = strings.TrimSpace(actor.ProjectID)
	if actor.ProjectID == "" {
		if actor.ResponsibleUserID <= 0 {
			return domain.Run{}, fmt.Errorf("Personal workspaces require a signed-in user")
		}
	} else if _, ok := e.repo.Project(actor.ProjectID); !ok {
		return domain.Run{}, fmt.Errorf("project not found")
	}
	if _, err := e.repo.ConversationSandbox(actor.ProjectID, sandboxID); err != nil {
		return domain.Run{}, err
	}
	wf := domain.WorkflowDefinition{ID: domain.ConversationWorkspaceWorkflowID, Name: "Conversation workspace", Version: 1, ProjectID: actor.ProjectID, SandboxProfileID: sandboxID, Nodes: []domain.WorkflowNode{}, Edges: []domain.WorkflowEdge{}}
	return e.startWorkflowDefinition(context.Background(), wf, input, nil, actor, true)
}
