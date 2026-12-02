package botinteraction

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"github.com/gorilla/websocket"
)

// liveSnapConn records refreshBot calls so reconcile can be tested without a real IM socket.
type liveSnapConn struct {
	mu        sync.Mutex
	bot       domain.NotificationBot
	refreshes int
	done      chan struct{}
}

func (c *liveSnapConn) Done() <-chan struct{} { return c.done }
func (c *liveSnapConn) Close() error          { return nil }
func (c *liveSnapConn) Reply(context.Context, OutboundMessage) SendResult {
	return SendResult{Outcome: Delivered}
}
func (c *liveSnapConn) refreshBot(bot domain.NotificationBot) {
	c.mu.Lock()
	c.bot = bot
	c.refreshes++
	c.mu.Unlock()
}
func (c *liveSnapConn) snapshot() (domain.NotificationBot, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bot, c.refreshes
}

func TestReconcileAppliesAllowlistWithoutReconnect(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	bot := domain.NotificationBot{
		ID: "live-discord", Channel: domain.BotChannelDiscord, BotID: "app-live",
		Name: "Live", ProjectID: "p", OwnerID: 1, Enabled: true, InteractionEnabled: true,
		TenantExpected: "guild-1", AllowedChannelIDs: []string{"ch-a"},
		DefaultWorkflowID: "wf-old", Model: "m-old", WriteApproval: domain.BotWriteReadOnly,
		UpdatedAt: time.Now().UTC(),
	}
	if err := store.SaveNotificationBot(bot, "secret"); err != nil {
		t.Fatal(err)
	}
	saved, err := store.NotificationBot(bot.ID)
	if err != nil {
		t.Fatal(err)
	}

	service := New(store)
	snap := &liveSnapConn{bot: saved, done: make(chan struct{})}
	canceled := false
	service.running[saved.ID] = &connection{
		bot:    saved,
		cancel: func() { canceled = true },
		done:   snap.done,
		conn:   snap,
	}

	updated := saved
	updated.AllowedChannelIDs = []string{"ch-a", "ch-b"}
	updated.TenantExpected = "guild-1"
	updated.DefaultWorkflowID = "wf-new"
	updated.Model = "m-new"
	updated.Name = "Live Renamed"
	if _, err := store.SaveNotificationBotChecked(updated, "", &saved.ConfigVersion); err != nil {
		t.Fatal(err)
	}

	service.reconcile(context.Background())
	if canceled {
		t.Fatal("allowlist edit must not cancel the live connection")
	}
	if len(service.running) != 1 {
		t.Fatalf("running=%d", len(service.running))
	}
	live := service.running[saved.ID].bot
	if got := strings.Join(live.AllowedChannelIDs, ","); got != "ch-a,ch-b" {
		t.Fatalf("connection bot allowlist = %q", got)
	}
	if live.DefaultWorkflowID != "wf-new" || live.Model != "m-new" || live.Name != "Live Renamed" {
		t.Fatalf("connection bot fields not refreshed: %+v", live)
	}
	snapBot, refreshes := snap.snapshot()
	if refreshes != 1 {
		t.Fatalf("refreshBot calls = %d", refreshes)
	}
	if ok, _ := DiscordAllowed("guild-1", "ch-b", snapBot); !ok {
		t.Fatal("refreshed Conn snapshot must allow the newly listed channel")
	}
	if ok, reason := DiscordAllowed("guild-1", "ch-x", snapBot); ok || reason != "channel_not_allowed" {
		t.Fatalf("unlisted channel still rejected: ok=%v reason=%s", ok, reason)
	}
	// Empty allowlist = all channels in the allowed guild.
	open := snapBot
	open.AllowedChannelIDs = nil
	snap.refreshBot(open)
	openBot, _ := snap.snapshot()
	if ok, _ := DiscordAllowed("guild-1", "any", openBot); !ok {
		t.Fatal("empty allowlist should allow all guild channels")
	}
}

func TestReconcileStillCancelsOnFingerprintChange(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	bot := domain.NotificationBot{
		ID: "fp-discord", Channel: domain.BotChannelDiscord, BotID: "app-fp",
		Name: "FP", ProjectID: "p", OwnerID: 1, Enabled: true, InteractionEnabled: true,
		TenantExpected: "guild-1", UpdatedAt: time.Now().UTC(),
	}
	if err := store.SaveNotificationBot(bot, "secret-v1"); err != nil {
		t.Fatal(err)
	}
	saved, err := store.NotificationBot(bot.ID)
	if err != nil {
		t.Fatal(err)
	}

	service := New(store)
	snap := &liveSnapConn{bot: saved, done: make(chan struct{})}
	canceled := false
	service.running[saved.ID] = &connection{
		bot:    saved,
		cancel: func() { canceled = true },
		done:   snap.done,
		conn:   snap,
	}

	// Credential rotation changes ConnectionFingerprint and must reconnect.
	if _, err := store.SaveNotificationBotChecked(saved, "secret-v2", &saved.ConfigVersion); err != nil {
		t.Fatal(err)
	}
	service.reconcile(context.Background())
	if !canceled {
		t.Fatal("credential version change must cancel the live connection")
	}
	_, refreshes := snap.snapshot()
	if refreshes != 0 {
		t.Fatalf("refreshBot must not run when reconnecting; got %d", refreshes)
	}
	close(snap.done)
	service.reconcile(context.Background())
	if len(service.running) != 1 {
		t.Fatalf("after cancel cleanup running=%d", len(service.running))
	}
}

