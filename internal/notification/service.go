package notification

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Service struct {
	Store          *repo.Store
	Provider       Provider
	GenerateReport ReportGenerator
	Interactions   *botinteraction.Service
	// PublicURL is the address AGENTFLOW_PUBLIC_URL configured at startup.
	// Read it through PublicAddress, which lets a platform administrator
	// override it on the management page without a redeploy.
	PublicURL string
}

// PublicAddress is the platform's external address: what a platform
// administrator saved on the management page, else AGENTFLOW_PUBLIC_URL, else
// empty. It is read on every use (a single primary-key row) so a change on the
// page applies to the next link the platform builds, and it is the only reader
// of PublicURL that link builders should use.
func (s *Service) PublicAddress() string {
	if s == nil {
		return ""
	}
	if s.Store != nil {
		if stored := strings.TrimRight(strings.TrimSpace(s.Store.PlatformSettings().PublicURL), "/"); stored != "" {
			return stored
		}
	}
	return strings.TrimRight(strings.TrimSpace(s.PublicURL), "/")
}

func New(s *repo.Store) *Service {
	base := strings.TrimRight(os.Getenv("AGENTFLOW_PUBLIC_URL"), "/")
	provider := NewCLIProvider()
	svc := &Service{Store: s, Provider: provider, PublicURL: base, Interactions: botinteraction.New(s)}
	svc.Interactions.PublicURL = svc.PublicAddress
	// The WeCom channel verifies credentials through the signed bootstrap and
	// pushes through the current Provider (replaceable in tests). WeCom
	// notification delivery keeps calling Provider directly (cards and the
	// chat list come from wecom-cli); Feishu and DingTalk deliveries go
	// through the channel PushSender (push.go).
	svc.Interactions.ConfigureWeCom(provider.Verify, func(ctx context.Context, botID, secret, target, content string) botinteraction.SendResult {
		return classifyProviderSend(svc.Provider.Send(ctx, botID, secret, target, content))
	})
	return svc
}

// classifyProviderSend maps wecom-cli outcomes to delivery evidence. Platform
// error codes and local content validation are explicit rejections;
// any other failure may have happened after the CLI submitted the message.
func classifyProviderSend(err error) botinteraction.SendResult {
	if err == nil {
		return botinteraction.SendResult{Outcome: botinteraction.Delivered}
	}
	var pe *ProviderError
	if errors.As(err, &pe) {
		return botinteraction.SendResult{Outcome: botinteraction.Rejected, Code: strconv.Itoa(pe.Code), SafeDetail: pe.Error()}
	}
	if errors.Is(err, errNotificationContentLength) {
		return botinteraction.SendResult{Outcome: botinteraction.Rejected, Code: "invalid_content", SafeDetail: err.Error()}
	}
	return botinteraction.SendResult{Outcome: botinteraction.Unknown, Code: "unconfirmed", SafeDetail: err.Error()}
}
func (s *Service) secret(bot domain.NotificationBot) (string, error) {
	secret, err := s.Store.BotCredential(bot.ID)
	if err != nil || secret == "" {
		return "", errors.New("bot credentials unavailable; re-enter the Secret")
	}
	return secret, nil
}
func randomToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// Sessions lists selectable notification targets: the wecom-cli chat list,
// or the bound private-chat senders of a Feishu/DingTalk configuration.
func (s *Service) Sessions(ctx context.Context, bot domain.NotificationBot) ([]domain.BotChat, error) {
	if pushChannel(bot) {
		return s.pushTargets(bot)
	}
	secret, err := s.secret(bot)
	if err != nil {
		return nil, err
	}
	chats, err := s.Provider.Sessions(ctx, bot.BotID, secret)
	health := "ready"
	if err != nil {
		health = "error"
		var pe *ProviderError
		if errors.As(err, &pe) && pe.awaitingAuthorization() {
			health = "awaiting_authorization"
		}
	}
	if updateErr := s.Store.SetNotificationBotHealth(bot.ID, health); updateErr != nil && err == nil {
		return nil, updateErr
	}
	return chats, err
}

var errNotificationExpired = errors.New("the node no longer needs human handling")

