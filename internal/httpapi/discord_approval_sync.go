package httpapi

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"context"
	"log"
	"strings"
)

// disableDiscordApprovalCards edits Discord approval messages so buttons are
// removed after a decision (IM or web). Failures are non-fatal: the engine
// decision already landed; the chat card is best-effort sync.
func (h *assistantHandlers) disableDiscordApprovalCards(ctx context.Context, bot domain.NotificationBot, delivery domain.NotificationDelivery, status string) {
	if h == nil || h.repo == nil {
		return
	}
	if bot.ChannelKind() != domain.BotChannelDiscord {
		// Web decisions pass an empty bot; look up Discord deliveries for the run.
		h.disableDiscordApprovalCardsForRun(ctx, delivery.RunID, delivery.NodeID, status)
		return
	}
	h.editDiscordDeliveryCard(ctx, bot, delivery, status)
}

func (h *assistantHandlers) disableDiscordApprovalCardsForRun(ctx context.Context, runID, nodeID, status string) {
	if strings.TrimSpace(runID) == "" {
		return
	}
	items, err := h.repo.RunNodeActionDeliveries(runID, nodeID)
	if err != nil || len(items) == 0 {
		return
	}
	seen := map[string]struct{}{}
	for _, item := range items {
		if item.PlatformMessageID == "" || item.TargetID == "" {
			continue
		}
		key := item.BotID + "|" + item.PlatformMessageID
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		bot, err := h.repo.NotificationBot(item.BotID)
		if err != nil || bot.ChannelKind() != domain.BotChannelDiscord {
			continue
		}
		h.editDiscordDeliveryCard(ctx, bot, item, status)
	}
}

func (h *assistantHandlers) editDiscordDeliveryCard(ctx context.Context, bot domain.NotificationBot, delivery domain.NotificationDelivery, status string) {
	if delivery.PlatformMessageID == "" || delivery.TargetID == "" {
		return
	}
	secret, err := h.repo.BotCredential(bot.ID)
	if err != nil || strings.TrimSpace(secret) == "" {
		return
	}
	content := strings.TrimSpace(status)
	if content == "" {
		content = "Handled; check the run status on the platform."
	}
	if err := botinteraction.EditDiscordMessage(ctx, "", secret, delivery.TargetID, delivery.PlatformMessageID, content, botinteraction.DiscordDisabledComponents()); err != nil {
		log.Printf("discord approval card edit failed")
	}
}

func (h *runsHandlers) syncDiscordApprovalAfterWeb(ctx context.Context, runID, nodeID, status string) {
	if h == nil || h.assistant == nil {
		return
	}
	h.assistant.disableDiscordApprovalCardsForRun(ctx, runID, nodeID, status)
}
