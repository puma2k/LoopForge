package httpapi

import (
	"context"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestCardApproveRefusesHardFailedAgentAndListsMissingArtifacts(t *testing.T) {
	s, h, bot := botFixture(t)
	run := domain.Run{ID: "hf-run", Status: "waiting", WorkflowID: "wf", ExecutionContext: domain.TelemetryContext{ProjectID: "p"},
		WorkflowSnapshot: domain.WorkflowDefinition{ID: "wf", ProjectID: "p", Nodes: []domain.WorkflowNode{{
			ID: "implement", Type: "agent", Name: "implement",
			ArtifactOutputs: []domain.ArtifactContract{{Name: "pr-request", Path: "pr-request.json", Required: true}},
		}}},
		Nodes: map[string]*domain.NodeRun{"implement": {NodeID: "implement", Status: "waiting_approval", Attempt: 1,
			Error:    "Requirement owner has no Claude Code API Key; configure it in personal settings",
			Activity: "Execution failed; awaiting human decision"}}}
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	delivery := domain.NotificationDelivery{ID: "hf-d", BotID: bot.ID, ProjectID: "p", RunID: run.ID, NodeID: "implement", EventType: "waiting", Attempt: 1, TargetID: "group", TargetType: "group", Status: "sent", CreatedAt: time.Now().UTC()}
	if err := s.CreateNotificationDelivery(delivery); err != nil {
		t.Fatal(err)
	}
	conv := domain.BotConversation{ChatID: "group", ChatType: "group"}
	reply, err := h.handleBotCardAction(context.Background(), bot, domain.BotInteraction{DeliveryID: delivery.ID, Action: "approve", SenderID: "bound-member"}, conv)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply, "was not approved") || !strings.Contains(reply, "pr-request") || !strings.Contains(reply, "Retry") {
		t.Fatalf("reply = %q", reply)
	}
	got, _ := s.RunState(run.ID)
	if got.Nodes["implement"].Status == "succeeded" {
		t.Fatal("a hard-failed agent node was marked succeeded")
	}
}
