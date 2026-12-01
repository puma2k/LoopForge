package botinteraction

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
)

var ErrCardExpired = errors.New("this node is no longer waiting for this action")

// ErrCardDeliveryUnknown: the card may have reached the chat but the platform
// did not confirm it; the notification needs manual review, not a resend.
var ErrCardDeliveryUnknown = errors.New("WeCom message delivery result needs verification")

func ActionsForDelivery(store *repo.Store, item domain.NotificationDelivery) []map[string]any {
	run, ok := store.RunState(item.RunID)
	if !ok {
		return nil
	}
	node := run.Nodes[item.NodeID]
	if node == nil || node.Attempt != item.Attempt || node.ReworkCount != item.ReworkCount || (item.EventType == "waiting" && node.Status != "waiting_approval") || (item.EventType == "failed" && node.Status != "failed") {
		return nil
	}
	actions := []map[string]any{}
	button := func(text, key string) {
		style := 1
		if key == "pass" || key == "decline" || key == "reject" || key == "cancel" || (key == "retry" && node.Status == "waiting_approval") {
			style = 4
		}
		actions = append(actions, map[string]any{"text": text, "key": key, "style": style})
	}
	switch node.Status {
	case "waiting_approval":
		if domain.TerminalRunStatus(run.Status) {
			return nil
		}
		if nodeQuestion(node) != "" {
			// A question wants an answer, not approve or a bare retry.
			button("Submit answer", "answer")
		} else if strings.Contains(node.Activity, "Paused by the user") {
			button("Continue", "resume")
		} else if strings.Contains(node.Activity, "turns exhausted") || strings.Contains(node.Activity, "whether to retry") || strings.Contains(strings.ToLower(node.Error), "max turns") {
			button("Retry", "retry")
			button("Do not retry", "decline")
		} else {
			button("Approve", "approve")
			if run.Status != "running" {
				button("Retry", "retry")
			}
			if n, ok := snapshotNode(run, item.NodeID); ok && n.RejectTo != "" {
				button("Rework", "reject")
			}
			button("Cancel run", "cancel")
		}
	case "failed":
		button("Retry", "retry")
		if n, ok := snapshotNode(run, item.NodeID); ok && n.Type == "script" {
			button("Pass manually", "pass")
		}
	default:
		return nil
	}
	return actions
}
func handledCard(id, text string) map[string]any {
	return map[string]any{"card_type": "button_interaction", "task_id": id, "main_title": map[string]string{"title": text}, "button_list": []map[string]any{{"text": "Received", "key": "handled", "style": 3}}}
}

// NodeQuestion returns the question of a waiting-node delivery whose node
// still asks it at the notified attempt, or "".
func (s *Service) NodeQuestion(item domain.NotificationDelivery) string {
	if item.EventType != "waiting" || item.NodeID == "" {
		return ""
	}
	run, ok := s.Store.RunState(item.RunID)
	if !ok {
		return ""
	}
	nr := run.Nodes[item.NodeID]
	if nr == nil || nr.Attempt != item.Attempt || nr.ReworkCount != item.ReworkCount {
		return ""
	}
	return nodeQuestion(nr)
}

// nodeQuestion is what a waiting node asks a human. Prefer domain.Question;
// also accept the engine activity "Awaiting human confirmation" so cards keep
// working if domain still keys the older Chinese or alternate English wording.
func nodeQuestion(n *domain.NodeRun) string {
	if q := n.Question(); q != "" {
		return q
	}
	if n == nil || n.Status != "waiting_approval" || n.GateResult == nil || n.GateResult.Decision != "human" {
		return ""
	}
	if n.Activity != "Awaiting human confirmation" && n.Activity != "Waiting for human confirmation" && n.Activity != "等待人工确认" {
		return ""
	}
	return strings.TrimSpace(n.GateResult.ActionRequired)
}

// WeComNodeQuestionRefPrefix marks the delivery ID on the first line.
const WeComNodeQuestionRefPrefix = "Question ref: "

