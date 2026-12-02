package domain

import (
	"strings"
	"testing"
	"time"
)

func TestFilterGitLabMergeRequestEvent(t *testing.T) {
	mr := func(action, state, oldrev string) map[string]any {
		attrs := map[string]any{
			"action": action,
			"state":  state,
			"iid":    12,
			"title":  "Ship",
		}
		if oldrev != "" {
			attrs["oldrev"] = oldrev
		}
		return map[string]any{
			"object_kind":       "merge_request",
			"object_attributes": attrs,
			"project":           map[string]any{"id": 99, "path_with_namespace": "g/app"},
		}
	}
	cases := []struct {
		name    string
		payload map[string]any
		ok      bool
		reason  string
	}{
		{name: "open", payload: mr("open", "opened", ""), ok: true},
		{name: "reopen", payload: mr("reopen", "opened", ""), ok: true},
		{name: "update with oldrev", payload: mr("update", "opened", "abc123"), ok: true},
		{name: "update without oldrev", payload: mr("update", "opened", ""), ok: false, reason: "mr_update_without_oldrev"},
		{name: "close", payload: mr("close", "closed", ""), ok: false, reason: "mr_not_opened"},
		{name: "merge", payload: mr("merge", "merged", ""), ok: false, reason: "mr_not_opened"},
		{name: "push", payload: map[string]any{"object_kind": "push"}, ok: false, reason: "not_merge_request"},
		{name: "note", payload: map[string]any{"object_kind": "note"}, ok: false, reason: "not_merge_request"},
		{name: "draft open still accepted", payload: func() map[string]any {
			p := mr("open", "opened", "")
			p["object_attributes"].(map[string]any)["work_in_progress"] = true
			p["object_attributes"].(map[string]any)["draft"] = true
			return p
		}(), ok: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, reason := FilterGitLabMergeRequestEvent(tc.payload)
			if ok != tc.ok {
				t.Fatalf("ok=%v want %v reason=%q", ok, tc.ok, reason)
			}
			if !tc.ok && reason != tc.reason {
				t.Fatalf("reason=%q want %q", reason, tc.reason)
			}
		})
	}
}

func TestDeriveGitLabMRIdempotencyKeyStablePerCommit(t *testing.T) {
	payload := map[string]any{
		"project": map[string]any{"id": 42},
		"object_attributes": map[string]any{
			"iid": 7,
			"last_commit": map[string]any{
				"id": "deadbeef",
			},
		},
	}
	a := DeriveGitLabMRIdempotencyKey(payload)
	b := DeriveGitLabMRIdempotencyKey(payload)
	if a == "" || a != b || !strings.HasPrefix(a, "gitlab-mr:") {
		t.Fatalf("unstable key %q / %q", a, b)
	}
	payload["object_attributes"].(map[string]any)["last_commit"].(map[string]any)["id"] = "cafebabe"
	c := DeriveGitLabMRIdempotencyKey(payload)
	if c == a {
		t.Fatal("new commit should change idempotency key")
	}
}

func TestMapWebhookTitleDescriptionGitLabDefaults(t *testing.T) {
	ch := ProjectWebhookChannel{Name: "gl"}
	payload := map[string]any{
		"object_kind": "merge_request",
		"user":        map[string]any{"username": "alice"},
		"project":     map[string]any{"id": 1, "path_with_namespace": "acme/app"},
		"object_attributes": map[string]any{
			"iid":           9,
			"title":         "Fix flake",
			"url":           "https://gitlab.example/acme/app/-/merge_requests/9",
			"source_branch": "feat",
			"target_branch": "main",
			"description":   "please review",
			"last_commit":   map[string]any{"id": "abc"},
		},
	}
	title, desc := MapWebhookTitleDescription(ch, payload, time.Unix(0, 0).UTC())
	if title != "MR !9 Fix flake (acme/app)" {
		t.Fatalf("title=%q", title)
	}
	for _, line := range []string{
		"MR_URL: https://gitlab.example/acme/app/-/merge_requests/9",
		"REPO: acme/app",
		"IID: 9",
		"SOURCE: feat",
		"TARGET: main",
		"HEAD: abc",
		"AUTHOR: alice",
		"please review",
	} {
		if !strings.Contains(desc, line) {
			t.Fatalf("desc missing %q:\n%s", line, desc)
		}
	}

	ch.TitleTemplate = "Review {{payload.object_attributes.url}}"
	ch.DescriptionTemplate = "head={{object_attributes.last_commit.id}}"
	title, desc = MapWebhookTitleDescription(ch, payload, time.Unix(0, 0).UTC())
	if title != "Review https://gitlab.example/acme/app/-/merge_requests/9" {
		t.Fatalf("custom title=%q", title)
	}
	if desc != "head=abc" {
		t.Fatalf("custom desc=%q", desc)
	}
}

func TestNormalizeWebhookAuthModeGitLab(t *testing.T) {
	if NormalizeWebhookAuthMode("gitlab") != WebhookAuthGitLab {
		t.Fatal("expected gitlab")
	}
	if NormalizeWebhookAuthMode("HMAC") != WebhookAuthHMAC {
		t.Fatal("hmac default path broken")
	}
}