func (s *Service) Send(ctx context.Context, bot domain.NotificationBot, targetID, content string) error {
	return s.send(ctx, bot, targetID, content, nil)
}
func (s *Service) send(ctx context.Context, bot domain.NotificationBot, targetID, content string, beforeSend func() error, delivery ...domain.NotificationDelivery) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if !bot.Enabled {
		return errors.New("bot is disabled")
	}
	chats, err := s.Sessions(ctx, bot)
	if err != nil {
		return err
	}
	found := false
	for _, chat := range chats {
		if chat.ID == targetID {
			found = true
		}
	}
	if !found {
		return &ProviderError{Code: 404, Message: "recipient session is currently unavailable; interact with the bot then refresh the list"}
	}
	secret, err := s.secret(bot)
	if err != nil {
		return err
	}
	if beforeSend != nil {
		if err := beforeSend(); err != nil {
			return err
		}
	}
	if len(delivery) > 0 && s.Interactions != nil {
		if question := s.Interactions.NodeQuestion(delivery[0]); question != "" {
			return s.Provider.Send(ctx, bot.BotID, secret, targetID, botinteraction.WithNodeQuestion(content, question, delivery[0]))
		}
	}
	if len(delivery) > 0 && bot.InteractionEnabled && s.Interactions != nil && delivery[0].NodeID != "" && delivery[0].TargetType != "" && (delivery[0].EventType == "waiting" || delivery[0].EventType == "failed") {
		detailURL := ""
		if address := s.PublicAddress(); domain.UsablePublicURL(address) {
			detailURL = address + "/#/runs/" + url.PathEscape(delivery[0].RunID)
		}
		return s.Interactions.QueueNotificationCard(ctx, bot, delivery[0], content, detailURL)
	}
	return s.Provider.Send(ctx, bot.BotID, secret, targetID, content)
}

// sendWeComOrigin sends a message back to the WeCom conversation a run was
// started from, over the Bot's live connection (no wecom-cli session list):
// waiting and failed nodes as action cards, the rest as text.
func (s *Service) sendWeComOrigin(ctx context.Context, bot domain.NotificationBot, item domain.NotificationDelivery, content string, beforeSend func() error) error {
	if !bot.Enabled || !bot.InteractionEnabled || s.Interactions == nil {
		return &ProviderError{Code: 404, Message: "WeCom bot chat is not enabled; cannot send back to the originating session"}
	}
	if err := s.Interactions.CheckWeComOriginTarget(bot, item); err != nil {
		return err
	}
	if beforeSend != nil {
		if err := beforeSend(); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if question := s.Interactions.NodeQuestion(item); question != "" {
		return s.Interactions.SendChatPost(ctx, bot, item, botinteraction.WithNodeQuestion(content, question, item))
	}
	if item.NodeID != "" && (item.EventType == "waiting" || item.EventType == "failed") {
		return s.Interactions.QueueNotificationCard(ctx, bot, item, content, s.runURL(item.RunID))
	}
	return s.Interactions.SendChatPost(ctx, bot, item, content)
}

// BotWorkersEnabled reads AGENTFLOW_BOT_WORKERS_ENABLED (default true). The
// upgrade maintenance window starts the new version with false: neither the
// conversation receivers nor the notification sender run, and Bot
// configuration writes are refused, while DDL and backfills are applied.
func BotWorkersEnabled() bool {
	raw := strings.TrimSpace(os.Getenv("AGENTFLOW_BOT_WORKERS_ENABLED"))
	if raw == "" {
		return true
	}
	enabled, err := strconv.ParseBool(raw)
	return err != nil || enabled
}

func (s *Service) Start(ctx context.Context) {
	if !BotWorkersEnabled() {
		log.Printf("bot workers disabled by AGENTFLOW_BOT_WORKERS_ENABLED=false: conversation receivers and notification delivery are not started")
		return
	}
	if n, err := s.Store.UnmigratedNotificationBots(); err == nil && n > 0 {
		log.Printf("bot workers: %d Bot configuration(s) lack physical columns (config_version=0); run migrations/036_enterprise_im_channels.sql — they do not receive messages until then", n)
	}
	if s.Interactions != nil {
		s.Interactions.Start(ctx)
	}
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				for i := 0; i < 10; i++ {
					processed, err := s.ProcessOne(ctx)
					if err != nil || !processed {
						break
					}
				}
			}
		}
	}()
}

// waitingNodeStale reports whether the node a waiting notification refers to
// is no longer waiting for the same approval round (run finished, node gone,
// status changed, or a newer attempt/rework has started).
func waitingNodeStale(run domain.Run, item domain.NotificationDelivery) bool {
	node := run.Nodes[item.NodeID]
	return domain.TerminalRunStatus(run.Status) || node == nil || node.Status != "waiting_approval" || node.Attempt != item.Attempt || node.ReworkCount != item.ReworkCount
}

