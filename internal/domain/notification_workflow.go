package domain

import (
	"encoding/json"
	"slices"
	"strings"
)

// WorkflowNotifications selects one LOOP Bot, with compatibility for legacy node bindings.
// Explicit LOOP configuration takes precedence over all node configuration.
func WorkflowNotifications(w WorkflowDefinition) []NotificationBinding {
	var selected *NotificationBinding
	if len(w.Notifications) > 0 {
		b := w.Notifications[0]
		selected = &b
	}
	// Prefer legacy LOOP configuration to individual node settings.
	if selected == nil {
		for _, node := range w.Nodes {
			for _, b := range node.Notifications {
				if b.Scope == "run" {
					copy := b
					selected = &copy
					break
				}
			}
			if selected != nil {
				break
			}
		}
	}
	if selected == nil {
		for _, node := range w.Nodes {
			if len(node.Notifications) > 0 {
				b := node.Notifications[0]
				b.ContentMode = "ai"
				b.Template = ""
				b.AIInstruction = ""
				selected = &b
				break
			}
		}
	}
	if selected == nil || selected.BotID == "" {
		return nil
	}
	selected.Scope = "run"
	// Completion always fires on succeeded; preserve optional run-scope extras
	// (cancelled / pr_opened) from the stored Discord/SOP binding.
	events := []string{"succeeded"}
	for _, e := range selected.Events {
		if (e == "cancelled" || e == "pr_opened") && !slices.Contains(events, e) {
			events = append(events, e)
		}
	}
	selected.Events = events
	selected.ContentMode = "ai"
	return []NotificationBinding{*selected}
}

// Node reminders always use platform status and never reuse an AI completion report.
func NodeReminderBindings(bindings []NotificationBinding) []NotificationBinding {
	out := []NotificationBinding{}
	for _, b := range bindings {
		events := []string{"waiting", "failed"}
		out = append(out, NotificationBinding{BotID: b.BotID, Events: events, Scope: "node", WaitingPolicy: "actionable", Template: "### {{status}}\nRequirement: {{issue.title}}\nLOOP: {{workflow}}\nNode: {{node}}\n{{error}}\nView details: {{url}}"})
	}
	return out
}

// BuildWorkflowNotificationResult combines contributions from every node in graph order.
// No model call occurs inside a database transaction or during notification retries.
func BuildWorkflowNotificationResult(run Run) string {
	sections := []string{}
	generatedAny, simulated := false, false
	budget := 1200
	if count := len(run.WorkflowSnapshot.Nodes); count > 0 {
		budget = 6000 / count
		if budget > 1800 {
			budget = 1800
		}
	}
	for _, node := range run.WorkflowSnapshot.Nodes {
		status, result, errorText := "Not run", "", ""
		if nr := run.Nodes[node.ID]; nr != nil {
			status = nr.Status
			if label, ok := map[string]string{"succeeded": "Completed", "failed": "Failed", "skipped": "Skipped", "pending": "Not run", "running": "Running", "waiting_approval": "Waiting for human"}[status]; ok {
				status = label
			}
			result = nr.Output
			errorText = nr.Error
		}
		ai, plain, generated := ParseNotificationResult(result)
		if generated {
			generatedAny = true
			simulated = simulated || ai.Simulated
			plain = ai.Body
			if plain == "" {
				plain = ai.Summary
			}
		}
		section := "### " + NotificationText(node.Name, 160) + " (" + status + ")"
		if text := NotificationText(plain, budget); text != "" {
			section += "\n" + text
		}
		if errorText != "" {
			section += "\nFailure reason: " + NotificationText(errorText, 600)
		}
		sections = append(sections, section)
	}
	body := strings.Join(sections, "\n\n")
	if !generatedAny {
		return body
	}
	content := AINotificationContent{Title: run.WorkflowSnapshot.Name + " · LOOP completed", Summary: body, Body: body, Simulated: simulated}
	raw, _ := json.Marshal(content)
	return body + "\n\n```notification\n" + string(raw) + "\n```"
}
