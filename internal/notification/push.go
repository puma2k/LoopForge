package notification

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Feishu and DingTalk notifications are sent through the channel PushSender
// to a bound private-chat sender that passed a trial send. They work for
// notification-only configurations (interaction disabled).

// pushIdempotencyWindow is how long an unknown Feishu send may be retried
// with the same uuid (Feishu de-duplicates for one hour).
const pushIdempotencyWindow = 55 * time.Minute

// ErrPushTargetUnverified: the target is not a bound sender of this
// configuration or no trial send succeeded.
var ErrPushTargetUnverified = repo.ErrNotificationTargetUnverified

// PushTargetError is a failed trial send with the classified evidence.
type PushTargetError struct{ Result botinteraction.SendResult }

func (e *PushTargetError) Error() string {
	if e.Result.SafeDetail != "" {
		return e.Result.SafeDetail
	}
	return "test send failed: " + string(e.Result.Outcome)
}

func pushChannel(bot domain.NotificationBot) bool {
	return bot.ChannelKind() != domain.BotChannelWeCom
}

// pushTargets lists selectable notification Targets. Feishu/DingTalk use bound
// private-chat senders; Discord lists locked-guild text channels plus bound
// members (DM candidates — Target stores the opened DM channel ID after verify).
func (s *Service) pushTargets(bot domain.NotificationBot) ([]domain.BotChat, error) {
	if bot.TenantState != domain.BotTenantLocked {
		return nil, errors.New("enterprise is not confirmed yet; cannot choose notification recipients")
	}
	if bot.ChannelKind() == domain.BotChannelDiscord {
		return s.discordPushTargets(bot)
	}
	return s.Store.BotPushTargets(bot)
}

func (s *Service) discordPushTargets(bot domain.NotificationBot) ([]domain.BotChat, error) {
	out := []domain.BotChat{}
	if api, token, err := s.discordTargetAPI(bot); err == nil {
		guild := strings.TrimSpace(bot.TenantKey)
		if guild == "" {
			guild = strings.TrimSpace(bot.TenantExpected)
		}
		channels, err := api.ListGuildTextChannels(context.Background(), token, guild)
		if err != nil {
			return nil, err
		}
		allow := map[string]struct{}{}
		for _, id := range bot.AllowedChannelIDs {
			id = strings.TrimSpace(id)
			if id != "" {
				allow[id] = struct{}{}
			}
		}
		for _, ch := range channels {
			if len(allow) > 0 {
				if _, ok := allow[ch.ID]; !ok {
					continue
				}
			}
			name := "#" + ch.Name
			item := domain.BotChat{ID: ch.ID, Name: name, Type: "group"}
			if bot.Target != nil && bot.Target.ID == ch.ID && bot.Target.VerifiedAt != nil {
				item.VerifiedAt = bot.Target.VerifiedAt
				item.Name = bot.Target.Name
			}
			out = append(out, item)
		}
	}
	members, err := s.Store.BotPushTargets(bot)
	if err != nil {
		return nil, err
	}
	for _, m := range members {
		// Bound members are DM candidates; after verify the Target ID is the
		// DM channel snowflake, not the user id.
		m.Name = "DM · " + m.Name
		if bot.Target != nil && bot.Target.Type == "single" && bot.Target.VerifiedAt != nil {
			// Surface the verified DM channel once, under its channel id.
			continue
		}
		out = append(out, m)
	}
	if bot.Target != nil && bot.Target.Type == "single" && bot.Target.VerifiedAt != nil {
		found := false
		for _, t := range out {
			if t.ID == bot.Target.ID {
				found = true
				break
			}
		}
		if !found {
			out = append(out, *bot.Target)
		}
	}
	return out, nil
}

func (s *Service) discordTargetAPI(bot domain.NotificationBot) (botinteraction.DiscordTargetAPI, string, error) {
	if s.Interactions == nil {
		return nil, "", errors.New("Discord channel is not ready")
	}
	ch, err := s.Interactions.Channel(bot)
	if err != nil {
		return nil, "", err
	}
	api, ok := ch.(botinteraction.DiscordTargetAPI)
	if !ok {
		return nil, "", errors.New("Discord channel list is not available")
	}
	token, err := s.Store.BotCredential(bot.ID)
	if err != nil || strings.TrimSpace(token) == "" {
		return nil, "", errors.New("bot credentials unavailable; please re-enter the Secret")
	}
	return api, token, nil
}

