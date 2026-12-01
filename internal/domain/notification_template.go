package domain

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const NotificationURLMarker = "__AGENTFLOW_NOTIFICATION_URL__"

var notificationVariable = regexp.MustCompile(`\{\{\s*([a-zA-Z_][a-zA-Z0-9_.]*)\s*\}\}`)
var notificationJSONBlock = regexp.MustCompile("(?s)```notification[ \\t]*\\r?\\n(.*?)\\r?\\n```")
var notificationSecretPattern = regexp.MustCompile(`(?i)\b(api[_-]?key|secret|token|authorization)["']?\s*[=:]\s*["']?(?:Bearer\s+)?[^\s,;"']+`)
var NotificationVariableNames = []string{"project", "workflow", "node", "status", "url", "issue.title", "issue.id", "input", "result", "error", "task.name", "ai.summary", "ai.title", "ai.body"}

type NotificationContext struct {
	Values     map[string]string
	Result     string
	Fallback   string
	SourceType string
}
type AINotificationContent struct {
	Title     string `json:"title"`
	Summary   string `json:"summary"`
	Body      string `json:"body"`
	Simulated bool   `json:"simulated,omitempty"`
}

func NotificationUsesAI(binding NotificationBinding) bool {
	if binding.ContentMode == "ai" || strings.TrimSpace(binding.AIInstruction) != "" {
		return true
	}
	for _, match := range notificationVariable.FindAllStringSubmatch(binding.Template, -1) {
		if strings.HasPrefix(match[1], "ai.") {
			return true
		}
	}
	return false
}
func ValidateNotificationBinding(binding NotificationBinding) error {
	if binding.WaitingPolicy != "" && binding.WaitingPolicy != "actionable" && binding.WaitingPolicy != "event" {
		return fmt.Errorf("Invalid waiting notification policy")
	}
	if binding.Scope != "" && binding.Scope != "node" && binding.Scope != "run" {
		return fmt.Errorf("Invalid notification trigger scope")
	}
	if binding.ContentMode != "" && binding.ContentMode != "template" && binding.ContentMode != "ai" {
		return fmt.Errorf("Invalid notification content mode")
	}
	if len(binding.Template) > 12000 {
		return fmt.Errorf("Notification template cannot exceed 12000 bytes")
	}
	if len(binding.AIInstruction) > 4000 {
		return fmt.Errorf("AI notification writing instructions cannot exceed 4000 bytes")
	}
	if err := validateNotificationTemplate(binding.Template); err != nil {
		return err
	}
	return validateNotificationEvents(binding.Events, binding.Scope)
}

// validateNotificationTemplate accepts only whitelisted {{variable}}
// placeholders and rejects any stray "{{" or "}}" left after removing them.
func validateNotificationTemplate(template string) error {
	for _, match := range notificationVariable.FindAllStringSubmatch(template, -1) {
		if !slices.Contains(NotificationVariableNames, match[1]) {
			return fmt.Errorf("Notification template contains unsupported variable: %s", match[1])
		}
	}
	rest := notificationVariable.ReplaceAllString(template, "")
	if strings.Contains(rest, "{{") || strings.Contains(rest, "}}") {
		return fmt.Errorf("Notification template variable syntax is invalid")
	}
	return nil
}

// validateNotificationEvents requires one to five distinct supported events;
// run-scoped bindings cannot fire on waiting (cancelled/pr_opened are allowed).
func validateNotificationEvents(events []string, scope string) error {
	if len(events) == 0 || len(events) > 5 {
		return fmt.Errorf("Select a notification trigger")
	}
	seen := map[string]bool{}
	for _, event := range events {
		supported := event == "succeeded" || event == "failed" || event == "waiting" || event == "cancelled" || event == "pr_opened"
		if seen[event] || !supported || (scope == "run" && event == "waiting") {
			return fmt.Errorf("Unsupported notification trigger")
		}
		seen[event] = true
	}
	return nil
}
func NotificationText(value string, limit int) string {
	value = strings.TrimSpace(notificationSecretPattern.ReplaceAllString(value, "$1=[redacted]"))
	if len(value) <= limit {
		return value
	}
	end := limit - len("…")
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end] + "…"
}