func (s *Service) ProcessOne(ctx context.Context) (bool, error) {
	token := make([]byte, 16)
	if _, err := rand.Read(token); err != nil {
		return false, err
	}
	now := time.Now().UTC()
	item, err := s.Store.ClaimNotification(now, hex.EncodeToString(token))
	if err != nil || item == nil {
		return false, err
	}
	finish := func(status, detail string) (bool, error) {
		return true, s.Store.FinishNotification(*item, status, detail, now)
	}
	if now.Sub(item.CreatedAt) > 24*time.Hour {
		return finish("expired", "notification has expired")
	}
	bot, err := s.Store.NotificationBot(item.BotID)
	if err != nil {
		return finish("cancelled", "bot was deleted")
	}
	if !bot.Enabled {
		return finish("cancelled", "bot is disabled")
	}
	if bot.ProjectID != item.ProjectID && !(bot.ChannelKind() == domain.BotChannelDiscord && bot.Shared) {
		return finish("cancelled", "notification project mismatch")
	}
	if item.SourceType == "schedule_job" {
		job, ok := s.Store.ScheduleJob(item.SourceID)
		if !ok || job.ProjectID != item.ProjectID {
			return finish("cancelled", "scheduled task was deleted or project changed")
		}
	}
	if item.SourceType == "assistant_task" && !s.Store.AssistantTaskExists(item.ProjectID, item.SourceID) {
		return finish("cancelled", "AI assistant task was deleted or project changed")
	}
	if item.RunID != "" {
		run, ok := s.Store.RunState(item.RunID)
		if !ok {
			return finish("expired", "run was deleted")
		}
		if item.EventType == "waiting" && item.WaitingPolicy != "event" && waitingNodeStale(run, *item) {
			return finish("expired", "the node no longer needs human handling")
		}
	}
	if item.EventType == "waiting" && item.WaitingPolicy == "event" {
		run, _ := s.Store.RunState(item.RunID)
		if waitingNodeStale(run, *item) {
			item.Content += "\n\nThis message records entering a waiting state; that wait has already ended, so do not act on the old reminder."
		}
	}
	if item.ReportState == "pending" {
		if err := s.generateReport(ctx, item); err != nil {
			return true, err
		}
		frozen, err := s.Store.FreezeNotificationReport(*item)
		if err != nil || !frozen {
			return true, err
		}
	}
	content := item.Content
	link := "View it in the platform run history"
	if address := s.PublicAddress(); domain.UsablePublicURL(address) {
		if item.SourceType == "schedule_job" {
			link = address + "/#/issues"
		} else if item.SourceType == "assistant_task" {
			link = address + "/#/dashboard"
		} else {
			link = address + "/#/runs/" + url.PathEscape(item.RunID)
		}
	}
	content = strings.ReplaceAll(content, domain.NotificationURLMarker, link)
	if item.ContentSource == "" {
		content = strings.ReplaceAll(content, "{{url}}", link)
	}
	beforeSend := func() error {
		if item.EventType != "waiting" || item.WaitingPolicy == "event" {
			return nil
		}
		run, ok := s.Store.RunState(item.RunID)
		if !ok {
			return errNotificationExpired
		}
		if waitingNodeStale(run, *item) {
			return errNotificationExpired
		}
		return nil
	}
	if pushChannel(bot) {
		return s.processPush(ctx, item, bot, content, beforeSend)
	}
	if item.Origin == domain.NotificationOriginChat {
		err = s.sendWeComOrigin(ctx, bot, *item, content, beforeSend)
	} else {
		err = s.send(ctx, bot, item.TargetID, content, beforeSend, *item)
	}
	if errors.Is(err, errNotificationExpired) || errors.Is(err, botinteraction.ErrCardExpired) {
		return finish("expired", err.Error())
	}
	if errors.Is(err, botinteraction.ErrWeComOriginUnavailable) {
		return finish("target_unavailable", err.Error())
	}
	if errors.Is(err, botinteraction.ErrCardDeliveryUnknown) {
		return finish("send_unknown", err.Error())
	}
	if err == nil {
		return finish("sent", "")
	}
	status := "pending"
	detail := "send failed; waiting to retry"
	var pe *ProviderError
	if errors.As(err, &pe) {
		detail = pe.Error()
		switch {
		case pe.awaitingAuthorization():
			status = "awaiting_authorization"
		case pe.Code == 404:
			status = "target_unavailable"
		}
	}
	if item.Attempts >= 5 && status == "pending" {
		status = "failed"
		detail = "multiple sends failed; check the notification channel and retry"
	}
	delay := time.Duration(1<<min(item.Attempts, 6)) * 10 * time.Second
	jitter := make([]byte, 1)
	_, _ = rand.Read(jitter)
	delay += time.Duration(jitter[0]%10) * time.Second
	return true, s.Store.FinishNotification(*item, status, detail, now.Add(delay))
}