// checkPushTarget re-reads the target binding before every send.
func (s *Service) checkPushTarget(bot domain.NotificationBot, sender string, requireVerified bool) (domain.BotUserBinding, error) {
	if bot.TenantState != domain.BotTenantLocked {
		return domain.BotUserBinding{}, errors.New("enterprise is not confirmed yet")
	}
	binding, err := s.Store.BotPushTarget(bot, sender)
	if err != nil {
		return binding, ErrPushTargetUnverified
	}
	if requireVerified && binding.TargetVerifiedAt == nil {
		return binding, ErrPushTargetUnverified
	}
	if !botinteraction.ProjectVisible(s.Store, bot.ProjectID, binding.UserID) {
		return binding, errors.New("the recipient's platform account no longer has access to this project")
	}
	return binding, nil
}

// VerifyPushTarget sends a trial message and, on confirmed delivery, records
// verification. Feishu/DingTalk verify a bound sender; Discord verifies a guild
// text channel or opens a DM channel for a bound user (Target stores the DM
// channel ID, never the raw user snowflake).
func (s *Service) VerifyPushTarget(ctx context.Context, bot domain.NotificationBot, sender string) (domain.BotChat, error) {
	if !bot.Enabled {
		return domain.BotChat{}, errors.New("bot is disabled")
	}
	if bot.ChannelKind() == domain.BotChannelDiscord {
		return s.verifyDiscordPushTarget(ctx, bot, sender)
	}
	binding, err := s.checkPushTarget(bot, sender, false)
	if err != nil {
		return domain.BotChat{}, err
	}
	var target domain.BotChat
	targets, err := s.Store.BotPushTargets(bot)
	if err != nil {
		return target, err
	}
	for _, t := range targets {
		if t.ID == sender {
			target = t
		}
	}
	if target.ID == "" {
		return target, ErrPushTargetUnverified
	}
	now := time.Now().UTC()
	if err := s.trialPush(ctx, bot, &target, "single", now); err != nil {
		return target, err
	}
	if err := s.Store.MarkBotPushTargetVerified(bot, sender, binding.UserID, now); err != nil {
		return target, err
	}
	target.VerifiedAt = &now
	return target, nil
}

func (s *Service) verifyDiscordPushTarget(ctx context.Context, bot domain.NotificationBot, targetID string) (domain.BotChat, error) {
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return domain.BotChat{}, ErrPushTargetUnverified
	}
	if bot.TenantState != domain.BotTenantLocked {
		return domain.BotChat{}, errors.New("enterprise is not confirmed yet")
	}
	now := time.Now().UTC()

	// Re-verify an already saved DM/guild channel Target by channel id.
	if bot.Target != nil && bot.Target.ID == targetID && bot.Target.VerifiedAt != nil {
		target := *bot.Target
		chatType := "group"
		if target.Type == "single" {
			chatType = "single"
		}
		if err := s.trialPush(ctx, bot, &target, chatType, now); err != nil {
			return target, err
		}
		target.VerifiedAt = &now
		return target, nil
	}

	api, token, err := s.discordTargetAPI(bot)
	if err != nil {
		return domain.BotChat{}, err
	}
	guild := strings.TrimSpace(bot.TenantKey)
	if guild == "" {
		guild = strings.TrimSpace(bot.TenantExpected)
	}
	channels, err := api.ListGuildTextChannels(ctx, token, guild)
	if err != nil {
		return domain.BotChat{}, err
	}
	for _, ch := range channels {
		if ch.ID != targetID {
			continue
		}
		target := domain.BotChat{ID: ch.ID, Name: "#" + ch.Name, Type: "group"}
		if err := s.trialPush(ctx, bot, &target, "group", now); err != nil {
			return target, err
		}
		target.VerifiedAt = &now
		return target, nil
	}

	// Bound user → open DM channel, trial to DM channel id (never store user id).
	binding, err := s.checkPushTarget(bot, targetID, false)
	if err != nil {
		// Reject raw user snowflakes (and unknown ids) treated as channels
		// without opening a DM.
		return domain.BotChat{}, ErrPushTargetUnverified
	}
	dmID, err := api.OpenDMChannel(ctx, token, targetID)
	if err != nil {
		return domain.BotChat{}, err
	}
	if dmID == "" || dmID == targetID {
		return domain.BotChat{}, errors.New("Discord DM channel could not be opened")
	}
	name := "DM"
	targets, _ := s.Store.BotPushTargets(bot)
	for _, t := range targets {
		if t.ID == targetID {
			name = "DM · " + t.Name
			break
		}
	}
	_ = binding
	target := domain.BotChat{ID: dmID, Name: name, Type: "single"}
	if err := s.trialPush(ctx, bot, &target, "single", now); err != nil {
		return target, err
	}
	target.VerifiedAt = &now
	return target, nil
}

