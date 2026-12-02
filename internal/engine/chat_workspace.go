package engine

import (
	"context"
	"fmt"
	"strings"

	"agentflow/internal/domain"
)

// StartConversationWorkspace allocates an idle workspace, never a LOOP scheduler
// or a group of role tasks. Docker definitions are frozen by the normal run builder.
// repositories may contain at most one RepositoryContext for a user-picked scope;
// nil/empty keeps a blank workspace.
func (e *Engine) StartConversationWorkspace(input string, actor domain.TelemetryContext, sandboxID string, repositories []domain.RepositoryContext) (domain.Run, error) {
	if strings.TrimSpace(input) == "" {
		return domain.Run{}, fmt.Errorf("Provide a workspace target")
	}
	actor.ProjectID = strings.TrimSpace(actor.ProjectID)
	if actor.ProjectID == "" {
		if actor.ResponsibleUserID <= 0 {
			return domain.Run{}, fmt.Errorf("Personal workspaces require a signed-in user")
		}
		if len(repositories) > 0 {
			return domain.Run{}, fmt.Errorf("Personal workspaces cannot pre-scope a project repository")
		}
	} else if _, ok := e.repo.Project(actor.ProjectID); !ok {
		return domain.Run{}, fmt.Errorf("project not found")
	}
	if _, err := e.repo.ConversationSandbox(actor.ProjectID, sandboxID); err != nil {
		return domain.Run{}, err
	}
	if len(repositories) > 1 {
		return domain.Run{}, fmt.Errorf("Conversation workspaces accept at most one repository")
	}
	wf := domain.WorkflowDefinition{ID: domain.ConversationWorkspaceWorkflowID, Name: "Conversation workspace", Version: 1, ProjectID: actor.ProjectID, SandboxProfileID: sandboxID, Nodes: []domain.WorkflowNode{}, Edges: []domain.WorkflowEdge{}}
	return e.startWorkflowDefinition(context.Background(), wf, input, repositories, actor, true)
}