// WithNodeQuestion prepares the WeCom text, including the delivery reference
// that identifies the exact node attempt when the message is quoted.
func WithNodeQuestion(content, question string, delivery domain.NotificationDelivery) string {
	if !strings.Contains(content, question) {
		content = strings.TrimRight(content, "\n") + "\nQuestion: " + domain.NotificationText(question, 1200)
	}
	if !strings.Contains(content, "How to reply:") && !strings.Contains(content, "回答方式：") {
		content += "\n" + domain.NodeAnswerHint(domain.BotChannelWeCom, delivery.TargetType)
	}
	return WeComNodeQuestionRefPrefix + delivery.ID + "\n" + content
}

func (s *Service) QueueNotificationCard(ctx context.Context, bot domain.NotificationBot, item domain.NotificationDelivery, content string, detailsURL ...string) error {
	actions := ActionsForDelivery(s.Store, item)
	if len(actions) == 0 {
		return ErrCardExpired
	}
	run, ok := s.Store.RunState(item.RunID)
	if !ok {
		return ErrCardExpired
	}
	card := notificationCard(run, item, actions, content)
	if detail := notificationCardDetails(run, item, content, detailsURL...); detail != "" {
		_, err := s.Store.EnqueueBotInteraction(domain.BotInteraction{ID: notificationInteractionID(bot.ID, "notification_details", item), BotID: bot.ID, Action: "notification_details", DeliveryID: item.ID, Content: detail}, item.TargetType, item.TargetID)
		if err != nil {
			return err
		}
	}
	if len(detailsURL) > 0 && detailsURL[0] != "" {
		card["jump_list"] = []map[string]any{{"type": 1, "title": "View details", "url": detailsURL[0]}}
	}
	data, _ := json.Marshal(card)
	id := notificationInteractionID(bot.ID, "notification", item)
	_, err := s.Store.EnqueueBotInteraction(domain.BotInteraction{ID: id, BotID: bot.ID, Action: "notification", DeliveryID: item.ID, Content: content, Quote: string(data)}, item.TargetType, item.TargetID)
	if err != nil {
		return err
	}
	if err = s.Store.RequeueBotCard(id); err != nil {
		return err
	}
	record, err := s.waitSent(ctx, id, "card")
	if err == nil && record.LastError != "" {
		return ErrCardExpired
	}
	return err
}

// waitSent waits for the send result of a queued platform message.
func (s *Service) waitSent(ctx context.Context, id, what string) (domain.BotInteraction, error) {
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		record, err := s.Store.BotInteraction(id)
		if err != nil {
			return record, err
		}
		switch record.Status {
		case domain.BotReplyFailed:
			switch record.TerminalReason {
			case domain.BotTerminalTargetUnavailable:
				return record, ErrWeComOriginUnavailable
			case domain.BotTerminalNotificationExpired:
				return record, ErrCardExpired
			}
			return record, errors.New("WeCom " + what + " send failed; check the conversation and Bot authorization")
		case domain.BotReplyUnknown:
			return record, ErrCardDeliveryUnknown
		case domain.BotCancelled:
			return record, errors.New("bot is disabled or deleted; " + what + " was not sent")
		case "replied":
			return record, nil
		}
		select {
		case <-ctx.Done():
			return record, ctx.Err()
		case <-ticker.C:
		}
	}
}
func (s *Service) NotificationCardTask(bot domain.NotificationBot, item domain.BotInteraction, conv domain.BotConversation) (domain.NotificationDelivery, error) {
	delivery, err := s.Store.NotificationDelivery(item.DeliveryID)
	if err != nil || delivery.BotID != bot.ID || delivery.ProjectID != bot.ProjectID {
		return delivery, ErrCardExpired
	}
	if item.CardTaskID != "" && !s.notificationCardTaskMatches(bot.ID, delivery, item.CardTaskID) {
		return delivery, ErrCardExpired
	}
	if delivery.TargetID != conv.ChatID || delivery.TargetType != conv.ChatType || time.Since(delivery.CreatedAt) > 24*time.Hour {
		return delivery, ErrCardExpired
	}
	if delivery.Status != "sent" && delivery.Status != "sending" && delivery.Status != "pending" {
		return delivery, ErrCardExpired
	}
	allowed := ActionsForDelivery(s.Store, delivery)
	for _, a := range allowed {
		if a["key"] == item.Action {
			return delivery, nil
		}
	}
	return delivery, ErrCardExpired
}
func actionLabel(action string) string {
	return map[string]string{"approve": "Approve and continue", "retry": "Retry node", "pass": "Pass manually", "cancel": "Cancel run"}[strings.TrimSpace(action)]
}