func (s *Service) trialPush(ctx context.Context, bot domain.NotificationBot, target *domain.BotChat, chatType string, now time.Time) error {
	content := "Platform notification test\nBot: " + bot.Name + "\nThis is a test message to confirm project notifications can reach you; it does not reflect a real task status."
	item := domain.NotificationDelivery{ID: "test-" + randomToken(), ProjectID: bot.ProjectID, BotID: bot.ID, EventType: "test", TargetID: target.ID, TargetName: target.Name, TargetType: target.Type, Content: content, Status: "sending", Attempts: 1, LeaseToken: randomToken(), CreatedAt: now, NextAttemptAt: now}
	until := now.Add(2 * time.Minute)
	item.LeaseUntil = &until
	if err := s.Store.CreateNotificationDelivery(item); err != nil {
		return err
	}
	begun, _, _, err := s.Store.BeginNotificationPush(item)
	if err != nil {
		return err
	}
	res := s.Interactions.Push(ctx, bot, botinteraction.OutboundMessage{InteractionID: item.ID, ChatID: target.ID, ChatType: chatType, Text: content, SendKey: begun.SendKey})
	finish := repo.NotificationPushResult{Status: "failed", Detail: res.SafeDetail, Next: now}
	switch res.Outcome {
	case botinteraction.Delivered:
		finish = repo.NotificationPushResult{Status: "sent", Next: now, PlatformMessageID: res.PlatformMessageID}
	case botinteraction.Unknown:
		finish.Status = "send_unknown"
	}
	if err := s.Store.FinishNotificationPush(item, finish); err != nil {
		return err
	}
	if res.Outcome != botinteraction.Delivered {
		return &PushTargetError{Result: res}
	}
	return nil
}

// processPush sends one claimed Feishu/DingTalk delivery.
func (s *Service) processPush(ctx context.Context, item *domain.NotificationDelivery, bot domain.NotificationBot, content string, beforeSend func() error) (bool, error) {
	now := time.Now().UTC()
	done := func(res repo.NotificationPushResult) (bool, error) {
		if res.Next.IsZero() {
			res.Next = now
		}
		return true, s.Store.FinishNotificationPush(*item, res)
	}
	if _, err := s.checkDeliveryTarget(bot, *item); err != nil {
		return done(repo.NotificationPushResult{Status: "target_unavailable", Detail: err.Error()})
	}
	if beforeSend != nil {
		if err := beforeSend(); err != nil {
			return done(repo.NotificationPushResult{Status: "expired", Detail: err.Error()})
		}
	}
	begun, elapsed, resumed, err := s.Store.BeginNotificationPush(*item)
	if err != nil {
		return true, err
	}
	idempotent := botinteraction.PushIdempotent(bot)
	if resumed && (!idempotent || time.Duration(elapsed)*time.Microsecond > pushIdempotencyWindow) {
		// An earlier attempt of this generation may have reached the
		// platform and cannot be de-duplicated: stop for manual review.
		return done(repo.NotificationPushResult{Status: "send_unknown", Detail: "previous send was interrupted; delivery is unconfirmed—verify receipt or send again"})
	}
	msg := botinteraction.OutboundMessage{InteractionID: item.ID, ChatID: item.TargetID, ChatType: "single", Text: plainNotificationText(content), SendKey: begun.SendKey}
	if item.TargetType == "group" {
		msg.ChatType = "group"
	}
	// Waiting and failed nodes get an action card when the Bot receives
	// messages (the click comes back on its connection).
	if bot.InteractionEnabled && item.NodeID != "" && (item.EventType == "waiting" || item.EventType == "failed") {
		msg.Card = s.Interactions.PushCardFor(*item, content, s.runURL(item.RunID))
	}
	res := s.Interactions.Push(ctx, bot, msg)
	retryAt := now.Add(notificationBackoff(item.Attempts))
	switch res.Outcome {
	case botinteraction.Delivered:
		return done(repo.NotificationPushResult{Status: "sent", PlatformMessageID: res.PlatformMessageID})
	case botinteraction.NotDelivered:
		// Nothing was sent this time, but an earlier attempt of this
		// generation (resumed) may have been: keep its start time.
		if item.Attempts >= 5 {
			if resumed {
				return done(repo.NotificationPushResult{Status: "send_unknown", Detail: "first send result unknown and later retries failed; verify receipt or send again"})
			}
			return done(repo.NotificationPushResult{Status: "failed", Detail: "multiple sends failed: " + res.SafeDetail})
		}
		return done(repo.NotificationPushResult{Status: "pending", Detail: res.SafeDetail, Next: retryAt, KeepStarted: resumed})
	case botinteraction.Rejected:
		if resumed {
			return done(repo.NotificationPushResult{Status: "send_unknown", Detail: "previous send result unknown and retry was rejected; verify receipt or send again"})
		}
		status := "failed"
		if res.Code == "invalid_staff" || res.Code == "target_missing" {
			status = "target_unavailable"
		}
		return done(repo.NotificationPushResult{Status: status, Detail: res.SafeDetail})
	default:
		if idempotent && item.Attempts < 5 && time.Duration(elapsed)*time.Microsecond < pushIdempotencyWindow {
			return done(repo.NotificationPushResult{Status: "pending", Detail: res.SafeDetail + "; will retry with the same send key", Next: now.Add(5 * time.Second), KeepStarted: true})
		}
		return done(repo.NotificationPushResult{Status: "send_unknown", Detail: res.SafeDetail})
	}
}

