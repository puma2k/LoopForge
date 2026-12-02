package httpapi

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type notificationHandlers struct {
	*deps
	service *notification.Service
}

func (h *notificationHandlers) access(c *gin.Context, projectID string, write bool) bool {
	project, ok := h.repo.Project(projectID)
	if !ok {
		c.JSON(404, gin.H{"error": "Project does not exist"})
		return false
	}
	user, authenticated := h.requestUser(c.Request, true)
	if !authenticated || user == nil {
		if !authRequired() {
			return true
		}
		c.JSON(401, gin.H{"error": "Please log in first"})
		return false
	}
	if h.isPlatformAdmin(c.Request) || project.OwnerID == user.ID || (!write && project.OwnerID == 0 && len(project.Members) == 0) {
		return true
	}
	for _, member := range project.Members {
		if member.UserID == user.ID && (!write || !strings.EqualFold(strings.TrimSpace(member.Role), "viewer")) {
			return true
		}
	}
	if !write {
		c.JSON(404, gin.H{"error": projectNotFoundMessage})
		return false
	}
	c.JSON(403, gin.H{"error": "You do not have notification management rights for this project"})
	return false
}
func (h *notificationHandlers) managed(c *gin.Context, bot domain.NotificationBot) bool {
	if !h.access(c, bot.ProjectID, true) {
		return false
	}
	if !authRequired() || h.isPlatformAdmin(c.Request) {
		return true
	}
	user, ok := h.requestUser(c.Request, true)
	if !ok || user == nil {
		return false
	}
	project, _ := h.repo.Project(bot.ProjectID)
	if bot.OwnerID == user.ID || project.OwnerID == user.ID {
		return true
	}
	for _, m := range project.Members {
		if m.UserID == user.ID && strings.EqualFold(strings.TrimSpace(m.Role), "maintainer") {
			return true
		}
	}
	c.JSON(403, gin.H{"error": "Only the creator or project administrator can modify the bot and send test notifications"})
	return false
}
func (h *notificationHandlers) find(c *gin.Context, write bool) (domain.NotificationBot, bool) {
	bot, err := h.repo.NotificationBot(c.Param("id"))
	if err != nil {
		c.JSON(404, gin.H{"error": "Robots don't exist"})
		return bot, false
	}
	if write {
		return bot, h.managed(c, bot)
	}
	return bot, h.access(c, bot.ProjectID, false)
}
func (h *notificationHandlers) bots(c *gin.Context) {
	switch c.Request.Method {
	case http.MethodGet:
		projectID := strings.TrimSpace(c.Query("projectId"))
		if !h.access(c, projectID, false) {
			return
		}
		bots, err := h.repo.NotificationBots(projectID)
		if err != nil {
			respond(c, err)
			return
		}
		c.JSON(200, bots)
	case http.MethodPost:
		h.save(c, nil)
	default:
		c.JSON(405, gin.H{"error": "method not allowed"})
	}
}
func (h *notificationHandlers) bot(c *gin.Context) {
	switch c.Request.Method {
	case http.MethodPut:
		bot, ok := h.find(c, true)
		if ok {
			h.save(c, &bot)
		}
	case http.MethodDelete:
		bot, ok := h.find(c, true)
		if !ok {
			return
		}
		if !notification.BotWorkersEnabled() {
			c.JSON(503, gin.H{"error": "The robot configuration is under maintenance, please try again later.", "code": "bot_maintenance"})
			return
		}
		respond(c, h.repo.DeleteNotificationBot(bot.ID))
	default:
		c.JSON(405, gin.H{"error": "method not allowed"})
	}
}
func (h *notificationHandlers) save(c *gin.Context, old *domain.NotificationBot) {
	if !notification.BotWorkersEnabled() {
		c.JSON(503, gin.H{"error": "The robot configuration is under maintenance, please try again later.", "code": "bot_maintenance"})
		return
	}
	var req struct {
		ProjectID          string  `json:"projectId"`
		Name               string  `json:"name"`
		Channel            string  `json:"channel"`
		BotID              string  `json:"botId"`
		Secret             string  `json:"secret"`
		Enabled            bool    `json:"enabled"`
		Model              *string `json:"model"`
		InteractionEnabled *bool   `json:"interactionEnabled"`
		TargetID           *string `json:"targetId"`
		WriteApproval      *string `json:"writeApproval"`
		ConfigVersion      *int64  `json:"configVersion"`
		// TenantKey is the DingTalk CorpId or Discord Guild ID entered by the administrator.
		TenantKey *string `json:"tenantKey"`
		// CardTemplateID is the DingTalk interactive card template for
		// action cards; empty sends plain-text notifications.
		CardTemplateID *string `json:"cardTemplateId"`
		// Discord: optional Interactions public key (hex).
		PublicKey *string `json:"publicKey"`
		// Discord: optional channel allowlist.
		AllowedChannelIDs *[]string `json:"allowedChannelIds"`
		// Discord: default SOP for /task.
		DefaultWorkflowID *string `json:"defaultWorkflowId"`
		// Discord: per-channel SOP mapping (channelId → workflowId).
		ChannelWorkflowIDs map[string]string `json:"channelWorkflowIds"`
		// Discord: default notification events (waiting/succeeded/failed/cancelled/pr_opened).
		NotifyEvents *[]string `json:"notifyEvents"`
		// Shared Discord bots are selectable from other projects.
		Shared *bool `json:"shared"`
		// PendingTargetAction decides what happens to queued Feishu/DingTalk
		// notifications of the previous target: "cancel" or "migrate".
		PendingTargetAction string `json:"pendingTargetAction"`
	}
	if !decode(c, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.BotID = strings.TrimSpace(req.BotID)
	req.Secret = strings.TrimSpace(req.Secret)
	if req.Name == "" || len([]rune(req.Name)) > 80 || req.BotID == "" || len(req.BotID) > 191 || len(req.Secret) > 512 {
		c.JSON(400, gin.H{"error": "Please fill in a valid name, app ID and secret"})
		return
	}
	// Clients without a channel field only ever managed WeCom Bots.
	channel := domain.NotificationBot{Channel: strings.TrimSpace(req.Channel)}.ChannelKind()
	if req.Channel != "" && req.Channel != channel {
		c.JSON(400, gin.H{"error": "Unsupported channels"})
		return
	}
	bot := domain.NotificationBot{ID: "bot-" + randomID(), ProjectID: strings.TrimSpace(req.ProjectID), Name: req.Name, Channel: channel, BotID: req.BotID, Enabled: req.Enabled, Health: "unchecked", WriteApproval: domain.BotWriteReadOnly}
	if old != nil {
		bot = *old
		bot.Name = req.Name
		bot.Enabled = req.Enabled
		if req.Channel != "" && channel != old.ChannelKind() {
			c.JSON(400, gin.H{"error": repo.ErrBotImmutableField.Error(), "code": "immutable_field"})
			return
		}
		channel = old.ChannelKind()
		if old.BotID != req.BotID {
			if channel != domain.BotChannelWeCom {
				c.JSON(400, gin.H{"error": repo.ErrBotImmutableField.Error(), "code": "immutable_field"})
				return
			}
			if req.Secret == "" {
				c.JSON(400, gin.H{"error": "When modifying the Bot ID, you must also fill in the new Secret"})
				return
			}
			bot.BotID = req.BotID
			bot.Target = nil
			bot.Health = "unchecked"
			bot.LastCheckedAt = nil
		}
	}
	if !botChannelOpen(channel) {
		c.JSON(409, gin.H{"error": "This channel is not yet open", "code": "channel_not_ready"})
		return
	}
	if req.WriteApproval != nil {
		switch mode := strings.TrimSpace(*req.WriteApproval); {
		case mode == domain.BotWriteReadOnly, mode == domain.BotWriteConfirm:
			// Web confirmation works on every channel: drafts run only
			// after the bound user confirms them on the platform page.
			bot.WriteApproval = mode
		case mode == domain.BotWriteAuto && (channel == domain.BotChannelWeCom || channel == domain.BotChannelDiscord):
			// WeCom historically auto-executed; Discord /task needs auto
			// (or confirm) to create requirements — readonly rejects /task.
			bot.WriteApproval = mode
		default:
			c.JSON(400, gin.H{"error": "This channel only supports read-only query or web page confirmation"})
			return
		}
	}
	if req.InteractionEnabled != nil {
		bot.InteractionEnabled = *req.InteractionEnabled
	}
	if channel == domain.BotChannelDingTalk {
		corp := ""
		if req.TenantKey != nil {
			corp = strings.TrimSpace(*req.TenantKey)
		}
		switch {
		case corp == "" && old == nil:
			c.JSON(400, gin.H{"error": "Please fill in the DingTalk company CorpId", "code": "tenant_required"})
			return
		case len(corp) > 191 || strings.ContainsAny(corp, " \t\r\n"):
			c.JSON(400, gin.H{"error": "DingTalk CorpId format is invalid"})
			return
		case corp != "" && old != nil && old.TenantState == domain.BotTenantLocked && corp != old.TenantKey:
			c.JSON(400, gin.H{"error": "The enterprise has been confirmed. Please create a new configuration to change the enterprise.", "code": "immutable_field"})
			return
		case corp != "":
			bot.TenantExpected = corp
			if user, ok := h.requestUser(c.Request, true); ok && user != nil {
				bot.TenantExpectedBy = user.ID
			}
		}
		if req.CardTemplateID != nil {
			tpl := strings.TrimSpace(*req.CardTemplateID)
			if len(tpl) > 128 || strings.ContainsAny(tpl, " \t\r\n/?#") {
				c.JSON(400, gin.H{"error": "DingTalk interactive card template ID format is invalid"})
				return
			}
			bot.CardTemplateID = tpl
		}
	}
	if channel == domain.BotChannelDiscord {
		if errMsg, code := applyDiscordBotSave(&bot, old, req.TenantKey, req.PublicKey, req.AllowedChannelIDs, req.DefaultWorkflowID, req.ChannelWorkflowIDs, req.NotifyEvents); errMsg != "" {
			body := gin.H{"error": errMsg}
			if code != "" {
				body["code"] = code
			}
			c.JSON(400, body)
			return
		}
		if req.Shared != nil {
			bot.Shared = *req.Shared
		}
		if user, ok := h.requestUser(c.Request, true); ok && user != nil && req.TenantKey != nil && strings.TrimSpace(*req.TenantKey) != "" {
			bot.TenantExpectedBy = user.ID
		}
	} else if req.Shared != nil && *req.Shared {
		c.JSON(400, gin.H{"error": "Only Discord bots can be shared across projects"})
		return
	}
	if req.Model != nil {
		model, err := normalizeFeatureModel(*req.Model)
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		// Preserve validation on the legacy, unqualified CodeBuddy field.
		// Explicit CLI IDs are checked by their own model service at runtime.
		if !assistantModelHasEnginePrefix(model) && !codeBuddyIsDefaultModel(model) &&
			(old == nil || old.Model != model) && !assistantCatalogLists(assistantKnownCatalog(), model) {
			c.JSON(400, gin.H{"error": errFeatureModel.Error()})
			return
		}
		bot.Model = model
	}
	if bot.Model == "" {
		bot.Model = domain.DefaultNotificationReportModel
	}
	if !h.access(c, bot.ProjectID, true) {
		return
	}
	if old == nil {
		if user, ok := h.requestUser(c.Request, true); ok && user != nil {
			bot.OwnerID = user.ID
		}
		if req.Secret == "" {
			c.JSON(400, gin.H{"error": "Creating a new robot requires Secret"})
			return
		}
	}
	if req.Secret != "" {
		bot.SecretConfigured = true
		bot.Health = "unchecked"
		bot.LastCheckedAt = nil
		// New channels verify the credential before anything is stored, outside
		// the database transaction; a failure keeps the previous configuration.
		if channel != domain.BotChannelWeCom {
			adapter, err := h.service.Interactions.Channel(bot)
			if err != nil {
				c.JSON(409, gin.H{"error": "This channel is not yet open", "code": "channel_not_ready"})
				return
			}
			verified, err := adapter.Verify(c.Request.Context(), bot, botinteraction.Credential{Secret: req.Secret})
			if err != nil {
				c.JSON(400, gin.H{"error": "Credential verification failed:" + err.Error(), "code": "credential_invalid"})
				return
			}
			bot.Health = "ready"
			now := time.Now().UTC()
			bot.LastCheckedAt = &now
			if verified.TenantName != "" {
				bot.TenantName = verified.TenantName
			}
		}
		if channel == domain.BotChannelDiscord {
			bot.SecretHint = botinteraction.MaskDiscordToken(req.Secret)
		}
	}
	// A target is accepted only after refreshing the real provider list. Never trust a posted name/type.
	if bot.InteractionEnabled {
		if bot.OwnerID == 0 {
			c.JSON(400, gin.H{"error": "Please log in to create a Bot that supports dialogue. The platform needs to record the creator’s execution identity."})
			return
		}
	}
	var switchedTarget *domain.BotChat
	if req.TargetID != nil {
		if *req.TargetID == "" {
			bot.Target = nil
		} else if channel != domain.BotChannelWeCom {
			// Feishu/DingTalk: a bound private-chat sender of this
			// configuration, accepted only after a trial send succeeded.
			if old == nil || req.Secret != "" {
				c.JSON(400, gin.H{"error": "Please save your credentials before selecting notification recipients"})
				return
			}
			unchanged := old.Target != nil && old.Target.ID == *req.TargetID && old.Target.VerifiedAt != nil
			if !unchanged {
				if !bot.Enabled {
					c.JSON(409, gin.H{"error": "Please enable this Bot first, then try sending and select notification recipients"})
					return
				}
				if pending, err := h.repo.PendingNotificationsForOtherTargets(bot.ID, *req.TargetID); err != nil {
					respond(c, err)
					return
				} else if pending > 0 && req.PendingTargetAction != "cancel" && req.PendingTargetAction != "migrate" {
					c.JSON(409, gin.H{"error": fmt.Sprintf("The original recipient still has %d notifications to be sent. Please choose to cancel or redirect to the new recipient.", pending), "code": "pending_deliveries", "pending": pending})
					return
				}
				target, err := h.service.VerifyPushTarget(c.Request.Context(), bot, *req.TargetID)
				if err != nil {
					var failed *notification.PushTargetError
					switch {
					case errors.As(err, &failed):
						c.JSON(502, gin.H{"error": "The trial delivery was unsuccessful and the recipient was not saved:" + failed.Error(), "code": "push_trial_failed", "outcome": failed.Result.Outcome})
					case errors.Is(err, notification.ErrPushTargetUnverified):
						msg := "Only members who have bound platform accounts in this Bot single chat can be selected"
						if channel == domain.BotChannelDiscord {
							msg = "Select a guild text channel from the locked server, or a bound member to open a DM channel (raw user IDs are not valid Targets)"
						}
						c.JSON(409, gin.H{"error": msg, "code": "push_target_unverified"})
					default:
						c.JSON(409, gin.H{"error": err.Error(), "code": "push_target_unavailable"})
					}
					return
				}
				bot.Target = &target
				switchedTarget = &target
			}
		} else {
			if old == nil || req.Secret != "" || old.BotID != req.BotID {
				c.JSON(400, gin.H{"error": "Please save your credentials before refreshing and choosing to receive sessions"})
				return
			}
			chats, err := h.service.Sessions(c.Request.Context(), bot)
			if err != nil {
				h.providerError(c, err)
				return
			}
			found := false
			for _, chat := range chats {
				if chat.ID == *req.TargetID {
					target := chat
					bot.Target = &target
					found = true
					break
				}
			}
			if !found {
				c.JSON(409, gin.H{"error": "The target session is no longer available, please refresh the list"})
				return
			}
			bot.Health = "ready"
			now := time.Now().UTC()
			bot.LastCheckedAt = &now
		}
	}
	saved, err := h.repo.SaveNotificationBotChecked(bot, req.Secret, req.ConfigVersion)
	if err != nil {
		botSaveError(c, err)
		return
	}
	if switchedTarget != nil && (req.PendingTargetAction == "cancel" || req.PendingTargetAction == "migrate") {
		if _, err := h.repo.SwitchNotificationTarget(saved.ID, *switchedTarget, req.PendingTargetAction); err != nil {
			respond(c, err)
			return
		}
	}
	stored, err := h.repo.NotificationBot(saved.ID)
	if err != nil {
		respond(c, err)
		return
	}
	if stored.ChannelKind() == domain.BotChannelDiscord {
		h.ensureDiscordDefaultBinding(stored)
		h.reregisterDiscordCommands(c.Request.Context(), stored, req.Secret)
	}
	c.JSON(200, stored)
}

// botChannelOpen reports the channels configurable in this release.
func botChannelOpen(channel string) bool {
	return channel == domain.BotChannelWeCom || channel == domain.BotChannelFeishu || channel == domain.BotChannelDingTalk || channel == domain.BotChannelDiscord
}

// applyDiscordBotSave validates Discord-specific fields and writes them onto bot.
// TenantExpected is set from TenantKey (Guild ID), matching DingTalk's CorpId flow.
func applyDiscordBotSave(bot *domain.NotificationBot, old *domain.NotificationBot, tenantKey, publicKey *string, allowedChannels *[]string, defaultWorkflowID *string, channelWorkflowIDs map[string]string, notifyEvents *[]string) (errMsg, code string) {
	guild := ""
	if tenantKey != nil {
		guild = strings.TrimSpace(*tenantKey)
	}
	switch {
	case guild == "" && old == nil:
		return "Please fill in the Discord Server Guild ID", "tenant_required"
	case len(guild) > 191 || strings.ContainsAny(guild, " \t\r\n"):
		return "Discord Server Guild ID format is invalid", ""
	case guild != "" && old != nil && old.TenantState == domain.BotTenantLocked && guild != old.TenantKey:
		return "The server has been confirmed. Please create a new configuration to change the server.", "immutable_field"
	case guild != "":
		bot.TenantExpected = guild
	}
	if publicKey != nil {
		pk := strings.TrimSpace(*publicKey)
		if len(pk) > 128 || (pk != "" && !discordPublicKeyHex(pk)) {
			return "Discord Public Key must be hexadecimal with no more than 128 characters", ""
		}
		bot.PublicKey = pk
	}
	if allowedChannels != nil {
		seen := map[string]struct{}{}
		out := make([]string, 0, len(*allowedChannels))
		for _, raw := range *allowedChannels {
			id := strings.TrimSpace(raw)
			if id == "" {
				continue
			}
			if len(id) > 32 || strings.ContainsAny(id, " \t\r\n") {
				return "Discord Channel ID format is invalid", ""
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
			if len(out) > 50 {
				return "Discord allows up to 50 channels", ""
			}
		}
		bot.AllowedChannelIDs = out
	}
	if defaultWorkflowID != nil {
		wf := strings.TrimSpace(*defaultWorkflowID)
		if len(wf) > 191 {
			return "Default SOP ID is too long", ""
		}
		bot.DefaultWorkflowID = wf
	}
	if channelWorkflowIDs != nil {
		out := make(map[string]string, len(channelWorkflowIDs))
		for ch, wf := range channelWorkflowIDs {
			ch, wf = strings.TrimSpace(ch), strings.TrimSpace(wf)
			if ch == "" || wf == "" {
				continue
			}
			if len(ch) > 32 || len(wf) > 191 || strings.ContainsAny(ch, " \t\r\n") {
				return "Channel to SOP mapping format is invalid", ""
			}
			out[ch] = wf
			if len(out) > 50 {
				return "Channels can be mapped to SOP at most 50", ""
			}
		}
		bot.ChannelWorkflowIDs = out
	}
	if notifyEvents != nil {
		out, errMsg := normalizeDiscordNotifyEvents(*notifyEvents)
		if errMsg != "" {
			return errMsg, ""
		}
		bot.NotifyEvents = out
	} else if old == nil && len(bot.NotifyEvents) == 0 {
		bot.NotifyEvents = []string{"waiting", "succeeded", "failed"}
	}
	return "", ""
}

func normalizeDiscordNotifyEvents(raw []string) ([]string, string) {
	seen := map[string]struct{}{}
	out := make([]string, 0, 5)
	for _, e := range raw {
		e = strings.ToLower(strings.TrimSpace(e))
		switch e {
		case "waiting", "succeeded", "failed", "cancelled", "pr_opened":
			if _, ok := seen[e]; ok {
				continue
			}
			seen[e] = struct{}{}
			out = append(out, e)
		case "":
			continue
		default:
			return nil, "Discord notify events only support waiting / succeeded / failed / cancelled / pr_opened"
		}
	}
	// waiting/failed SOP reminders are derived from the run-scope succeeded
	// binding; keep succeeded whenever either reminder event is selected.
	if _, ok := seen["succeeded"]; !ok {
		if _, waiting := seen["waiting"]; waiting {
			out = append([]string{"succeeded"}, out...)
		} else if _, failed := seen["failed"]; failed {
			out = append([]string{"succeeded"}, out...)
		}
	}
	return out, ""
}

// ensureDiscordDefaultBinding upserts a run-scope succeeded binding on the
// bot's default SOP when a verified Target is set. Waiting/failed reminders
// are derived via NodeReminderBindings from that binding. Without a Target,
// enqueueNotification cannot deliver SOP cards (origin /task still works),
// so no phantom binding is written. Re-saving does not duplicate the binding.
func (h *notificationHandlers) ensureDiscordDefaultBinding(bot domain.NotificationBot) {
	wfID := strings.TrimSpace(bot.DefaultWorkflowID)
	if wfID == "" || h == nil || h.repo == nil {
		return
	}
	events := bot.NotifyEvents
	if len(events) == 0 {
		events = []string{"waiting", "succeeded", "failed"}
	}
	runEvents := make([]string, 0, 3)
	seenRun := map[string]struct{}{}
	for _, e := range events {
		switch e {
		case "succeeded", "cancelled", "pr_opened":
			if _, ok := seenRun[e]; ok {
				continue
			}
			seenRun[e] = struct{}{}
			runEvents = append(runEvents, e)
		}
	}
	// LOOP workflow validation / WorkflowNotifications always center on
	// succeeded; keep it whenever any run-scope Discord event is selected.
	if len(runEvents) > 0 {
		if _, ok := seenRun["succeeded"]; !ok {
			runEvents = append([]string{"succeeded"}, runEvents...)
		}
	}
	// SOP binding needs a push Target; without one only origin chats deliver.
	wantBinding := len(runEvents) > 0 && bot.Target != nil
	wf, ok := h.repo.Workflow(wfID)
	if !ok || wf.ProjectID != bot.ProjectID || wf.Shared || wf.Generic {
		return
	}
	changed := false
	if wantBinding {
		found := false
		for i := range wf.Notifications {
			if wf.Notifications[i].BotID == bot.ID {
				found = true
				if wf.Notifications[i].Scope != "run" || !sameStringSet(wf.Notifications[i].Events, runEvents) {
					wf.Notifications[i] = domain.NotificationBinding{BotID: bot.ID, Scope: "run", Events: append([]string(nil), runEvents...)}
					changed = true
				}
				break
			}
		}
		if !found {
			if len(wf.Notifications) == 0 {
				wf.Notifications = []domain.NotificationBinding{{BotID: bot.ID, Scope: "run", Events: append([]string(nil), runEvents...)}}
				changed = true
			} else if wf.Notifications[0].BotID == bot.ID {
				wf.Notifications[0] = domain.NotificationBinding{BotID: bot.ID, Scope: "run", Events: append([]string(nil), runEvents...)}
				changed = true
			}
			// Another bot already owns the single LOOP notification slot; leave it.
		}
	} else {
		kept := wf.Notifications[:0]
		for _, b := range wf.Notifications {
			if b.BotID == bot.ID {
				changed = true
				continue
			}
			kept = append(kept, b)
		}
		wf.Notifications = kept
	}
	if !changed {
		return
	}
	if err := h.repo.PutWorkflow(wf); err != nil {
		log.Printf("discord default notification binding upsert failed: %v", err)
	}
}

func (h *notificationHandlers) reregisterDiscordCommands(ctx context.Context, bot domain.NotificationBot, postedSecret string) {
	if h == nil || h.repo == nil || h.service == nil || h.service.Interactions == nil {
		return
	}
	secret := strings.TrimSpace(postedSecret)
	if secret == "" {
		var err error
		secret, err = h.repo.BotCredential(bot.ID)
		if err != nil || secret == "" {
			return
		}
	}
	ch, err := h.service.Interactions.Channel(bot)
	if err != nil {
		return
	}
	reg, ok := ch.(interface {
		RegisterCommands(context.Context, domain.NotificationBot, string) error
	})
	if !ok {
		return
	}
	_ = reg.RegisterCommands(ctx, bot, secret)
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]struct{}{}
	for _, v := range a {
		seen[v] = struct{}{}
	}
	for _, v := range b {
		if _, ok := seen[v]; !ok {
			return false
		}
	}
	return true
}

func discordPublicKeyHex(s string) bool {
	if s == "" || len(s)%2 != 0 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

func botSaveError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, repo.ErrInteractiveBotAlreadyExists):
		c.JSON(409, gin.H{"error": "This app already has conversations enabled in another configuration, please reuse the original configuration", "code": "receive_slot_taken"})
	case errors.Is(err, repo.ErrBotConfigChanged):
		c.JSON(409, gin.H{"error": "The configuration has been modified by someone else, please refresh and try again.", "code": "config_changed"})
	case errors.Is(err, repo.ErrBotImmutableField):
		c.JSON(400, gin.H{"error": err.Error(), "code": "immutable_field"})
	case errors.Is(err, repo.ErrCredentialKeyMissing):
		c.JSON(503, gin.H{"error": "The platform is not configured with a credential encryption key and the Secret cannot be saved temporarily. Please contact the administrator.", "code": "credential_key_missing"})
	default:
		respond(c, err)
	}
}

