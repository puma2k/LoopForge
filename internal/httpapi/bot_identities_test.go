package httpapi

import (
	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"encoding/json"
	"github.com/gin-gonic/gin"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestBotBindingHTTPRequiresBrowserLoginOriginAndOriginalSender(t *testing.T) {
	s, assistant, bot := botFixture(t)
	assistant.deps.authClient = auth.NewClient(auth.Config{SessionSecret: "bot-binding-http-test"})
	h := &botIdentityHandlers{deps: assistant.deps, publicURL: staticPublicURL("http://platform.example")}
	router := gin.New()
	router.POST("/api/bot-bindings/claim", h.binding)
	router.POST("/api/bot-bindings/status", h.binding)
	router.GET("/api/bot-bindings", h.list)
	router.DELETE("/api/bot-bindings/:id", h.remove)
	token, err := s.NewBotBindingChallenge(bot, "original", time.Now().UTC(), true)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := h.getAuthClient().SignUser(&auth.User{ID: 43, LoginName: "other-user", AuthTime: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, origin, bearer string, logged bool, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://platform.example"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		if logged {
			req.AddCookie(&http.Cookie{Name: authCookieName, Value: cookie})
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		out := httptest.NewRecorder()
		router.ServeHTTP(out, req)
		return out
	}
	body := `{"token":"` + token + `"}`
	if out := call("POST", "/api/bot-bindings/claim", "http://platform.example", "", false, body); out.Code != 401 {
		t.Fatal(out.Code, out.Body.String())
	}
	if out := call("POST", "/api/bot-bindings/claim", "http://evil.example", "", true, body); out.Code != 403 {
		t.Fatal(out.Code, out.Body.String())
	}
	if out := call("POST", "/api/bot-bindings/claim", "http://platform.example", "token", true, body); out.Code != 401 {
		t.Fatal(out.Code, out.Body.String())
	}
	out := call("POST", "/api/bot-bindings/claim", "http://platform.example", "", true, body)
	if out.Code != 200 {
		t.Fatal(out.Code, out.Body.String())
	}
	var data struct {
		Command     string `json:"command"`
		Login       string `json:"loginName"`
		ConfirmCode string `json:"confirmCode"`
		ChannelKind string `json:"channelKind"`
		CommandHint string `json:"commandHint"`
	}
	if err = json.Unmarshal(out.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	if data.Login != "other-user" || !strings.HasPrefix(data.Command, "/bind ") {
		t.Fatal(out.Body.String())
	}
	if data.ConfirmCode == "" || data.Command != "/bind "+data.ConfirmCode {
		t.Fatal("confirmCode missing or mismatched", out.Body.String())
	}
	if _, err = s.BotUserBinding(bot.BotID, "original"); err == nil {
		t.Fatal("browser claim activated binding")
	}
	if _, err = s.ConfirmBotUserBinding(bot, "group-attacker", strings.TrimPrefix(data.Command, "/bind "), time.Now().UTC()); err == nil {
		t.Fatal("wrong group sender confirmed")
	}
	handled, reply, err := h.message(bot, domain.BotInteraction{SenderID: "original", Content: data.Command})
	if err != nil || !handled || !strings.Contains(reply, "other-user") {
		t.Fatal(reply, err)
	}
	out = call("POST", "/api/bot-bindings/status", "http://platform.example", "", true, body)
	if out.Code != 200 || !strings.Contains(out.Body.String(), "confirmed") {
		t.Fatal(out.Code, out.Body.String())
	}
	binding, err := s.BotUserBinding(bot.BotID, "original")
	if err != nil || binding.UserID != 43 {
		t.Fatal(binding, err)
	}
	out = call("DELETE", "/api/bot-bindings/"+binding.ID, "http://platform.example", "", true, "")
	if out.Code != 204 {
		t.Fatal(out.Code, out.Body.String())
	}
	if _, err = assistant.botExecutionUser(bot, "original"); err == nil {
		t.Fatal("revoked actor still executes")
	}
}

func TestBotBindingLinkSurvivesNotificationRedaction(t *testing.T) {
	_, assistant, bot := botFixture(t)
	h := &botIdentityHandlers{deps: assistant.deps, publicURL: staticPublicURL("http://localhost:33328")}
	handled, reply, err := h.message(bot, domain.BotInteraction{SenderID: "link-test", Content: "绑定账号"})
	if err != nil || !handled {
		t.Fatal(err)
	}
	rendered := domain.NotificationText(reply, 16000)
	if strings.Contains(rendered, "[redacted]") || !strings.Contains(rendered, "/bot-bind.html#request=") || !strings.Contains(rendered, "(valid for 15 minutes)") {
		t.Fatal("binding URL damaged by reply pipeline", rendered)
	}
}

// Feishu and DingTalk send plain text: the link must be a bare URL on its
// own line, or auto-linking keeps the Markdown ")" and the token breaks.
func TestBotBindingLinkIsBareURLOnPlainTextChannels(t *testing.T) {
	for _, channel := range []string{domain.BotChannelFeishu, domain.BotChannelDingTalk, domain.BotChannelDiscord} {
		_, assistant, bot := botFixture(t)
		bot.Channel = channel
		h := &botIdentityHandlers{deps: assistant.deps, publicURL: staticPublicURL("https://platform.example/")}
		handled, reply, err := h.message(bot, domain.BotInteraction{SenderID: "plain-" + channel, Content: "绑定账号"})
		if err != nil || !handled {
			t.Fatal(channel, err)
		}
		if strings.ContainsAny(reply, "[]()") {
			t.Fatal(channel, "markdown link syntax in plain-text reply", reply)
		}
		var line string
		for _, l := range strings.Split(reply, "\n") {
			if strings.HasPrefix(l, "https://") {
				line = l
			}
		}
		if !regexp.MustCompile(`^https://platform\.example/bot-bind\.html#request=[a-f0-9]{64}$`).MatchString(line) {
			t.Fatal(channel, "binding URL is not alone on its line", reply)
		}
	}
}

func discordBotFixture(t *testing.T, id string) (*repo.Store, *botIdentityHandlers, domain.NotificationBot) {
	t.Helper()
	s, assistant, _ := botFixture(t)
	bot := domain.NotificationBot{
		ID: id, BotID: "discord-app-" + id, ProjectID: "p", OwnerID: 42,
		Channel: domain.BotChannelDiscord, Enabled: true, InteractionEnabled: true,
		Model: domain.DefaultNotificationReportModel,
	}
	if err := s.SaveNotificationBot(bot, "secret"); err != nil {
		t.Fatal(err)
	}
	h := &botIdentityHandlers{deps: assistant.deps, publicURL: staticPublicURL("https://platform.example/")}
	return s, h, bot
}

// Discord binding replies are Vietnamese, mention /link + code, never /bind,
// and never contain Han. Other plain-text channels keep Chinese /bind copy.
func TestDiscordBotBindingRepliesVietnameseWithoutBind(t *testing.T) {
	han := regexp.MustCompile(`[\p{Han}]`)
	_, h, bot := discordBotFixture(t, "b-discord-vi")
	handled, reply, err := h.message(bot, domain.BotInteraction{SenderID: "discord-vi", Content: "/link"})
	if err != nil || !handled {
		t.Fatal(err)
	}
	if han.MatchString(reply) {
		t.Fatal("Discord reply still has Han", reply)
	}
	if strings.Contains(reply, "/bind") {
		t.Fatal("Discord reply must not mention /bind", reply)
	}
	if !strings.Contains(reply, "/link") || !strings.Contains(reply, "code") {
		t.Fatal("Discord reply must guide /link + code", reply)
	}
	if !strings.Contains(reply, "/bot-bind.html#request=") {
		t.Fatal("missing bind link", reply)
	}
	if strings.ContainsAny(reply, "[]()") {
		t.Fatal("Discord reply must stay plain-text without markdown link syntax", reply)
	}
	// Implicit follow-up points at the pending link (still Vietnamese, /link only).
	handled, pending, err := h.message(bot, domain.BotInteraction{SenderID: "discord-vi", Content: "hello"})
	if err != nil || !handled || han.MatchString(pending) || strings.Contains(pending, "/bind") {
		t.Fatal(pending, err)
	}
	if !strings.Contains(pending, "/link") {
		t.Fatal("pending Discord reply should mention /link", pending)
	}

	// Feishu still Chinese and still mentions /bind.
	_, assistant2, feishu := botFixture(t)
	feishu.Channel = domain.BotChannelFeishu
	h2 := &botIdentityHandlers{deps: assistant2.deps, publicURL: staticPublicURL("https://platform.example/")}
	handled, zhReply, err := h2.message(feishu, domain.BotInteraction{SenderID: "feishu-zh", Content: "绑定账号"})
	if err != nil || !handled {
		t.Fatal(err)
	}
	if !strings.Contains(zhReply, "/bind") || !strings.Contains(zhReply, "Link your platform account") {
		t.Fatal("Feishu reply should stay English with /bind", zhReply)
	}
}

func TestDiscordBotBindingClaimExposesLinkHint(t *testing.T) {
	s, h, bot := discordBotFixture(t, "b-discord-claim")
	h.publicURL = staticPublicURL("http://platform.example")
	h.deps.authClient = auth.NewClient(auth.Config{SessionSecret: "discord-claim-test"})
	router := gin.New()
	router.POST("/api/bot-bindings/claim", h.binding)
	token, err := s.NewBotBindingChallenge(bot, "discord-claim", time.Now().UTC(), true)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := h.getAuthClient().SignUser(&auth.User{ID: 43, LoginName: "other-user", AuthTime: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "http://platform.example/api/bot-bindings/claim", strings.NewReader(`{"token":"`+token+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://platform.example")
	req.AddCookie(&http.Cookie{Name: authCookieName, Value: cookie})
	out := httptest.NewRecorder()
	router.ServeHTTP(out, req)
	if out.Code != 200 {
		t.Fatal(out.Code, out.Body.String())
	}
	var data struct {
		Command     string `json:"command"`
		ConfirmCode string `json:"confirmCode"`
		ChannelKind string `json:"channelKind"`
		CommandHint string `json:"commandHint"`
		Channel     string `json:"channel"`
	}
	if err = json.Unmarshal(out.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(data.Command, "/bind ") {
		t.Fatal("compat command must stay /bind CODE", out.Body.String())
	}
	if data.Channel != domain.BotChannelDiscord || data.ChannelKind != domain.BotChannelDiscord {
		t.Fatal("channelKind", out.Body.String())
	}
	if data.ConfirmCode == "" || data.Command != "/bind "+data.ConfirmCode {
		t.Fatal("confirmCode", out.Body.String())
	}
	if strings.Contains(data.CommandHint, "/bind") || !strings.Contains(data.CommandHint, "/link") || !strings.Contains(data.CommandHint, "code") {
		t.Fatal("commandHint", data.CommandHint)
	}
}

func TestDiscordBotUnbindAndAlreadyBoundVietnamese(t *testing.T) {
	han := regexp.MustCompile(`[\p{Han}]`)
	s, h, bot := discordBotFixture(t, "b-discord-bound")
	now := time.Now().UTC()
	token, err := s.NewBotBindingChallenge(bot, "discord-bound", now, true)
	if err != nil {
		t.Fatal(err)
	}
	code, err := s.ClaimBotBindingChallenge(token, 43, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ConfirmBotUserBinding(bot, "discord-bound", code, now); err != nil {
		t.Fatal(err)
	}
	handled, reply, err := h.message(bot, domain.BotInteraction{SenderID: "discord-bound", Content: "/link"})
	if err != nil || !handled || han.MatchString(reply) || strings.Contains(reply, "/unbind") || strings.Contains(reply, "/bind") {
		t.Fatal(reply, err)
	}
	handled, reply, err = h.message(bot, domain.BotInteraction{SenderID: "discord-bound", Content: "/unbind"})
	if err != nil || !handled || han.MatchString(reply) || strings.Contains(reply, "/bind") || !strings.Contains(reply, "/link") {
		t.Fatal(reply, err)
	}
	handled, reply, err = h.message(bot, domain.BotInteraction{SenderID: "discord-unbound", Content: "/unbind"})
	if err != nil || !handled || han.MatchString(reply) || strings.Contains(reply, "/bind") || !strings.Contains(reply, "/link") {
		t.Fatal(reply, err)
	}
}

// Discord confirm-code failures must be Vietnamese (no Han), never leak Chinese err.Error().
func TestDiscordBotBindingInvalidCodeVietnamese(t *testing.T) {
	han := regexp.MustCompile(`[\p{Han}]`)
	_, h, bot := discordBotFixture(t, "b-discord-badcode")
	handled, reply, err := h.message(bot, domain.BotInteraction{SenderID: "discord-badcode", Content: "/link BADCODE"})
	if err != nil || !handled {
		t.Fatal(reply, err)
	}
	if han.MatchString(reply) {
		t.Fatal("Discord invalid-code reply still has Han", reply)
	}
	if strings.Contains(reply, "/bind") {
		t.Fatal("Discord invalid-code reply must not mention /bind", reply)
	}
	if !strings.Contains(reply, "Mã xác nhận") && !strings.Contains(reply, "/link") {
		t.Fatal("Discord invalid-code reply should explain invalid code", reply)
	}

	_, assistant, wecom := botFixture(t)
	h2 := &botIdentityHandlers{deps: assistant.deps, publicURL: staticPublicURL("https://platform.example/")}
	handled, zhReply, err := h2.message(wecom, domain.BotInteraction{SenderID: "wecom-badcode", Content: "/bind BADCODE"})
	if err != nil || !handled {
		t.Fatal(zhReply, err)
	}
	if han.MatchString(zhReply) || !strings.Contains(zhReply, "Confirmation code is invalid") {
		t.Fatal("non-Discord invalid-code reply should stay English", zhReply)
	}
}

func TestBotUnbindOnlyRevokesCurrentSender(t *testing.T) {
	s, assistant, bot := botFixture(t)
	h := &botIdentityHandlers{deps: assistant.deps}
	now := time.Now().UTC()
	token, err := s.NewBotBindingChallenge(bot, "unbind-test", now, true)
	if err != nil {
		t.Fatal(err)
	}
	code, err := s.ClaimBotBindingChallenge(token, 43, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ConfirmBotUserBinding(bot, "unbind-test", code, now); err != nil {
		t.Fatal(err)
	}
	handled, reply, err := h.message(bot, domain.BotInteraction{SenderID: "unbound-other", Content: "/unbind"})
	if !handled || err != nil || !strings.Contains(reply, "is not bound") {
		t.Fatal(reply, err)
	}
	if _, err = s.BotUserBinding(bot.BotID, "unbind-test"); err != nil {
		t.Fatal("other sender revoked binding", err)
	}
	handled, reply, err = h.message(bot, domain.BotInteraction{SenderID: "unbind-test", Content: "/unbind"})
	if !handled || err != nil || !strings.Contains(reply, "Unbound this") {
		t.Fatal(reply, err)
	}
	if _, err = s.BotUserBinding(bot.BotID, "unbind-test"); err == nil {
		t.Fatal("binding survived")
	}
	if _, err = s.ConfirmBotUserBinding(bot, "unbind-test", code, now); err == nil {
		t.Fatal("old code rebound")
	}
}
