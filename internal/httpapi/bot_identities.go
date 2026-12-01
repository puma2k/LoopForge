package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"errors"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"net/url"
	"strings"
	"time"
)

type botIdentityHandlers struct {
	*deps
	// publicURL resolves the platform's external address on each use, so an
	// address a platform administrator saves on the management page applies to
	// the next binding link without a restart.
	publicURL func() string
}

// platformAddress is the resolved external address, empty when unset.
func (h *botIdentityHandlers) platformAddress() string {
	if h == nil || h.publicURL == nil {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(h.publicURL()), "/")
}

func (h *botIdentityHandlers) currentUser(c *gin.Context) (domain.User, bool) {
	// Binding is an interactive login operation, never a Bearer-token operation.
	if _, ok := bearerToken(c.Request); ok {
		c.JSON(401, gin.H{"error": "Sign in on the platform web UI to confirm your identity"})
		return domain.User{}, false
	}
	current, ok := h.requestUser(c.Request, false)
	if !ok || current == nil || current.IsGuest || current.ID <= 0 {
		c.JSON(401, gin.H{"error": "Sign in to the platform first"})
		return domain.User{}, false
	}
	user, ok := h.repo.User(current.ID)
	if !ok {
		c.JSON(401, gin.H{"error": "Platform account not found"})
		return user, false
	}
	return user, true
}

// binding serves the status and claim steps of the web confirmation. Both
// re-check that the configuration still exists and is enabled and that the
// signed-in account may use its project, and return what the page displays:
// channel, Bot, project and the masked original sender.
func (h *botIdentityHandlers) binding(c *gin.Context) {
	user, ok := h.currentUser(c)
	if !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	var input struct {
		Token string `json:"token"`
	}
	if c.ShouldBindJSON(&input) != nil || len(input.Token) != 64 {
		c.JSON(400, gin.H{"error": "Binding link is invalid"})
		return
	}
	status, err := h.repo.BotBindingChallengeStatus(input.Token, user.ID, time.Now().UTC())
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	meta, err := h.bindingMeta(input.Token, user)
	if err != nil {
		c.JSON(403, gin.H{"error": err.Error()})
		return
	}
	if strings.HasSuffix(c.Request.URL.Path, "/claim") && status != "confirmed" {
		if !botBindingSameOrigin(c) {
			c.JSON(403, gin.H{"error": "Use the platform binding page for this action"})
			return
		}
		code, err := h.repo.ClaimBotBindingChallenge(input.Token, user.ID, time.Now().UTC())
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		// Keep command as "/bind CODE" for older clients; Discord pages use
		// channelKind + confirmCode + commandHint to show /link + code instead.
		meta["status"], meta["loginName"], meta["command"] = "claimed", user.LoginName, "/bind "+code
		meta["confirmCode"] = code
		if kind, _ := meta["channel"].(string); kind == domain.BotChannelDiscord {
			meta["channelKind"] = domain.BotChannelDiscord
			meta["commandHint"] = "Chạy `/link` và điền mã xác nhận vào ô `code`"
		} else {
			meta["channelKind"] = kind
			meta["commandHint"] = "/bind " + code
		}
		c.JSON(200, meta)
		return
	}
	meta["status"], meta["loginName"] = status, user.LoginName
	c.JSON(200, meta)
}

// bindingMeta loads the configuration of a link and verifies it is usable by
// user. Legacy WeCom links without a configuration show the channel only.
func (h *botIdentityHandlers) bindingMeta(token string, user domain.User) (gin.H, error) {
	configID, channel, mask, err := h.repo.BotBindingChallengeInfo(token)
	if err != nil {
		return nil, err
	}
	meta := gin.H{"channel": domain.NotificationBot{Channel: channel}.ChannelKind(), "channelName": botChannelName(domain.NotificationBot{Channel: channel}), "sender": mask}
	if configID == "" {
		return meta, nil
	}
	bot, err := h.repo.NotificationBot(configID)
	if err != nil || !bot.Enabled || !bot.InteractionEnabled {
		return nil, errors.New("This bot is disabled or deleted; the binding link is invalid")
	}
	project, ok := h.repo.Project(bot.ProjectID)
	if !ok || !botProjectMember(project, user, h.repo.IsPlatformAdmin(user.LoginName)) {
		return nil, errors.New("This platform account does not have execution permission on the bot's project")
	}
	meta["botName"], meta["projectName"] = bot.Name, project.Name
	return meta, nil
}