// tenant reads the enterprise information the channel reports for the
// stored credential, shown next to the candidate on the confirmation page.
func (h *notificationHandlers) tenant(c *gin.Context) {
	bot, ok := h.find(c, true)
	if !ok {
		return
	}
	adapter, err := h.service.Interactions.Channel(bot)
	if err != nil || bot.ChannelKind() == domain.BotChannelWeCom {
		c.JSON(409, gin.H{"error": "There is no company confirmation for this channel", "code": "channel_not_ready"})
		return
	}
	secret, err := h.repo.BotCredential(bot.ID)
	if err != nil {
		c.JSON(409, gin.H{"error": "Bot credentials not available"})
		return
	}
	info := gin.H{"tenantState": bot.TenantState, "candidate": bot.TenantCandidate, "tenantKey": bot.TenantKey, "configVersion": bot.ConfigVersion}
	if verified, err := adapter.Verify(c.Request.Context(), bot, botinteraction.Credential{Secret: secret}); err == nil {
		info["queried"] = gin.H{"tenantKey": verified.TenantKey, "tenantName": verified.TenantName}
		if verified.TenantName != "" && verified.TenantName != bot.TenantName {
			_ = h.repo.SetBotTenantName(bot.ID, verified.TenantName)
		}
	} else {
		info["queryError"] = err.Error()
	}
	c.JSON(200, info)
}