// Card text fields are plain text. Keep the reason visible above context rows,
// instead of embedding a long Markdown notification in the clipped subtitle.
func notificationCard(run domain.Run, item domain.NotificationDelivery, actions []map[string]any, content string) map[string]any {
	reason, required := cardReason(run, item, content)
	// Keep WeCom sub_title_text within the historical ~112-rune budget.
	body := "Reason: " + cardText(reason, 71)
	if required != "" {
		body += "\nNeeded: " + cardText(required, 24)
	}
	issue := notificationCardIssue(content)
	title := issue
	if isNoLinkedIssue(title) {
		title = run.WorkflowSnapshot.Name
	}
	rows := []map[string]string{
		{"keyname": "Issue", "value": cardText(issue, 26)},
		{"keyname": "Node", "value": cardText(item.SourceName, 26)},
		{"keyname": "LOOP", "value": cardText(run.WorkflowSnapshot.Name, 26)},
	}
	for _, action := range actions {
		if action["key"] == "reject" {
			if target := cardReworkTarget(run, item.NodeID); target != "" {
				rows = append(rows, map[string]string{"keyname": "Rework to", "value": cardText(target, 26)})
			}
			break
		}
	}
	buttons, menu := notificationCardActions(actions)
	card := map[string]any{"card_type": "button_interaction", "task_id": item.ID,
		"source":         map[string]any{"desc": map[string]string{"waiting": "Awaiting human confirmation", "failed": "Execution failed"}[item.EventType], "desc_color": 2},
		"main_title":     map[string]string{"title": cardText(title, 26), "desc": "Node: " + cardText(item.SourceName, 26)},
		"sub_title_text": body, "horizontal_content_list": rows, "button_list": buttons}
	if menu != nil {
		card["action_menu"] = menu
	}
	return card
}

// cardReason is the short explanation shown on action cards: the gate
// summary, the node error or the first content line.
func cardReason(run domain.Run, item domain.NotificationDelivery, content string) (string, string) {
	reason, required := "", ""
	node := run.Nodes[item.NodeID]
	if node != nil {
		if node.GateResult != nil {
			reason = node.GateResult.Summary
			if strings.TrimSpace(reason) == "" {
				reason = node.GateResult.Reason
			}
			required = node.GateResult.ActionRequired
		}
		if strings.TrimSpace(reason) == "" {
			reason = node.Error
		}
	}
	if strings.TrimSpace(reason) == "" {
		for _, line := range strings.Split(content, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") || isCardMetaLine(line) {
				continue
			}
			reason = line
			break
		}
	}
	if strings.TrimSpace(reason) == "" {
		if item.EventType == "waiting" {
			reason = "This step requires human confirmation before continuing."
		} else {
			reason = "The node failed; check the run details."
		}
	}
	return reason, required
}

