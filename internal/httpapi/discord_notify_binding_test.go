package httpapi

import (
	"agentflow/internal/domain"
	"testing"
	"time"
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
	now := time.Now().UTC()
	bot := domain.NotificationBot{
		ID: "bot-bind-1", ProjectID: "platform", Name: "D", Channel: domain.BotChannelDiscord,
		BotID: "app-bind", Enabled: true, DefaultWorkflowID: wf.ID,
		NotifyEvents: []string{"waiting", "succeeded", "failed"},
		Target:       &domain.BotChat{ID: "user-1", Name: "alice", Type: "single", VerifiedAt: &now},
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

func TestEnsureDiscordDefaultBindingRequiresTarget(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	wf := domain.WorkflowDefinition{
		ID: "wf-discord-no-target", Name: "Discord SOP", ProjectID: "platform", Status: "draft",
		AutoSelectSandbox: true,
		Nodes:             []domain.WorkflowNode{{ID: "a", Name: "A", Type: "script", MaxAttempts: 1}},
	}
	if err := f.s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	bot := domain.NotificationBot{
		ID: "bot-bind-2", ProjectID: "platform", Name: "D2", Channel: domain.BotChannelDiscord,
		BotID: "app-bind-2", Enabled: true, DefaultWorkflowID: wf.ID,
		NotifyEvents: []string{"waiting", "succeeded", "failed"},
	}
	if _, err := f.s.SaveNotificationBotChecked(bot, "tok", nil); err != nil {
		t.Fatal(err)
	}
	nh := &notificationHandlers{deps: &deps{repo: f.s}}
	nh.ensureDiscordDefaultBinding(bot)
	got, ok := f.s.Workflow(wf.ID)
	if !ok || len(got.Notifications) != 0 {
		t.Fatalf("expected no phantom binding without Target: ok=%v notes=%#v", ok, got.Notifications)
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
	locked, err := normalizeDiscordNotifyEvents([]string{"waiting", "failed"})
	if err != "" || len(locked) != 3 || locked[0] != "succeeded" {
		t.Fatalf("waiting/failed must keep succeeded: %#v err=%q", locked, err)
	}
}

func TestEnsureDiscordDefaultBindingIncludesCancelledAndPROpened(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	wf := domain.WorkflowDefinition{
		ID: "wf-discord-extra", Name: "Discord SOP", ProjectID: "platform", Status: "draft",
		AutoSelectSandbox: true,
		Nodes:             []domain.WorkflowNode{{ID: "a", Name: "A", Type: "script", MaxAttempts: 1}},
	}
	if err := f.s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	bot := domain.NotificationBot{
		ID: "bot-bind-extra", ProjectID: "platform", Name: "D", Channel: domain.BotChannelDiscord,
		BotID: "app-bind-extra", Enabled: true, DefaultWorkflowID: wf.ID,
		NotifyEvents: []string{"waiting", "succeeded", "failed", "cancelled", "pr_opened"},
		Target:       &domain.BotChat{ID: "ch-1", Name: "#general", Type: "group", VerifiedAt: &now},
	}
	if _, err := f.s.SaveNotificationBotChecked(bot, "tok", nil); err != nil {
		t.Fatal(err)
	}
	nh := &notificationHandlers{deps: &deps{repo: f.s}}
	nh.ensureDiscordDefaultBinding(bot)
	got, ok := f.s.Workflow(wf.ID)
	if !ok || len(got.Notifications) != 1 {
		t.Fatalf("binding missing: ok=%v notes=%#v", ok, got.Notifications)
	}
	ev := map[string]bool{}
	for _, e := range got.Notifications[0].Events {
		ev[e] = true
	}
	if !ev["succeeded"] || !ev["cancelled"] || !ev["pr_opened"] {
		t.Fatalf("events = %#v", got.Notifications[0].Events)
	}
}

func TestNormalizeDiscordNotifyEventsIncludesCancelledPROpened(t *testing.T) {
	out, err := normalizeDiscordNotifyEvents([]string{"cancelled", "pr_opened", "waiting"})
	if err != "" || len(out) < 3 {
		t.Fatalf("got %#v err=%q", out, err)
	}
	seen := map[string]bool{}
	for _, e := range out {
		seen[e] = true
	}
	if !seen["cancelled"] || !seen["pr_opened"] || !seen["succeeded"] || !seen["waiting"] {
		t.Fatalf("normalized = %#v", out)
	}
}
