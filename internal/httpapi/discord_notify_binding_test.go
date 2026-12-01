package httpapi

import (
	"agentflow/internal/domain"
	"testing"
)

func TestEnsureDiscordDefaultBindingIdempotent(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	wf := domain.WorkflowDefinition{
		ID: "wf-discord-bind", Name: "Discord SOP", ProjectID: "platform", Status: "draft",
		AutoSelectSandbox: true,
		Nodes:             []domain.WorkflowNode{{ID: "a", Name: "A", Type: "script", MaxAttempts: 1}},
	}
	if err := f.s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	bot := domain.NotificationBot{
		ID: "bot-bind-1", ProjectID: "platform", Name: "D", Channel: domain.BotChannelDiscord,
		BotID: "app-bind", Enabled: true, DefaultWorkflowID: wf.ID,
		NotifyEvents: []string{"waiting", "succeeded", "failed"},
	}
	if _, err := f.s.SaveNotificationBotChecked(bot, "tok", nil); err != nil {
		t.Fatal(err)
	}
	nh := &notificationHandlers{deps: &deps{repo: f.s}}
	nh.ensureDiscordDefaultBinding(bot)
	got, ok := f.s.Workflow(wf.ID)
	if !ok || len(got.Notifications) != 1 || got.Notifications[0].BotID != bot.ID || got.Notifications[0].Events[0] != "succeeded" {
		t.Fatalf("after first upsert: ok=%v notes=%#v", ok, got.Notifications)
	}
	nh.ensureDiscordDefaultBinding(bot)
	got, _ = f.s.Workflow(wf.ID)
	if len(got.Notifications) != 1 {
		t.Fatalf("duplicate bindings: %#v", got.Notifications)
	}
}

func TestNormalizeDiscordNotifyEvents(t *testing.T) {
	out, err := normalizeDiscordNotifyEvents([]string{" waiting ", "SUCCEEDED", "failed", "waiting"})
	if err != "" || len(out) != 3 {
		t.Fatalf("got %#v err=%q", out, err)
	}
	if _, err := normalizeDiscordNotifyEvents([]string{"auto"}); err == "" {
		t.Fatal("expected error for unknown event")
	}
}
