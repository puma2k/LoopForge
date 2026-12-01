package httpapi

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRunNodeActionDeliveriesAndEditClearsButtons(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	bot := domain.NotificationBot{
		ID: "bot-discord-sync", ProjectID: "platform", Name: "D", Channel: domain.BotChannelDiscord,
		BotID: "app-1", Enabled: true, InteractionEnabled: true, TenantExpected: "g1",
	}
	if _, err := f.s.SaveNotificationBotChecked(bot, "tok-secret", nil); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	delivery := domain.NotificationDelivery{
		ID: "d-sync-1", ProjectID: "platform", BotID: bot.ID, RunID: "run-1", NodeID: "n1",
		EventType: "waiting", TargetID: "chan-9", TargetType: "group", Status: "sent",
		PlatformMessageID: "msg-42", Content: "need approve", CreatedAt: now, NextAttemptAt: now,
	}
	if err := f.s.CreateNotificationDelivery(delivery); err != nil {
		t.Fatal(err)
	}
	items, err := f.s.RunNodeActionDeliveries("run-1", "n1")
	if err != nil || len(items) != 1 || items[0].PlatformMessageID != "msg-42" {
		t.Fatalf("deliveries = %#v err=%v", items, err)
	}

	var patched bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/channels/chan-9/messages/msg-42") {
			body, _ := io.ReadAll(r.Body)
			var payload map[string]any
			_ = json.Unmarshal(body, &payload)
			comps, _ := payload["components"].([]any)
			if len(comps) != 0 {
				t.Fatalf("expected empty components, got %#v", payload["components"])
			}
			if !strings.Contains(payload["content"].(string), "confirmed on the platform") {
				t.Fatalf("content = %v", payload["content"])
			}
			patched = true
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"id":"msg-42"}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	if err := botinteraction.EditDiscordMessage(context.Background(), srv.URL+"/api/v10", "tok-secret", "chan-9", "msg-42", "confirmed on the platform; continue the flow", botinteraction.DiscordDisabledComponents()); err != nil {
		t.Fatal(err)
	}
	if !patched {
		t.Fatal("expected PATCH to Discord message")
	}
}