func isCardMetaLine(line string) bool {
	for _, prefix := range []string{"Issue:", "Requirement:", "需求：", "Question:", "问题：", "How to reply:", "回答方式：", "LOOP:", "LOOP：", "SOP:", "SOP：", "Node:", "节点：", "View details:", "查看详情："} {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

func notificationCardIssue(content string) string {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		for _, prefix := range []string{"Issue:", "Requirement:", "需求："} {
			if issue, ok := strings.CutPrefix(line, prefix); ok && strings.TrimSpace(issue) != "" {
				return strings.TrimSpace(issue)
			}
		}
	}
	return noLinkedIssue
}

const noLinkedIssue = "No linked issue"

func isNoLinkedIssue(title string) bool {
	return title == noLinkedIssue || title == "未关联需求"
}

// Keep long evidence intact in a companion Markdown message; the enterprise
// card fields are designed for short summaries and do not support expansion.
func notificationCardDetails(run domain.Run, item domain.NotificationDelivery, content string, detailsURL ...string) string {
	node := run.Nodes[item.NodeID]
	if node == nil {
		return ""
	}
	reason, required := node.Error, ""
	findings := []domain.GateFinding{}
	if node.GateResult != nil {
		if strings.TrimSpace(node.GateResult.Reason) != "" {
			reason = node.GateResult.Reason
		}
		required = node.GateResult.ActionRequired
		findings = node.GateResult.Findings
	}
	if len([]rune(reason)) <= 76 && len([]rune(required)) <= 28 && len(findings) == 0 {
		return ""
	}
	text := "### " + notificationCardIssue(content) + "\nNode: " + item.SourceName + "\nLOOP: " + run.WorkflowSnapshot.Name + "\n\n**Reason**\n" + reason
	if required != "" {
		text += "\n\n**Action needed**\n" + required
	}
	for _, finding := range findings {
		text += "\n\n- " + finding.Title + "\n" + finding.Evidence
	}
	text += "\n\nUse the action card that follows to handle this."
	footer := ""
	if len(detailsURL) > 0 {
		if link, err := url.Parse(detailsURL[0]); err == nil && (link.Scheme == "http" || link.Scheme == "https") && link.Host != "" {
			footer = "\n\n[View run details](" + link.String() + ")"
		}
	}
	return domain.NotificationText(text, 16000-len(footer)) + footer
}

func cardText(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	text = strings.NewReplacer("**", "", "`", "").Replace(text)
	runes := []rune(text)
	if len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return text
}

func (s *socket) updateActionCard(ctx context.Context, item domain.BotInteraction, result string, finish bool) error {
	state := s.streamState(item.ID)
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.finished {
		return nil
	}
	card := handledCard(item.CardTaskID, "Processing, please wait")
	if finish {
		title := "Action incomplete"
		if strings.Contains(result, "action completed") || strings.Contains(result, "操作已完成") {
			title = "Action completed"
		} else if strings.Contains(strings.ToLower(result), "expired") || strings.Contains(result, "过期") {
			title = "Reminder expired"
		}
		card["main_title"] = map[string]string{"title": title, "desc": cardText(result, 30)}
		card["sub_title_text"] = cardText(result, 112)
		card["button_list"] = []map[string]any{{"text": title, "key": "handled", "style": 4}}
	}
	err := s.request(ctx, "aibot_respond_update_msg", item.RequestID, map[string]any{"response_type": "update_template_card", "template_card": card})
	if err == nil {
		state.finished = finish
	}
	return err
}

// Keep every available operation visible. Three-column cards need short
// labels; the card's context row explicitly identifies the rework target.
func notificationCardActions(actions []map[string]any) ([]map[string]any, map[string]any) {
	labels := map[string]string{"answer": "Submit answer", "approve": "Approve and continue", "retry": "Rerun", "reject": "Rework", "pass": "Pass manually", "resume": "Continue run", "decline": "Do not retry", "cancel": "Cancel run"}
	if len(actions) > 2 {
		labels = map[string]string{"answer": "Submit answer", "approve": "Approve", "retry": "Retry", "reject": "Rework", "pass": "Pass", "resume": "Continue", "decline": "Do not retry", "cancel": "Cancel"}
	}
	buttons := []map[string]any{}
	for _, action := range actions {
		key, _ := action["key"].(string)
		text := labels[key]
		if text == "" {
			text, _ = action["text"].(string)
		}
		button := map[string]any{}
		for k, v := range action {
			button[k] = v
		}
		button["text"] = text
		buttons = append(buttons, button)
	}
	return buttons, nil
}
func cardReworkTarget(run domain.Run, nodeID string) string {
	node, ok := snapshotNode(run, nodeID)
	if !ok || node.RejectTo == "" {
		return ""
	}
	if target, ok := snapshotNode(run, node.RejectTo); ok {
		return target.Name
	}
	return ""
}

// snapshotNode returns the definition of node id frozen in the run's workflow
// snapshot. Node IDs are unique per workflow (enforced on save), so the first
// match is the only one.
func snapshotNode(run domain.Run, id string) (domain.WorkflowNode, bool) {
	for _, node := range run.WorkflowSnapshot.Nodes {
		if node.ID == id {
			return node, true
		}
	}
	return domain.WorkflowNode{}, false
}
