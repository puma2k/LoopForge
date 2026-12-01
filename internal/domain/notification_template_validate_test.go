package domain

import (
	"strings"
	"testing"
)

func TestValidateNotificationTemplate(t *testing.T) {
	for _, tc := range []struct {
		name, template, want string
	}{
		{"empty", "", ""},
		{"plain text", "流程已结束", ""},
		{"all supported variables", "{{project}} {{ workflow }} {{node}} {{status}} {{url}} {{issue.title}} {{issue.id}} {{input}} {{result}} {{error}} {{task.name}} {{ai.summary}} {{ai.title}} {{ai.body}}", ""},
		{"unknown variable", "{{status}} {{secret}}", "Notification template contains unsupported variable: secret"},
		{"unfinished placeholder", "{{unfinished", "Notification template variable syntax is invalid"},
		{"stray closing braces", "done }}", "Notification template variable syntax is invalid"},
		{"invalid variable name", "{{ 1abc }}", "Notification template variable syntax is invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertNotificationError(t, validateNotificationTemplate(tc.template), tc.want)
		})
	}
}

func TestValidateNotificationEvents(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []string
		scope  string
		want   string
	}{
		{"single node event", []string{"succeeded"}, "", ""},
		{"all node events", []string{"succeeded", "failed", "waiting"}, "node", ""},
		{"run without waiting", []string{"succeeded", "failed"}, "run", ""},
		{"run with cancelled and pr_opened", []string{"succeeded", "cancelled", "pr_opened"}, "run", ""},
		{"empty", nil, "", "Select a notification trigger"},
		{"more than five", []string{"succeeded", "failed", "waiting", "cancelled", "pr_opened", "succeeded"}, "", "Select a notification trigger"},
		{"duplicate", []string{"failed", "failed"}, "", "Unsupported notification trigger"},
		{"unknown", []string{"started"}, "", "Unsupported notification trigger"},
		{"run waiting", []string{"succeeded", "waiting"}, "run", "Unsupported notification trigger"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertNotificationError(t, validateNotificationEvents(tc.events, tc.scope), tc.want)
		})
	}
}

func TestValidateNotificationBindingCheckOrder(t *testing.T) {
	for _, tc := range []struct {
		name    string
		binding NotificationBinding
		want    string
	}{
		{"valid", NotificationBinding{Events: []string{"succeeded"}, Template: "{{status}}"}, ""},
		{"scope before template", NotificationBinding{Scope: "bad", Template: "{{secret}}"}, "Invalid notification trigger scope"},
		{"template length before variables", NotificationBinding{Template: strings.Repeat("{{secret}}", 1201)}, "Notification template cannot exceed 12000 bytes"},
		{"instruction length before variables", NotificationBinding{AIInstruction: strings.Repeat("x", 4001), Template: "{{secret}}"}, "AI notification writing instructions cannot exceed 4000 bytes"},
		{"template before events", NotificationBinding{Template: "{{secret}}"}, "Notification template contains unsupported variable: secret"},
		{"events last", NotificationBinding{Template: "{{status}}", Scope: "run", Events: []string{"waiting"}}, "Unsupported notification trigger"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertNotificationError(t, ValidateNotificationBinding(tc.binding), tc.want)
		})
	}
}

func assertNotificationError(t *testing.T, err error, want string) {
	t.Helper()
	if want == "" {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return
	}
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}