// tenantConfirm locks the candidate enterprise scope (Bot managers only).
func (h *notificationHandlers) tenantConfirm(c *gin.Context) {
	bot, ok := h.find(c, true)
	if !ok {
		return
	}
	if !botBindingSameOrigin(c) {
		c.JSON(403, gin.H{"error": "Please operate from the platform page"})
		return
	}
	var req struct {
		TenantKey     string `json:"tenantKey"`
		ConfigVersion int64  `json:"configVersion"`
		Rediscover    bool   `json:"rediscover"`
	}
	if !decode(c, &req) {
		return
	}
	var saved domain.NotificationBot
	var err error
	if req.Rediscover {
		saved, err = h.repo.RediscoverBotTenant(bot.ID, req.ConfigVersion)
	} else {
		actor := int64(0)
		if user, ok := h.requestUser(c.Request, true); ok && user != nil {
			actor = user.ID
		}
		saved, err = h.repo.ConfirmBotTenant(bot.ID, strings.TrimSpace(req.TenantKey), req.ConfigVersion, actor)
	}
	switch {
	case errors.Is(err, repo.ErrBotTenantCandidate):
		c.JSON(409, gin.H{"error": "The enterprise candidate has changed or is inconsistent with the current credentials. Please refresh and confirm again.", "code": "tenant_candidate_mismatch"})
		return
	case err != nil:
		botSaveError(c, err)
		return
	}
	stored, err := h.repo.NotificationBot(saved.ID)
	if err != nil {
		respond(c, err)
		return
	}
	c.JSON(200, stored)
}