func TestDiscordConnAllowlistRefreshWithoutReconnect(t *testing.T) {
	interactions := make(chan map[string]any, 8)
	got := make(chan InboundEvent, 4)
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
		if strings.HasPrefix(r.URL.Path, "/interactions/") {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			interactions <- body
			w.WriteHeader(204)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/applications/") {
			io.WriteString(w, "[]")
			return
		}
		w.WriteHeader(404)
	})
	api := httptest.NewServer(apiMux)
	cleanup := func() {
		close(holdWS)
		wsSrv.Close()
		api.Close()
	}
	t.Cleanup(cleanup)

	ch := newDiscordChannel()
	ch.api = api.URL
	ch.allowInsecureWS = true
	ch.ackTimeout = 500 * time.Millisecond
	ch.handshakeTimeout = 2 * time.Second
	ch.limiter = NewDiscordRateLimiter(100, time.Minute)

	bot := domain.NotificationBot{
		ID: "cfg-allow", Channel: domain.BotChannelDiscord, BotID: "app-1",
		TenantExpected: "guild-1", AllowedChannelIDs: []string{"ch-a"},
	}
	conn, err := ch.Connect(context.Background(), bot, Credential{Secret: "bot-secret"}, func(_ context.Context, ev InboundEvent) (InboundAck, error) {
		got <- ev
		return InboundAck{Accepted: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	dc := conn.(*discordConn)

	ask := func(channelID string) []byte {
		raw, _ := json.Marshal(map[string]any{
			"type": 2, "id": "ix-" + channelID, "token": "cb-" + channelID,
			"guild_id": "guild-1", "channel_id": channelID, "application_id": "app-1",
			"member": map[string]any{"user": map[string]any{"id": "u1", "username": "alice"}},
			"data":   map[string]any{"name": "ask", "options": []map[string]any{{"name": "question", "type": 3, "value": "hi"}}},
		})
		return raw
	}

	dc.handleInteraction(ask("ch-b"))
	select {
	case body := <-interactions:
		data, _ := body["data"].(map[string]any)
		if data["content"] != "This channel is not authorized to use this bot." {
			t.Fatalf("expected channel block, got %#v", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked interaction timeout")
	}

	refreshed := bot
	refreshed.AllowedChannelIDs = []string{"ch-a", "ch-b"}
	refreshed.TenantExpected = "guild-1"
	dc.refreshBot(refreshed)

	dc.handleInteraction(ask("ch-b"))
	select {
	case body := <-interactions:
		if int(body["type"].(float64)) != DiscordResponseDeferredChannelMessage {
			t.Fatalf("expected deferred accept after allowlist refresh, got %#v", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("accepted interaction timeout")
	}
	select {
	case ev := <-got:
		if ev.ChatID != "ch-b" {
			t.Fatalf("event = %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("sink timeout")
	}

	dc.handleInteraction(ask("ch-c"))
	select {
	case body := <-interactions:
		data, _ := body["data"].(map[string]any)
		if data["content"] != "This channel is not authorized to use this bot." {
			t.Fatalf("ch-c must still be blocked: %#v", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ch-c block timeout")
	}

	// TenantExpected edit applies live too.
	moved := refreshed
	moved.TenantExpected = "guild-2"
	dc.refreshBot(moved)
	if ok, reason := DiscordAllowed("guild-1", "ch-b", dc.currentBot()); ok || reason != "guild_not_allowed" {
		t.Fatalf("tenantExpected refresh = ok=%v reason=%s", ok, reason)
	}
}

func TestChannelConnRefreshBotSnapshots(t *testing.T) {
	bot := domain.NotificationBot{ID: "cfg", BotID: "ext", Name: "old", Model: "m1", AllowedChannelIDs: []string{"a"}}
	next := bot
	next.Name = "new"
	next.Model = "m2"
	next.AllowedChannelIDs = []string{"b"}
	next.DefaultWorkflowID = "wf"
	next.WriteApproval = domain.BotWriteConfirm

	dc := &discordConn{bot: bot}
	dc.refreshBot(next)
	if got := dc.currentBot(); got.Name != "new" || got.Model != "m2" || got.DefaultWorkflowID != "wf" {
		t.Fatalf("discord refresh = %+v", got)
	}

	dt := &dingtalkConn{bot: bot}
	dt.refreshBot(next)
	if got := dt.currentBot(); got.Name != "new" || got.WriteApproval != domain.BotWriteConfirm {
		t.Fatalf("dingtalk refresh = %+v", got)
	}

	fs := &feishuConn{bot: bot}
	fs.refreshBot(next)
	if got := fs.currentBot(); got.Name != "new" || got.Model != "m2" {
		t.Fatalf("feishu refresh = %+v", got)
	}

	wc := &wecomConn{bot: bot}
	wc.refreshBot(next)
	if got := wc.currentBot(); got.Name != "new" || got.WriteApproval != domain.BotWriteConfirm {
		t.Fatalf("wecom refresh = %+v", got)
	}
}
