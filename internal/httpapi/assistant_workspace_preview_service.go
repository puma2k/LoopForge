package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"agentflow/internal/domain"
)

const workspacePreviewServiceToolName = "workbench_preview_service"

var workspacePreviewServiceTool = agentToolDescriptor{
	Name:        workspacePreviewServiceToolName,
	Kind:        "workspace",
	Description: "Manage long-lived development services inside a Docker workspace across turns. Use start with a foreground command to launch frontend and backend separately; reuse a running service of the same name. Use status to check the process and stop to stop it. To restart or change the command, stop then start. After verifying the port with browser tools, send the localhost address to the user.",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"operation":{"type":"string","enum":["start","status","stop"]},"name":{"type":"string","pattern":"^[a-z0-9][a-z0-9-]{0,63}$"},"command":{"type":"string","description":"For start only. Foreground start command relative to the workspace root, e.g. cd frontend && npm run dev"}},"required":["operation","name"],"additionalProperties":false}`),
}

func (h *agentToolGateway) callWorkspacePreviewService(ctx context.Context, s *AgentToolSession, run domain.Run, args map[string]any) (string, error) {
	if s.RuntimeMode != domain.AssistantModeWorkspace || !h.nativeToolTurnActive(ctx, s) {
		return "", errAgentToolForbidden
	}
	if !run.IsWorkspace() && !sopStopped(run) {
		return "", errors.New("LOOP is running; pause it before taking over the workspace")
	}
	for key, value := range args {
		if key != "operation" && key != "name" && key != "command" {
			return "", errors.New("Preview services only accept operation, name, and command")
		}
		if _, ok := value.(string); !ok {
			return "", fmt.Errorf("Preview service parameter %s must be a string", key)
		}
	}
	var req domain.WorkspacePreviewServiceRequest
	req.Operation, _ = args["operation"].(string)
	req.Name, _ = args["name"].(string)
	req.Command, _ = args["command"].(string)
	if err := req.Validate(); err != nil {
		return "", err
	}
	if req.Operation == "start" {
		input, _ := json.Marshal(req)
		if label, external := nativeExternalWrite(input); external {
			return "", fmt.Errorf("The preview tool only starts development services; for %s use approval-aware workspace-native commands", label)
		}
	}
	state, err := h.engine.WorkspacePreviewService(ctx, run, req)
	if err != nil {
		return "", errors.New(redactAgentToolResult(err.Error(), s.User))
	}
	raw, err := json.Marshal(state)
	return string(raw), err
}