func (h *notificationHandlers) sessions(c *gin.Context) {
	bot, ok := h.find(c, true)
	if !ok {
		return
	}
	chats, err := h.service.Sessions(c.Request.Context(), bot)
	if err != nil && bot.ChannelKind() != domain.BotChannelWeCom {
		c.JSON(409, gin.H{"error": err.Error(), "code": "push_target_unavailable"})
		return
	}
	if err != nil {
		h.providerError(c, err)
		return
	}
	query := strings.ToLower(strings.TrimSpace(c.Query("q")))
	filtered := make([]domain.BotChat, 0, len(chats))
	for _, chat := range chats {
		if query == "" || strings.Contains(strings.ToLower(chat.Name), query) {
			filtered = append(filtered, chat)
		}
	}
	c.JSON(200, gin.H{"sessions": filtered, "total": len(chats), "checkedAt": time.Now().UTC()})
}
func (h *notificationHandlers) test(c *gin.Context) {
	bot, ok := h.find(c, true)
	if !ok {
		return
	}
	if bot.Target == nil {
		c.JSON(400, gin.H{"error": "Please select and save the receiving session first"})
		return
	}
	if bot.ChannelKind() != domain.BotChannelWeCom {
		// The test re-runs the trial send and refreshes the verification.
		target, err := h.service.VerifyPushTarget(c.Request.Context(), bot, bot.Target.ID)
		var failed *notification.PushTargetError
		switch {
		case errors.As(err, &failed):
			c.JSON(502, gin.H{"error": failed.Error(), "code": "push_trial_failed", "outcome": failed.Result.Outcome})
		case err != nil:
			c.JSON(409, gin.H{"error": err.Error(), "code": "push_target_unavailable"})
		default:
			c.JSON(200, gin.H{"success": true, "targetName": target.Name})
		}
		return
	}
	content := "### Platform notification test\nRobot:" + bot.Name + "This is a test notification and does not represent actual task status."
	now := time.Now().UTC()
	item := domain.NotificationDelivery{ID: "test-" + randomID(), ProjectID: bot.ProjectID, BotID: bot.ID, EventType: "test", TargetID: bot.Target.ID, TargetName: bot.Target.Name, Content: content, Status: "sending", Attempts: 1, LeaseToken: randomID(), CreatedAt: now, NextAttemptAt: now}
	until := now.Add(2 * time.Minute)
	item.LeaseUntil = &until
	if err := h.repo.CreateNotificationDelivery(item); err != nil {
		respond(c, err)
		return
	}
	if err := h.service.Send(c.Request.Context(), bot, bot.Target.ID, content); err != nil {
		status := "failed"
		var pe *notification.ProviderError
		if errors.As(err, &pe) {
			switch pe.Code {
			case 850003, 853004:
				status = "awaiting_authorization"
			case 404:
				status = "target_unavailable"
			}
		}
		_ = h.repo.FinishNotification(item, status, err.Error(), now)
		h.providerError(c, err)
		return
	}
	if err := h.repo.FinishNotification(item, "sent", "", now); err != nil {
		respond(c, err)
		return
	}
	c.JSON(200, gin.H{"success": true, "targetName": bot.Target.Name})
}