// checkDeliveryTarget checks the receiver of a delivery before each send.
// LOOP notifications go to the configured, trial-verified member. Messages
// back to the chat a run was started from need no trial send: a private
// origin must still be a bound sender with access to the project; a group
// origin needs the confirmed enterprise.
// Discord LOOP deliveries to a verified guild/DM channel Target (type group
// or verified bot.Target) do not require Feishu-style user bindings.
func (s *Service) checkDeliveryTarget(bot domain.NotificationBot, item domain.NotificationDelivery) (domain.BotUserBinding, error) {
	if bot.ChannelKind() == domain.BotChannelDiscord {
		if item.Origin != domain.NotificationOriginChat {
			if bot.TenantState != domain.BotTenantLocked {
				return domain.BotUserBinding{}, errors.New("enterprise is not confirmed yet")
			}
			if bot.Target != nil && bot.Target.ID == item.TargetID && bot.Target.VerifiedAt != nil {
				return domain.BotUserBinding{}, nil
			}
			if item.TargetType == "group" && bot.Target != nil && bot.Target.ID == item.TargetID && bot.Target.VerifiedAt != nil {
				return domain.BotUserBinding{}, nil
			}
			return domain.BotUserBinding{}, ErrPushTargetUnverified
		}
		if item.TargetType == "group" {
			if bot.TenantState != domain.BotTenantLocked {
				return domain.BotUserBinding{}, errors.New("enterprise is not confirmed yet")
			}
			return domain.BotUserBinding{}, nil
		}
		// Discord origin DM/thread: channel id is enough (no Feishu binding).
		if item.TargetID != "" {
			return domain.BotUserBinding{}, nil
		}
		return domain.BotUserBinding{}, ErrPushTargetUnverified
	}
	if item.Origin != domain.NotificationOriginChat {
		return s.checkPushTarget(bot, item.TargetID, true)
	}
	if item.TargetType == "group" {
		if bot.TenantState != domain.BotTenantLocked {
			return domain.BotUserBinding{}, errors.New("enterprise is not confirmed yet")
		}
		return domain.BotUserBinding{}, nil
	}
	return s.checkPushTarget(bot, item.TargetID, false)
}

func notificationBackoff(attempts int) time.Duration {
	delay := time.Duration(1<<min(attempts, 6)) * 10 * time.Second
	jitter := make([]byte, 1)
	_, _ = rand.Read(jitter)
	return delay + time.Duration(jitter[0]%10)*time.Second
}

var (
	plainLinkPattern    = regexp.MustCompile(`\[([^\]\n]*)\]\((https?://[^)\s]+)\)`)
	plainHeadingPattern = regexp.MustCompile(`(?m)^#{1,6}[ \t]+`)
	plainQuotePattern   = regexp.MustCompile(`(?m)^>[ \t]?`)
	plainFontPattern    = regexp.MustCompile(`</?font[^>]*>`)
)

// plainNotificationText turns the WeCom Markdown of rendered notifications
// into plain text for Feishu and DingTalk text messages. Links keep the URL
// on its own line so chat clients do not swallow surrounding characters.
func plainNotificationText(content string) string {
	out := plainLinkPattern.ReplaceAllStringFunc(content, func(m string) string {
		parts := plainLinkPattern.FindStringSubmatch(m)
		label := strings.TrimSpace(parts[1])
		if label == "" || label == parts[2] {
			return "\n" + parts[2] + "\n"
		}
		return label + ":\n" + parts[2] + "\n"
	})
	out = plainHeadingPattern.ReplaceAllString(out, "")
	out = plainQuotePattern.ReplaceAllString(out, "")
	out = plainFontPattern.ReplaceAllString(out, "")
	out = strings.ReplaceAll(out, "**", "")
	for strings.Contains(out, "\n\n\n") {
		out = strings.ReplaceAll(out, "\n\n\n", "\n\n")
	}
	return strings.TrimSpace(out)
}

// runURL is the run page on the platform, or empty without a public URL.
func (s *Service) runURL(runID string) string {
	address := s.PublicAddress()
	if runID == "" || !domain.UsablePublicURL(address) {
		return ""
	}
	return address + "/#/runs/" + url.PathEscape(runID)
}
