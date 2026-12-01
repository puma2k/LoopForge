package botinteraction

import (
	"agentflow/internal/credcrypt"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"strings"
	"testing"
	"time"
)

func TestDiscordGroupCardClickKeepsSealedReplyRoute(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	store.PutUser(domain.User{ID: 42, LoginName: "owner", ChineseName: "owner"})
	store.PutUser(domain.User{ID: 43, LoginName: "member", ChineseName: "member"})
	store.PutProject(domain.Project{ID: "p", Key: "LOOP", OwnerID: 42, Members: []domain.ProjectMember{{UserID: 43, Role: "member"}}})
	bot := domain.NotificationBot{
		ID: "cfg-discord-group", Channel: domain.BotChannelDiscord, BotID: "app-1",
		ProjectID: "p", OwnerID: 42, Enabled: true, InteractionEnabled: true,
		TenantKey: "guild-1", TenantState: domain.BotTenantLocked, TenantExpected: "guild-1",
	}
	if _, err := store.SaveNotificationBotChecked(bot, "secret", nil); err != nil {
		t.Fatal(err)
	}
	bot, _ = store.NotificationBot(bot.ID)
	bindClarifyTestUser(t, store, bot, "u-member", 43)

	now := time.Now().UTC()
	run := domain.Run{
		ID: "run-d", Status: "running",
		WorkflowSnapshot:  domain.WorkflowDefinition{Name: "SOP", Nodes: []domain.WorkflowNode{{ID: "n", Name: "Gate", Type: "approval"}}},
		ExecutionContext:  domain.TelemetryContext{ProjectID: "p"},
		Nodes:             map[string]*domain.NodeRun{"n": {NodeID: "n", Status: "waiting_approval", Attempt: 1}},
	}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	delivery := domain.NotificationDelivery{
		ID: "d-discord", ProjectID: "p", BotID: bot.ID, RunID: run.ID, NodeID: "n",
		SourceName: "Gate", EventType: "waiting", Attempt: 1,
		TargetID: "ch-1", TargetType: "group", Content: "need approval", Status: "sent",
		CreatedAt: now, NextAttemptAt: now,
	}
	if err := store.CreateNotificationDelivery(delivery); err != nil {
		t.Fatal(err)
	}

	svc := New(store)
	ev := InboundEvent{
		Channel: ChannelDiscord, AppID: "app-1", TenantKey: "guild-1",
		EventID: "ix-1", MessageID: "card:ix-1", SenderID: "u-member", SenderName: "member",
		ChatID: "ch-1", ChatType: "group", MsgType: "card_action", Action: "approve",
		DeliveryID: delivery.ID, CardChatID: "ch-1",
		Route: ReplyRoute{
			RequestID: "ix-1",
			MessageID: "app-1",
			Webhook:   "interaction-token",
			ExpiresAt: now.Add(time.Hour),
		},
	}
	ack, err := svc.accept(context.Background(), bot, ev)
	if err != nil || !ack.Accepted {
		t.Fatalf("accept = %+v %v", ack, err)
	}
	item, err := store.BotInteraction(ack.InteractionID)
	if err != nil {
		t.Fatal(err)
	}
	if !credcrypt.IsSealed(item.ReplyRoute) {
		t.Fatalf("ReplyRoute must stay sealed, got %q", item.ReplyRoute)
	}
	if item.ReplyRoute == "app-1" || strings.Contains(item.ReplyRoute, "interaction-token") {
		t.Fatalf("ReplyRoute leaked plaintext appID/token: %q", item.ReplyRoute)
	}
	opened, err := store.OpenBotRoute(bot.ID, item.ID, item.ReplyRoute)
	if err != nil || opened != "interaction-token" {
		t.Fatalf("open sealed route = %q %v", opened, err)
	}
}