// verifyTarget sends a trial proactive message to a bound member without
// changing the notification target, so the member becomes a verified push
// target (for example before switching an expired DingTalk reply).
func (h *notificationHandlers) verifyTarget(c *gin.Context) {
	bot, ok := h.find(c, true)
	if !ok {
		return
	}
	if bot.ChannelKind() == domain.BotChannelWeCom {
		c.JSON(409, gin.H{"error": "Enterprise WeChat does not require trial launch verification", "code": "state_conflict"})
		return
	}
	if !botBindingSameOrigin(c) {
		c.JSON(403, gin.H{"error": "Please operate from the platform page"})
		return
	}
	var req struct {
		TargetID string `json:"targetId"`
	}
	if !decode(c, &req) {
		return
	}
	target, err := h.service.VerifyPushTarget(c.Request.Context(), bot, strings.TrimSpace(req.TargetID))
	var failed *notification.PushTargetError
	switch {
	case errors.As(err, &failed):
		c.JSON(502, gin.H{"error": "The trial launch was unsuccessful:" + failed.Error(), "code": "push_trial_failed", "outcome": failed.Result.Outcome})
	case errors.Is(err, notification.ErrPushTargetUnverified):
		c.JSON(409, gin.H{"error": "It can only be sent on a trial basis to members who have bound their platform accounts in this Bot single chat.", "code": "push_target_unverified"})
	case err != nil:
		c.JSON(409, gin.H{"error": err.Error(), "code": "push_target_unavailable"})
	default:
		c.JSON(200, target)
	}
}

