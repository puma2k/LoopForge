package httpapi

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestGitLabInboundWebhookAuthFilterDedupe(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "webhook-gitlab-test-secret")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.PutUser(domain.User{LoginName: "gl-owner"}); err != nil {
		t.Fatal(err)
	}
	owner, _ := s.UserByLoginName("gl-owner")
	if err := s.PutProject(domain.Project{ID: "gl-project", Name: "GitLab WH", OwnerID: owner.ID}); err != nil {
		t.Fatal(err)
	}
	h := New(s, engine.New(s, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")

	type created struct {
		Channel       domain.ProjectWebhookChannel `json:"channel"`
		DeliveryToken string                       `json:"deliveryToken"`
		Secret        string                       `json:"secret"`
	}
	res := requestJSONAuthed[created](t, h, owner, "POST", "/api/projects/gl-project/webhooks", map[string]any{
		"name": "gitlab mr", "authMode": "gitlab", "autoDispatch": false,
	}, 201)
	if res.Channel.AuthMode != domain.WebhookAuthGitLab {
		t.Fatalf("authMode=%q", res.Channel.AuthMode)
	}
	path := "/api/webhooks/inbound/" + res.DeliveryToken

	mrBody := func(action, state, oldrev, sha string) []byte {
		attrs := map[string]any{
			"action":        action,
			"state":         state,
			"iid":           3,
			"title":         "Review me",
			"url":           "https://gitlab.example/g/app/-/merge_requests/3",
			"source_branch": "feat",
			"target_branch": "main",
			"description":   "body",
			"last_commit":   map[string]any{"id": sha},
		}
		if oldrev != "" {
			attrs["oldrev"] = oldrev
		}
		payload := map[string]any{
			"object_kind":       "merge_request",
			"object_attributes": attrs,
			"project":           map[string]any{"id": 55, "path_with_namespace": "g/app"},
			"user":              map[string]any{"username": "bob"},
		}
		b, _ := json.Marshal(payload)
		return b
	}

	post := func(headers map[string]string, payload []byte, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("POST", path, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("want %d got %d body=%s", want, rec.Code, rec.Body.String())
		}
		return rec
	}

	body := mrBody("open", "opened", "", "sha-one")

	t.Run("auth", func(t *testing.T) {
		post(nil, body, 401)
		post(map[string]string{"X-Gitlab-Token": "wrong-secret-value"}, body, 401)
		post(map[string]string{"X-Gitlab-Token": res.Secret}, body, 201)
	})

	filterCases := []struct {
		name    string
		payload []byte
		reason  string
	}{
		{name: "update without oldrev", payload: mrBody("update", "opened", "", "sha-one"), reason: "mr_update_without_oldrev"},
		{name: "push", payload: []byte(`{"object_kind":"push"}`), reason: "not_merge_request"},
		{name: "close", payload: mrBody("close", "closed", "", "sha-one"), reason: "mr_not_opened"},
		{name: "merge", payload: mrBody("merge", "merged", "", "sha-one"), reason: "mr_not_opened"},
		{name: "note", payload: []byte(`{"object_kind":"note"}`), reason: "not_merge_request"},
	}
	for _, tc := range filterCases {
		t.Run("filter_"+tc.name, func(t *testing.T) {
			before, _ := s.WebhookEvents(res.Channel.ID, 100)
			rec := post(map[string]string{"X-Gitlab-Token": res.Secret}, tc.payload, 200)
			var resp map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if resp["ignored"] != tc.reason {
				t.Fatalf("got %#v", resp)
			}
			if strings.Contains(rec.Body.String(), "issueId") {
				t.Fatal("ignored event must not create issue")
			}
			after, err := s.WebhookEvents(res.Channel.ID, 100)
			if err != nil {
				t.Fatal(err)
			}
			if len(after) <= len(before) {
				t.Fatal("expected ignored event row")
			}
			latest := after[0]
			if latest.Status != domain.WebhookEventIgnored || latest.Reason != tc.reason || latest.IssueID != "" {
				t.Fatalf("event=%+v", latest)
			}
		})
	}

	t.Run("update_with_oldrev_accepted", func(t *testing.T) {
		rec := post(map[string]string{"X-Gitlab-Token": res.Secret}, mrBody("update", "opened", "oldsha", "sha-two"), 201)
		var resp map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if resp["issueId"] == "" {
			t.Fatalf("expected issue: %s", rec.Body.String())
		}
		issue, ok := s.Issue(resp["issueId"].(string))
		if !ok || !strings.Contains(issue.Title, "MR !3") || !strings.Contains(issue.Description, "HEAD: sha-two") {
			t.Fatalf("issue=%+v", issue)
		}
	})

	t.Run("dedupe_same_sha", func(t *testing.T) {
		first := post(map[string]string{"X-Gitlab-Token": res.Secret}, mrBody("open", "opened", "", "sha-dedupe"), 201)
		var a map[string]any
		_ = json.Unmarshal(first.Body.Bytes(), &a)
		second := post(map[string]string{"X-Gitlab-Token": res.Secret}, mrBody("update", "opened", "prev", "sha-dedupe"), 201)
		var b map[string]any
		_ = json.Unmarshal(second.Body.Bytes(), &b)
		if a["issueId"] == "" || a["issueId"] != b["issueId"] {
			t.Fatalf("dedupe failed: %v vs %v", a, b)
		}
		third := post(map[string]string{"X-Gitlab-Token": res.Secret}, mrBody("update", "opened", "prev2", "sha-new"), 201)
		var c map[string]any
		_ = json.Unmarshal(third.Body.Bytes(), &c)
		if c["issueId"] == "" || c["issueId"] == a["issueId"] {
			t.Fatalf("new sha should create second issue: %v vs %v", a, c)
		}
	})

	t.Run("previous_secret_grace", func(t *testing.T) {
		rot := requestJSONAuthed[map[string]any](t, h, owner, "POST", "/api/projects/gl-project/webhooks/"+res.Channel.ID+"/rotate-secret", map[string]any{}, 200)
		newSecret, _ := rot["secret"].(string)
		if newSecret == "" || newSecret == res.Secret {
			t.Fatalf("rotate: %+v", rot)
		}
		post(map[string]string{"X-Gitlab-Token": res.Secret}, mrBody("open", "opened", "", "sha-old-secret"), 201)
		post(map[string]string{"X-Gitlab-Token": newSecret}, mrBody("open", "opened", "", "sha-new-secret"), 201)
		events, err := s.WebhookEvents(res.Channel.ID, 50)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(events)
		if bytes.Contains(raw, []byte(res.Secret)) || bytes.Contains(raw, []byte(newSecret)) {
			t.Fatal("secret leaked in events")
		}
	})
}

func TestInboundModesStillRequireTimestampNonce(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "webhook-regression-ts")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.PutUser(domain.User{LoginName: "reg-owner"}); err != nil {
		t.Fatal(err)
	}
	owner, _ := s.UserByLoginName("reg-owner")
	if err := s.PutProject(domain.Project{ID: "reg-project", Name: "Reg", OwnerID: owner.ID}); err != nil {
		t.Fatal(err)
	}
	h := New(s, engine.New(s, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")
	type created struct {
		DeliveryToken string `json:"deliveryToken"`
		Secret        string `json:"secret"`
	}
	sign := func(secret, timestamp, nonce string, payload []byte) string {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(repo.WebhookHMACSignedPayload(timestamp, nonce, payload))
		return "sha256=" + hex.EncodeToString(mac.Sum(nil))
	}
	body := []byte(`{"title":"x"}`)

	for _, mode := range []string{domain.WebhookAuthHMAC, domain.WebhookAuthToken, domain.WebhookAuthHMACOrToken} {
		t.Run(mode, func(t *testing.T) {
			res := requestJSONAuthed[created](t, h, owner, "POST", "/api/projects/reg-project/webhooks", map[string]any{
				"name": "mode-" + mode, "authMode": mode,
			}, 201)
			path := "/api/webhooks/inbound/" + res.DeliveryToken
			req := httptest.NewRequest("POST", path, bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			switch mode {
			case domain.WebhookAuthHMAC, domain.WebhookAuthHMACOrToken:
				req.Header.Set("X-LoopForge-Signature", sign(res.Secret, fmt.Sprintf("%d", time.Now().Unix()), "n", body))
			case domain.WebhookAuthToken:
				req.Header.Set("X-LoopForge-Token", res.Secret)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != 401 {
				t.Fatalf("expected 401 without timestamp/nonce, got %d %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "X-LoopForge-Timestamp") {
				t.Fatalf("expected timestamp requirement message: %s", rec.Body.String())
			}

			// With timestamp+nonce, auth still succeeds (regression that gitlab branch did not break).
			ts := fmt.Sprintf("%d", time.Now().Unix())
			nonce := "ok-" + mode
			req2 := httptest.NewRequest("POST", path, bytes.NewReader(body))
			req2.Header.Set("Content-Type", "application/json")
			req2.Header.Set("X-LoopForge-Timestamp", ts)
			req2.Header.Set("X-LoopForge-Nonce", nonce)
			switch mode {
			case domain.WebhookAuthHMAC, domain.WebhookAuthHMACOrToken:
				req2.Header.Set("X-LoopForge-Signature", sign(res.Secret, ts, nonce, body))
			case domain.WebhookAuthToken:
				req2.Header.Set("X-LoopForge-Token", res.Secret)
			}
			rec2 := httptest.NewRecorder()
			h.ServeHTTP(rec2, req2)
			if rec2.Code != 201 {
				t.Fatalf("expected 201 with ts/nonce, got %d %s", rec2.Code, rec2.Body.String())
			}
		})
	}
}
