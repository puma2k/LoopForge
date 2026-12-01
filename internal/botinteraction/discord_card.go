package botinteraction

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// discordCardComponents builds Discord message components for a push card.
// Waiting cards get action-row buttons; a Done card (Status set) clears them.
func discordCardComponents(card *PushCard) []map[string]any {
	if card == nil || card.Status != "" || len(card.Actions) == 0 {
		return nil
	}
	buttons := make([]map[string]any, 0, len(card.Actions))
	for _, a := range card.Actions {
		label := discordCardButtonLabel(a)
		if label == "" {
			continue
		}
		buttons = append(buttons, map[string]any{
			"type":      2,
			"style":     discordCardButtonStyle(a),
			"label":     truncateRunes(label, 80),
			"custom_id": EncodeDiscordCardCustomID(a.Key, card.DeliveryID),
		})
	}
	if len(buttons) == 0 {
		return nil
	}
	rows := make([]map[string]any, 0, (len(buttons)+4)/5)
	for i := 0; i < len(buttons); i += 5 {
		end := i + 5
		if end > len(buttons) {
			end = len(buttons)
		}
		rows = append(rows, map[string]any{"type": 1, "components": buttons[i:end]})
	}
	return rows
}

func discordCardButtonLabel(a PushCardAction) string {
	switch a.Key {
	case "approve":
		return "✅ Tiếp tục"
	case "retry":
		return "🔁 Thử lại kèm ghi chú"
	case "cancel":
		return "❌ Hủy chạy"
	}
	if strings.TrimSpace(a.Text) != "" {
		return a.Text
	}
	return pushCardActionLabel(a.Key)
}

func discordCardButtonStyle(a PushCardAction) int {
	switch {
	case a.Key == "approve":
		return 3 // success
	case a.Key == "retry":
		return 1 // primary
	case a.Key == "cancel" || a.Danger:
		return 4 // danger
	default:
		return 2 // secondary
	}
}

// discordApprovalContent is the plain-text body of a Discord approval message.
func discordApprovalContent(card *PushCard) string {
	if card == nil {
		return ""
	}
	lines := []string{}
	head := strings.TrimSpace(card.Tag)
	if card.Title != "" {
		if head != "" {
			head += ": " + card.Title
		} else {
			head = card.Title
		}
	}
	if head != "" {
		lines = append(lines, head)
	}
	if card.Status != "" {
		lines = append(lines, card.Status)
	}
	if card.Body != "" {
		lines = append(lines, card.Body)
	}
	if card.Reason != "" {
		lines = append(lines, "Reason: "+card.Reason)
	}
	if card.Required != "" {
		lines = append(lines, card.requiredLabel()+": "+card.Required)
	}
	for _, row := range card.Rows {
		lines = append(lines, row[0]+": "+row[1])
	}
	if card.Hint != "" {
		lines = append(lines, card.Hint)
	}
	if card.DetailsURL != "" {
		lines = append(lines, "View details:", card.DetailsURL)
	}
	return strings.Join(lines, "\n")
}

// DiscordDisabledComponents is an empty component list that clears buttons.
func DiscordDisabledComponents() []map[string]any {
	return []map[string]any{}
}

// EditDiscordMessage PATCHes a channel message's content and components.
func EditDiscordMessage(ctx context.Context, apiBase, token, channelID, messageID, content string, components []map[string]any) error {
	channelID = strings.TrimSpace(channelID)
	messageID = strings.TrimSpace(messageID)
	token = strings.TrimSpace(token)
	if channelID == "" || messageID == "" || token == "" {
		return fmt.Errorf("missing discord edit target")
	}
	ch := newDiscordChannel()
	if strings.TrimSpace(apiBase) != "" {
		ch.api = strings.TrimRight(strings.TrimSpace(apiBase), "/")
	}
	body := map[string]any{"content": content}
	if components == nil {
		body["components"] = []map[string]any{}
	} else {
		body["components"] = components
	}
	target := ch.apiBase() + "/channels/" + url.PathEscape(channelID) + "/messages/" + url.PathEscape(messageID)
	status, data, err := ch.doJSON(ctx, http.MethodPatch, target, token, body)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("discord edit message http %d", status)
	}
	_ = data
	return nil
}

// DiscordRetryModal is the type-9 modal payload for a retry-with-note flow.
func DiscordRetryModal(deliveryID string) map[string]any {
	return map[string]any{
		"custom_id": EncodeDiscordCardCustomID("retry", deliveryID),
		"title":     "Thử lại kèm ghi chú",
		"components": []map[string]any{
			{
				"type": 1,
				"components": []map[string]any{
					{
						"type":        4,
						"custom_id":   DiscordModalNoteField,
						"label":       "Ghi chú",
						"style":       2,
						"required":    false,
						"max_length":  1000,
						"placeholder": "Lý do thử lại (tuỳ chọn)",
					},
				},
			},
		},
	}
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