func (h *notificationHandlers) providerError(c *gin.Context, err error) {
	code := 0
	var pe *notification.ProviderError
	if errors.As(err, &pe) {
		code = pe.Code
	}
	c.JSON(502, gin.H{"error": err.Error(), "code": code})
}
func (h *notificationHandlers) deliveries(c *gin.Context) {
	projectID := strings.TrimSpace(c.Query("projectId"))
	if !h.access(c, projectID, false) {
		return
	}
	items, err := h.repo.NotificationDeliveries(projectID)
	if err != nil {
		respond(c, err)
		return
	}
	c.JSON(200, items)
}
func (h *notificationHandlers) retry(c *gin.Context) {
	projectID := strings.TrimSpace(c.Query("projectId"))
	if !h.access(c, projectID, true) {
		return
	}
	// Only a Bot manager may resend to its configured recipient.
	items, err := h.repo.NotificationDeliveries(projectID)
	if err != nil {
		respond(c, err)
		return
	}
	for _, item := range items {
		if item.ID == c.Param("deliveryId") {
			bot, err := h.repo.NotificationBot(item.BotID)
			if err != nil {
				c.JSON(404, gin.H{"error": "Robot deleted"})
				return
			}
			if !h.managed(c, bot) {
				return
			}
			if c.Request.URL.Path == "/api/notification-deliveries/"+item.ID+"/confirm" {
				actor := int64(0)
				if user, ok := h.requestUser(c.Request, true); ok && user != nil {
					actor = user.ID
				}
				err = h.repo.ConfirmNotificationReceived(projectID, item.ID, actor)
				if errors.Is(err, gorm.ErrRecordNotFound) {
					c.JSON(409, gin.H{"error": "Only records with unknown delivery results can confirm receipt."})
					return
				}
				respond(c, err)
				return
			}
			err = h.repo.RetryNotification(projectID, item.ID)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				c.JSON(409, gin.H{"error": "The current record cannot be retried"})
				return
			}
			respond(c, err)
			return
		}
	}
	c.JSON(404, gin.H{"error": "Send record does not exist"})
}