// botProjectMember mirrors botExecutionUser: owner, platform admin or a
// non-viewer member.
func botProjectMember(project domain.Project, user domain.User, admin bool) bool {
	if admin || project.OwnerID == user.ID {
		return true
	}
	for _, member := range project.Members {
		if member.UserID == user.ID && !strings.EqualFold(strings.TrimSpace(member.Role), "viewer") {
			return true
		}
	}
	return false
}
func botBindingSameOrigin(c *gin.Context) bool {
	origin, err := url.Parse(c.GetHeader("Origin"))
	return err == nil && (origin.Scheme == "http" || origin.Scheme == "https") && origin.Host == c.Request.Host
}
func (h *botIdentityHandlers) list(c *gin.Context) {
	user, ok := h.currentUser(c)
	if !ok {
		return
	}
	bindings, err := h.repo.BotUserBindings(user.ID)
	if err != nil {
		respond(c, err)
		return
	}
	for i := range bindings {
		if bindings[i].ConfigID != "" {
			if bot, err := h.repo.NotificationBot(bindings[i].ConfigID); err == nil {
				bindings[i].BotName = bot.Name
			}
		}
		if bindings[i].Channel == "" {
			bindings[i].Channel = domain.BotChannelWeCom
		}
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(200, bindings)
}
func (h *botIdentityHandlers) remove(c *gin.Context) {
	user, ok := h.currentUser(c)
	if !ok {
		return
	}
	if !botBindingSameOrigin(c) {
		c.JSON(403, gin.H{"error": "Unbind from personal settings"})
		return
	}
	if err := h.repo.RevokeBotUserBinding(c.Param("id"), user.ID, time.Now().UTC()); err != nil {
		c.JSON(404, gin.H{"error": "Binding not found"})
		return
	}
	c.Status(204)
}
func botIdentityCommand(content string) string {
	text := strings.TrimSpace(content)
	if strings.HasPrefix(text, "@") {
		if _, rest, ok := strings.Cut(text, " "); ok {
			text = strings.TrimSpace(rest)
		}
	}
	return text
}

// botIdentityMsg picks Discord Vietnamese copy; other channels use English.
func botIdentityMsg(bot domain.NotificationBot, en, vi string) string {
	if bot.ChannelKind() == domain.BotChannelDiscord {
		return vi
	}
	return en
}

// botIdentityErrMsg maps known binding confirm errors to Discord Vietnamese;
// other channels keep the English err.Error().
func botIdentityErrMsg(bot domain.NotificationBot, err error) string {
	en := err.Error()
	vi := "Không thể hoàn tất liên kết. Vui lòng thử lại hoặc chạy `/link` để lấy liên kết mới."
	switch {
	case errors.Is(err, repo.ErrBotBindingCode):
		vi = "Mã xác nhận không hợp lệ, đã hết hạn hoặc không thuộc người gửi hiện tại. Hãy xác nhận lại."
	case en == "This account is already bound; check personal settings",
		en == "当前账号已经绑定，请在个人配置查看": // legacy Chinese repo error
		vi = "Tài khoản hiện tại đã được liên kết. Xem trong Cài đặt cá nhân trên nền tảng."
	}
	return botIdentityMsg(bot, en, vi)
}

// Only platform login nominates an account. The trusted callback from the
// original sender must submit the browser-only code before it takes effect.
func (h *botIdentityHandlers) message(bot domain.NotificationBot, item domain.BotInteraction) (bool, string, error) {
	text := botIdentityCommand(item.Content)
	channel := botChannelName(bot)
	scope := bot.IdentityScope()
	if text == "/unbind" || text == "解除绑定" { // keep Chinese alias
		binding, err := h.repo.BotUserBinding(scope, item.SenderID)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return true, botIdentityMsg(bot,
				"This "+channel+" account is not bound to a platform account. Send \"bind account\" or /bind to link.",
				"Tài khoản "+channel+" hiện chưa liên kết tài khoản nền tảng. Chạy lệnh `/link` để bắt đầu liên kết.",
			), nil
		}
		if err != nil {
			return true, "", err
		}
		if err := h.repo.RevokeBotUserBinding(binding.ID, binding.UserID, time.Now().UTC()); err != nil {
			return true, "", err
		}
		return true, botIdentityMsg(bot,
			"Unbound this "+channel+" account from the platform account; old confirmation codes are invalid. To link again, send \"bind account\" or /bind.",
			"Đã gỡ liên kết giữa tài khoản "+channel+" và tài khoản nền tảng; mã xác nhận cũ đã hết hiệu lực. Cần liên kết lại thì chạy lệnh `/link`.",
		), nil
	}

	if code, ok := botIdentityBindCode(text); ok {
		binding, err := h.repo.ConfirmBotUserBinding(bot, item.SenderID, code, time.Now().UTC())
		if err != nil {
			return true, botIdentityErrMsg(bot, err), nil
		}
		user, ok := h.repo.User(binding.UserID)
		if !ok {
			return true, botIdentityMsg(bot,
				"Platform account not found; unbind in personal settings and bind again.",
				"Tài khoản nền tảng không tồn tại. Hãy gỡ liên kết trong Cài đặt cá nhân rồi liên kết lại.",
			), nil
		}
		return true, botIdentityMsg(bot,
			"Bound to platform account \""+user.LoginName+"\". Later actions use your identity, personal credentials, and project permissions. Please resend your previous request.",
			"Đã liên kết tài khoản nền tảng «"+user.LoginName+"». Các thao tác sau sẽ dùng danh tính, thông tin xác thực cá nhân và quyền dự án của bạn. Hãy gửi lại yêu cầu vừa rồi.",
		), nil
	}
	explicit := text == "绑定账号" || text == "bind account" || text == "/bind" || text == "/link" // keep Chinese alias
	if explicit {
		if binding, err := h.repo.BotUserBinding(scope, item.SenderID); err == nil {
			if user, ok := h.repo.User(binding.UserID); ok {
				return true, botIdentityMsg(bot,
					"Already bound to \""+user.LoginName+"\". Send /unbind or unbind in platform personal settings.",
					"Hiện đã liên kết với «"+user.LoginName+"». Để gỡ liên kết, vào Cài đặt cá nhân trên nền tảng.",
				), nil
			}
		}
	}
	_, err := h.repo.BotUserBinding(scope, item.SenderID)
	if err == nil {
		return false, "", nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return true, "", err
	}
	address := h.platformAddress()
	if !domain.UsablePublicURL(address) {
		return true, botIdentityMsg(bot,
			"Link a platform account first. The platform has no external access URL configured, so a binding link cannot be generated: a platform admin must set a user-reachable address under Platform admin → External access URL.",
			"Hãy liên kết tài khoản nền tảng. Nền tảng chưa cấu hình địa chỉ truy cập công khai nên không tạo được link: quản trị viên cần điền địa chỉ người dùng mở được tại «Quản trị nền tảng → Địa chỉ truy cập bên ngoài».",
		), nil
	}
	token, err := h.repo.NewBotBindingChallenge(bot, item.SenderID, time.Now().UTC(), explicit)
	switch {
	case errors.Is(err, repo.ErrBotBindingPending):
		return true, botIdentityMsg(bot,
			"Open the binding link in the previous message to finish confirmation — valid for 15 minutes. Send \"bind account\" or /bind for a new link.",
			"Hãy mở đường liên kết trong tin nhắn trước để hoàn tất xác nhận — còn hiệu lực trong 15 phút. Cần đường dẫn mới thì chạy lệnh `/link`.",
		), nil
	case errors.Is(err, repo.ErrBotBindingRateLimited):
		return true, botIdentityMsg(bot,
			"Binding links are being requested too often; try again later.",
			"Bạn đang lấy đường liên kết quá thường xuyên, vui lòng thử lại sau.",
		), nil
	case err != nil:
		return true, "", err
	}
	link := address + "/bot-bind.html#request=" + url.QueryEscape(token)
	if bot.ChannelKind() == domain.BotChannelDiscord {
		// Discord only registers /link (with optional code). Never mention /bind.
		// Avoid ASCII () so plain-text auto-link tests do not treat the reply as Markdown.
		return true, "Hãy liên kết tài khoản nền tảng của bạn — đường dẫn có hiệu lực 15 phút:\n" + link + "\nSau khi đăng nhập và xác nhận, chạy `/link` và điền mã xác nhận trên trang vào ô `code`. Người khác bấm link này không thể hoàn tất liên kết thay bạn.", nil
	}
	if bot.ChannelKind() != domain.BotChannelWeCom {
		// Feishu, DingTalk replies are plain text: Markdown link syntax is shown
		// verbatim and auto-linking swallows the closing bracket, so the URL
		// stands alone on its own line.
		return true, "Link your platform account first — link valid for 15 minutes:\n" + link + "\nAfter signing in and confirming, send the /bind confirmation code from the page back to this Bot. Other people clicking the link will not complete the binding.", nil
	}
	return true, "Please [link your platform account](" + link + ") (valid for 15 minutes). After signing in and confirming, send the /bind confirmation code from the page back to this Bot. Other people clicking the link will not complete the binding.", nil
}

// botIdentityBindCode reports a /bind CODE or /link CODE confirmation.
func botIdentityBindCode(text string) (code string, ok bool) {
	for _, prefix := range []string{"/bind ", "/link "} {
		if strings.HasPrefix(text, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(text, prefix)), true
		}
	}
	return "", false
}