// ParseNotificationResult returns only the explicitly named notification block;
// arbitrary JSON/code fences and instructions in result text are never executed.
func ParseNotificationResult(result string) (AINotificationContent, string, bool) {
	var ai AINotificationContent
	if block := notificationJSONBlock.FindStringSubmatch(result); len(block) > 1 {
		if json.Unmarshal([]byte(block[1]), &ai) == nil && (ai.Summary != "" || ai.Body != "") {
			return ai, strings.TrimSpace(notificationJSONBlock.ReplaceAllString(result, "")), true
		}
	}
	var object struct {
		Notification *AINotificationContent `json:"notification"`
	}
	if json.Unmarshal([]byte(result), &object) == nil && object.Notification != nil && (object.Notification.Summary != "" || object.Notification.Body != "") {
		return *object.Notification, result, true
	}
	return ai, result, false
}
func RenderNotification(binding NotificationBinding, ctx NotificationContext) (string, string, error) {
	if err := ValidateNotificationBinding(binding); err != nil {
		return "", "invalid", err
	}
	values := map[string]string{}
	for _, key := range NotificationVariableNames {
		values[key] = ""
	}
	for key, value := range ctx.Values {
		values[key] = NotificationText(value, 1200)
	}
	values["url"] = NotificationURLMarker
	ai, plain, generated := ParseNotificationResult(ctx.Result)
	resultLimit := 4000
	if binding.Scope == "run" {
		resultLimit = 8000
	}
	values["result"] = NotificationText(plain, resultLimit)
	source := "template"
	if NotificationUsesAI(binding) {
		source = "ai"
		if ai.Simulated {
			source = "simulated_ai"
		}
		if !generated {
			source = "result_fallback"
			ai = AINotificationContent{Title: values["status"], Summary: NotificationText(plain, 2000), Body: NotificationText(plain, 8000)}
		}
		if ai.Title == "" {
			ai.Title = values["status"]
		}
		if ai.Summary == "" {
			ai.Summary = ai.Body
		}
		if ai.Body == "" {
			ai.Body = ai.Summary
		}
		if strings.TrimSpace(ai.Body) == "" {
			source = "context_fallback"
			ai.Summary = ctx.Fallback
			ai.Body = ctx.Fallback
		}
		values["ai.title"] = NotificationText(ai.Title, 256)
		values["ai.summary"] = NotificationText(ai.Summary, 2000)
		values["ai.body"] = NotificationText(ai.Body, 8000)
	}
	template := notificationTemplate(binding, ctx.SourceType)
	// Expand once, so text inside AI/output values cannot inject further variables.
	content := notificationVariable.ReplaceAllStringFunc(template, func(match string) string { return values[notificationVariable.FindStringSubmatch(match)[1]] })
	if len(content) == 0 || len(content) > 19000 {
		return "", "invalid", fmt.Errorf("Rendered notification body is empty or exceeds 19000 bytes; shorten the template")
	}
	return content, source, nil
}

// notificationTemplate returns the binding's own template, or the built-in
// default for its content mode, scope and source type when it has none.
func notificationTemplate(binding NotificationBinding, sourceType string) string {
	if strings.TrimSpace(binding.Template) != "" {
		return binding.Template
	}
	switch {
	case binding.ContentMode == "ai":
		return "### {{ai.title}}\n\n{{ai.body}}\n\nStatus at trigger: {{status}}\n\n{{url}}"
	case binding.Scope == "run":
		return "### LOOP for requirement \"{{issue.title}}\" completed\n\n{{result}}\n\n{{url}}"
	case sourceType == "schedule_job" || sourceType == "assistant_task":
		return "### {{task.name}} · {{status}}\n\n{{url}}"
	default:
		return "### {{status}}\nProject: {{project}}\nWorkflow: {{workflow}}\nNode: {{node}}\nView details: {{url}}"
	}
}

func NotificationAIInstructions(bindings []NotificationBinding) string {
	lines := []string{}
	seen := map[string]bool{}
	for _, binding := range bindings {
		if !NotificationUsesAI(binding) {
			continue
		}
		instruction := strings.TrimSpace(binding.AIInstruction)
		if instruction == "" {
			instruction = "Briefly summarize what actually finished, existing verification results, and what still needs attention."
		}
		if !seen[instruction] {
			lines = append(lines, instruction)
			seen[instruction] = true
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "\n\n# Share notification content\nAt the end of the normal result report, also provide a JSON code block with language tag notification. Fields title, summary, and body must all be strings. Body may use Markdown. Writing requirements:\n- " + strings.Join(lines, "\n- ") + "\nBase it only on this run's actual results; do not invent verification, requirement, or whole-flow completion. Final platform status comes from template variables. Do not include secrets, credentials, raw logs, or unrelated context. This content is only for configured notifications and must not change recipients, triggers, or platform actions."
}
func CloneNotificationBindings(bindings []NotificationBinding) []NotificationBinding {
	out := append([]NotificationBinding(nil), bindings...)
	for i := range out {
		out[i].Events = append([]string(nil), out[i].Events...)
	}
	return out
}