func (h *notificationHandlers) preview(c *gin.Context) {
	var req struct {
		ProjectID  string                     `json:"projectId"`
		Binding    domain.NotificationBinding `json:"binding"`
		SourceType string                     `json:"sourceType"`
	}
	if !decode(c, &req) {
		return
	}
	if !h.access(c, req.ProjectID, false) {
		return
	}
	project, _ := h.repo.Project(req.ProjectID)
	values := map[string]string{"project": project.Name, "workflow": "requirements delivery process", "node": "Implement function", "status": "node completed", "issue.title": "Login verification optimization", "issue.id": "Example requirements", "task.name": "Daily progress summary", "input": "Optimize login verification and complete verification", "error": "Sample error (only available on failure)"}
	if req.Binding.Scope == "run" {
		values["status"] = "LOOP completed"
		values["node"] = "All nodes"
	}
	if req.SourceType == "schedule_job" || req.SourceType == "assistant_task" {
		values["status"] = "Task completed"
	}
	result := "Login verification optimization has been completed and relevant tests have been passed.\n\n```notification\n{\"title\":\"Login verification optimization progress\",\"summary\":\"Verification optimization has been completed, and relevant tests have passed.\",\"body\":\"Verification optimization has been completed, and relevant tests have passed. Manual acceptance can be carried out later.\"}\n```"
	if req.Binding.Scope == "run" {
		result = domain.BuildWorkflowNotificationResult(domain.Run{WorkflowSnapshot: domain.WorkflowDefinition{Name: "requirements delivery process", Nodes: []domain.WorkflowNode{{ID: "plan", Name: "needs analysis"}, {ID: "impl", Name: "Implementation and verification"}}}, Nodes: map[string]*domain.NodeRun{"plan": {Status: "succeeded", Output: "Acceptance criteria have been defined"}, "impl": {Status: "succeeded", Output: result}}})
	}
	content, source, err := domain.RenderNotification(req.Binding, domain.NotificationContext{Values: values, Result: result, Fallback: "Sample execution completed", SourceType: req.SourceType})
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	link := h.service.PublicAddress() + "/#/runs/example"
	content = strings.ReplaceAll(content, domain.NotificationURLMarker, link)
	c.JSON(200, gin.H{"content": content, "contentSource": source, "note": "Sample preview, no message is sent; AI content is generated during actual execution"})
}
