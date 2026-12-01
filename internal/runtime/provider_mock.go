package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"agentflow/internal/domain"
)

type mockProvider struct{ baseProvider }

func (mockProvider) Kind() string { return "mock" }

func (mockProvider) Protocol(ex domain.ExecutorDefinition, sink EventSink) *protocolAdapter {
	return makeProtocolAdapter(ex, sink, protocolGeneric, "generic-json-v1")
}

func (mockProvider) RunBuiltin(ctx context.Context, agent domain.AgentDefinition, prompt string, sink EventSink) (string, bool, error) {
	sessionID := "mock-" + agent.ID
	for _, msg := range []string{"Read Agent definition and skill manifest", "Analyze the task and constraints", "Produce results and submit for verification"} {
		select {
		case <-ctx.Done():
			return "", true, ctx.Err()
		case <-time.After(240 * time.Millisecond):
		}
		if sink != nil {
			sink(domain.TelemetryEvent{Category: "lifecycle", Name: "agent.progress", Phase: "progress", Provider: "mock", SessionID: sessionID, Message: msg})
		}
	}
	if strings.Contains(prompt, "# Shared notification content") {
		content, _ := json.Marshal(domain.AINotificationContent{Title: "Local notification simulation result", Summary: "Mock node executed; the real model was not called.", Body: "This is a local mock execution result for validating message structure, human confirmation, and Bot notification wiring. Trust the platform UI for actual task status.", Simulated: true})
		return agent.Name + "Mock execution finished.\n\n```notification\n" + string(content) + "\n```", true, nil
	}
	return fmt.Sprintf("%s finished the task: %s", agent.Name, prompt), true, nil
}
