package botinteraction

import (
	"agentflow/internal/domain"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestEncodeParseDiscordCardCustomID(t *testing.T) {
	id := EncodeDiscordCardCustomID("approve", "delivery-123")
	if id != "lf1:approve:delivery-123" {
		t.Fatalf("encode = %q", id)
	}
	action, delivery, ok := ParseDiscordCardCustomID(id)
	if !ok || action != "approve" || delivery != "delivery-123" {
		t.Fatalf("parse = %q %q %v", action, delivery, ok)
	}
	long := EncodeDiscordCardCustomID("retry", strings.Repeat("d", 200))
	if len(long) != 100 || !strings.HasPrefix(long, "lf1:retry:") {
		t.Fatalf("capped = %q len=%d", long, len(long))
	}
	if _, _, ok := ParseDiscordCardCustomID("bad"); ok {
		t.Fatal("bad accepted")
	}
	if _, _, ok := ParseDiscordCardCustomID("lf1:only"); ok {
		t.Fatal("incomplete accepted")
	}
}

func TestParseDiscordModalNote(t *testing.T) {
	ix, err := ParseDiscordInteraction([]byte(`{
		"type":5,"id":"ix","token":"t","data":{
			"custom_id":"lf1:retry:d-1",
			"components":[{"type":1,"components":[{"type":4,"custom_id":"note","value":" fix it "}]}]
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := ParseDiscordModalNote(ix); got != "fix it" {
		t.Fatalf("note = %q", got)
	}
	if ParseDiscordModalNote(DiscordInteraction{}) != "" {
		t.Fatal("empty")
	}
}

func TestDiscordCardComponentsAndContent(t *testing.T) {
	card := &PushCard{
		DeliveryID: "d-9",
		Tag:        "Awaiting human confirmation",
		Title:      "Login polish",
		Reason:     "Needs confirmation",
		Required:   "Add a plan",
		Rows:       [][2]string{{"Node", "Review"}},
		DetailsURL: "https://example/#/runs/1",
		Actions: []PushCardAction{
			{Key: "approve", Text: "Approve"},
			{Key: "retry", Text: "Retry"},
			{Key: "cancel", Text: "Cancel", Danger: true},
		},
	}
	comps := discordCardComponents(card)
	if len(comps) != 1 {
		t.Fatalf("rows = %#v", comps)
	}
	buttons, _ := comps[0]["components"].([]map[string]any)
	if len(buttons) != 3 {
		t.Fatalf("buttons = %#v", buttons)
	}
	if buttons[0]["label"] != "✅ Tiếp tục" || buttons[0]["style"] != 3 || buttons[0]["custom_id"] != "lf1:approve:d-9" {
		t.Fatalf("approve = %#v", buttons[0])
	}
	if buttons[1]["label"] != "🔁 Thử lại kèm ghi chú" || buttons[1]["style"] != 1 {
		t.Fatalf("retry = %#v", buttons[1])
	}
	if buttons[2]["label"] != "❌ Hủy chạy" || buttons[2]["style"] != 4 {
		t.Fatalf("cancel = %#v", buttons[2])
	}
	body := discordApprovalContent(card)
	for _, want := range []string{"Awaiting human confirmation: Login polish", "Reason: Needs confirmation", "Action needed: Add a plan", "Node: Review", "https://example/#/runs/1"} {
		if !strings.Contains(body, want) {
			t.Fatalf("content missing %q in %q", want, body)
		}
	}
	card.Done("Submitted \"Approve\"")
	if discordCardComponents(card) != nil {
		t.Fatal("done card still has buttons")
	}
	if !strings.Contains(discordApprovalContent(card), "Submitted \"Approve\"") {
		t.Fatal(discordApprovalContent(card))
	}
	modal := DiscordRetryModal("d-9")
	if modal["custom_id"] != "lf1:retry:d-9" || modal["title"] == nil {
		t.Fatalf("modal = %#v", modal)
	}
}

func TestDiscordPushIncludesCardComponents(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		bodies = append(bodies, payload)
		n := len(bodies)
		mu.Unlock()
		id := "msg-card"
		if n > 1 {
			id = "msg-tail"
		}
		json.NewEncoder(w).Encode(map[string]any{"id": id})
	}))
	t.Cleanup(srv.Close)
	ch := newDiscordChannel()
	ch.api = srv.URL
	card := &PushCard{
		DeliveryID: "d-push",
		Tag:        "Awaiting human confirmation",
		Title:      "Task",
		Reason:     "Confirm",
		Actions:    []PushCardAction{{Key: "approve"}, {Key: "cancel", Danger: true}},
	}
	res := ch.Push(context.Background(), domain.NotificationBot{BotID: "app"}, Credential{Secret: "tok"}, OutboundMessage{
		ChatID: "ch-1",
		Text:   "fallback",
		Card:   card,
	})
	if res.Outcome != Delivered || res.PlatformMessageID != "msg-card" {
		t.Fatalf("push = %+v", res)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("bodies = %d", len(bodies))
	}
	content, _ := bodies[0]["content"].(string)
	if !strings.Contains(content, "Awaiting human confirmation: Task") || strings.Contains(content, "fallback") {
		t.Fatalf("content = %q", content)
	}
	comps, _ := bodies[0]["components"].([]any)
	if len(comps) != 1 {
		t.Fatalf("components = %#v", bodies[0]["components"])
	}
}

func TestDiscordPushPlatformMessageIDUsesComponentChunk(t *testing.T) {
	var n int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		id := "msg-first"
		if n > 1 {
			id = "msg-last"
		}
		json.NewEncoder(w).Encode(map[string]any{"id": id})
	}))
	t.Cleanup(srv.Close)
	ch := newDiscordChannel()
	ch.api = srv.URL
	long := strings.Repeat("x", 1900) + "\n" + strings.Repeat("y", 100)
	card := &PushCard{
		DeliveryID: "d-long",
		Tag:        "Awaiting human confirmation",
		Title:      long,
		Reason:     "Confirm",
		Actions:    []PushCardAction{{Key: "approve"}},
	}
	res := ch.Push(context.Background(), domain.NotificationBot{BotID: "app"}, Credential{Secret: "tok"}, OutboundMessage{
		ChatID: "ch-1",
		Card:   card,
	})
	if res.Outcome != Delivered || res.PlatformMessageID != "msg-first" {
		t.Fatalf("want component chunk id, got %+v (posts=%d)", res, n)
	}
	if n < 2 {
		t.Fatalf("expected multi-chunk push, posts=%d", n)
	}
}

func TestEditDiscordMessage(t *testing.T) {
	var gotMethod, gotPath string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(200)
		io.WriteString(w, `{"id":"m1"}`)
	}))
	t.Cleanup(srv.Close)
	err := EditDiscordMessage(context.Background(), srv.URL, "tok", "ch", "m1", "done", []map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPatch || gotPath != "/channels/ch/messages/m1" {
		t.Fatalf("req %s %s", gotMethod, gotPath)
	}
	if body["content"] != "done" {
		t.Fatalf("body = %#v", body)
	}
}

func TestDiscordCardComponentClickDeferredAndSink(t *testing.T) {
	interactions := make(chan map[string]any, 8)
	patches := make(chan map[string]any, 4)
	got := make(chan InboundEvent, 1)
	conn, cleanup := startDiscordCardTestConn(t, interactions, patches, nil, func(_ context.Context, ev InboundEvent) (InboundAck, error) {
		got <- ev
		card := &PushCard{DeliveryID: ev.DeliveryID, Tag: "Awaiting human confirmation", Title: "Login", Reason: "ok", Actions: []PushCardAction{{Key: "approve"}}}
		card.Done("Submitted \"Approve\"")
		return InboundAck{Accepted: true, Toast: "Received", Card: card}, nil
	})
	t.Cleanup(cleanup)

	raw, _ := json.Marshal(map[string]any{
		"type": 3, "id": "ix-approve", "token": "cb-tok", "guild_id": "guild-1", "channel_id": "ch-1",
		"application_id": "app-1",
		"member":         map[string]any{"user": map[string]any{"id": "u1", "username": "alice"}},
		"message":        map[string]any{"id": "msg-1"},
		"data":           map[string]any{"custom_id": "lf1:approve:d-click", "component_type": 2},
	})
	conn.(*discordConn).handleInteraction(raw)

	select {
	case body := <-interactions:
		if int(body["type"].(float64)) != DiscordResponseDeferredUpdateMessage {
			t.Fatalf("ack = %#v", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("callback timeout")
	}
	select {
	case ev := <-got:
		if ev.MsgType != "card_action" || ev.Action != "approve" || ev.DeliveryID != "d-click" || ev.ChatID != "ch-1" || ev.SenderID != "u1" {
			t.Fatalf("event = %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("sink timeout")
	}
	select {
	case patch := <-patches:
		content, _ := patch["content"].(string)
		comps, _ := patch["components"].([]any)
		if !strings.Contains(content, "Submitted \"Approve\"") || len(comps) != 0 {
			t.Fatalf("patch = %#v", patch)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("patch timeout")
	}
}

func TestDiscordRetryButtonOpensModalWithoutSink(t *testing.T) {
	interactions := make(chan map[string]any, 4)
	sinkCalls := 0
	conn, cleanup := startDiscordCardTestConn(t, interactions, nil, nil, func(_ context.Context, ev InboundEvent) (InboundAck, error) {
		sinkCalls++
		return InboundAck{Accepted: true}, nil
	})
	t.Cleanup(cleanup)

	raw, _ := json.Marshal(map[string]any{
		"type": 3, "id": "ix-retry", "token": "cb-tok", "guild_id": "guild-1", "channel_id": "ch-1",
		"application_id": "app-1",
		"member":         map[string]any{"user": map[string]any{"id": "u1"}},
		"data":           map[string]any{"custom_id": "lf1:retry:d-9", "component_type": 2},
	})
	conn.(*discordConn).handleInteraction(raw)

	select {
	case body := <-interactions:
		if int(body["type"].(float64)) != DiscordResponseModal {
			t.Fatalf("ack = %#v", body)
		}
		data, _ := body["data"].(map[string]any)
		if data["custom_id"] != "lf1:retry:d-9" {
			t.Fatalf("modal = %#v", data)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("modal timeout")
	}
	time.Sleep(50 * time.Millisecond)
	if sinkCalls != 0 {
		t.Fatalf("sink called %d times", sinkCalls)
	}
}

func TestDiscordModalSubmitSinksRetryNote(t *testing.T) {
	interactions := make(chan map[string]any, 4)
	got := make(chan InboundEvent, 1)
	conn, cleanup := startDiscordCardTestConn(t, interactions, make(chan map[string]any, 2), nil, func(_ context.Context, ev InboundEvent) (InboundAck, error) {
		got <- ev
		return InboundAck{Accepted: true, Toast: "Received"}, nil
	})
	t.Cleanup(cleanup)

	raw, _ := json.Marshal(map[string]any{
		"type": 5, "id": "ix-modal", "token": "cb-tok", "guild_id": "guild-1", "channel_id": "ch-1",
		"application_id": "app-1",
		"member":         map[string]any{"user": map[string]any{"id": "u2", "username": "bob"}},
		"data": map[string]any{
			"custom_id": "lf1:retry:d-modal",
			"components": []map[string]any{
				{"type": 1, "components": []map[string]any{
					{"type": 4, "custom_id": "note", "value": "please retry"},
				}},
			},
		},
	})
	conn.(*discordConn).handleInteraction(raw)

	select {
	case body := <-interactions:
		if int(body["type"].(float64)) != DiscordResponseDeferredUpdateMessage {
			t.Fatalf("ack = %#v", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("callback timeout")
	}
	select {
	case ev := <-got:
		if ev.Action != "retry" || ev.DeliveryID != "d-modal" || ev.Text != "please retry" || ev.MsgType != "card_action" {
			t.Fatalf("event = %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("sink timeout")
	}
}

func TestDiscordCardIgnoredToastIsEphemeralFollowup(t *testing.T) {
	interactions := make(chan map[string]any, 4)
	followups := make(chan map[string]any, 4)
	conn, cleanup := startDiscordCardTestConn(t, interactions, nil, followups, func(_ context.Context, ev InboundEvent) (InboundAck, error) {
		return InboundAck{Ignored: "not_member", Toast: "Bind an account first"}, nil
	})
	t.Cleanup(cleanup)

	raw, _ := json.Marshal(map[string]any{
		"type": 3, "id": "ix-deny", "token": "cb-tok", "guild_id": "guild-1", "channel_id": "ch-1",
		"application_id": "app-1",
		"member":         map[string]any{"user": map[string]any{"id": "u9"}},
		"data":           map[string]any{"custom_id": "lf1:cancel:d-1", "component_type": 2},
	})
	conn.(*discordConn).handleInteraction(raw)

	select {
	case body := <-interactions:
		if int(body["type"].(float64)) != DiscordResponseDeferredUpdateMessage {
			t.Fatalf("ack = %#v", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("callback timeout")
	}
	select {
	case body := <-followups:
		if body["content"] != "Bind an account first" || int(body["flags"].(float64)) != DiscordMessageFlagEphemeral {
			t.Fatalf("followup = %#v", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("followup timeout")
	}
}

func startDiscordCardTestConn(t *testing.T, interactions chan map[string]any, patches chan map[string]any, followups chan map[string]any, sink InboundSink) (Conn, func()) {
	t.Helper()
	var upgrader websocket.Upgrader
	holdWS := make(chan struct{})
	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.WriteJSON(map[string]any{"op": DiscordOpcodeHello, "d": map[string]any{"heartbeat_interval": 60000}})
		_, _, _ = c.ReadMessage()
		_ = c.WriteJSON(map[string]any{"op": DiscordOpcodeDispatch, "t": "READY", "s": 1, "d": map[string]any{"session_id": "s1"}})
		<-holdWS
	}))

	apiMux := http.NewServeMux()
	apiMux.HandleFunc("/gateway", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"url": "ws" + strings.TrimPrefix(wsSrv.URL, "http")})
	})
	apiMux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(body, &payload)
		switch {
		case strings.HasPrefix(r.URL.Path, "/interactions/"):
			if interactions != nil {
				interactions <- payload
			}
			w.WriteHeader(204)
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/messages/@original"):
			if patches != nil {
				patches <- payload
			}
			json.NewEncoder(w).Encode(map[string]any{"id": "m-orig"})
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/webhooks/"):
			if followups != nil {
				followups <- payload
			}
			json.NewEncoder(w).Encode(map[string]any{"id": "m-follow"})
		case strings.HasPrefix(r.URL.Path, "/applications/"):
			io.WriteString(w, "[]")
		default:
			w.WriteHeader(404)
		}
	})
	api := httptest.NewServer(apiMux)

	ch := newDiscordChannel()
	ch.api = api.URL
	ch.allowInsecureWS = true
	ch.ackTimeout = 500 * time.Millisecond
	ch.handshakeTimeout = 2 * time.Second
	ch.limiter = NewDiscordRateLimiter(100, time.Minute)
	bot := domain.NotificationBot{ID: "cfg", Channel: domain.BotChannelDiscord, BotID: "app-1", TenantExpected: "guild-1"}
	conn, err := ch.Connect(context.Background(), bot, Credential{Secret: "bot-secret"}, sink)
	if err != nil {
		t.Fatal(err)
	}
	cleanup := func() {
		_ = conn.Close()
		close(holdWS)
		wsSrv.Close()
		api.Close()
	}
	return conn, cleanup
}
