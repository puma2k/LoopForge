package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"

	"github.com/gin-gonic/gin"
)

func TestProjectReadAccessHidesPrivateProjects(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	h := New(s, engine.New(s, runtime.NewManager(t.TempDir())), nil, "", "")

	session := func(login string) *http.Cookie {
		r := httptest.NewRequest("POST", "http://localhost/api/auth/register", bytes.NewBufferString(`{"login":"`+login+`","password":"secret1"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://localhost")
		r.RemoteAddr = "192.0.2.10:1234"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 || len(w.Result().Cookies()) != 1 {
			t.Fatalf("register %s: %d %s", login, w.Code, w.Body.String())
		}
		return w.Result().Cookies()[0]
	}
	request := func(cookie *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
		var reader *bytes.Reader
		if body == "" {
			reader = bytes.NewReader(nil)
		} else {
			reader = bytes.NewReader([]byte(body))
		}
		r := httptest.NewRequest(method, "http://localhost"+path, reader)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://localhost")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	decodeIDs := func(raw []byte, key string) map[string]bool {
		ids := map[string]bool{}
		var items []map[string]any
		if key == "" {
			if err := json.Unmarshal(raw, &items); err != nil {
				t.Fatalf("decode list: %v %s", err, raw)
			}
		} else {
			var envelope map[string]json.RawMessage
			if err := json.Unmarshal(raw, &envelope); err != nil {
				t.Fatalf("decode envelope: %v %s", err, raw)
			}
			if err := json.Unmarshal(envelope[key], &items); err != nil {
				t.Fatalf("decode %s: %v %s", key, err, raw)
			}
		}
		for _, item := range items {
			if id, _ := item["id"].(string); id != "" {
				ids[id] = true
			}
		}
		return ids
	}

	adminCookie := session("admin")
	owner, member, viewer, outsider := session("owner"), session("member"), session("viewer"), session("outsider")
	ownerUser, _ := s.UserByLoginName("owner")
	memberUser, _ := s.UserByLoginName("member")
	viewerUser, _ := s.UserByLoginName("viewer")

	if err := s.PutProject(domain.Project{
		ID: "private", Name: "Private", OwnerID: ownerUser.ID,
		Members: []domain.ProjectMember{
			{UserID: memberUser.ID, Role: "member"},
			{UserID: viewerUser.ID, Role: "viewer"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutProject(domain.Project{ID: "open", Name: "Open"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRepository(domain.Repository{ID: "repo-private", ProjectID: "private", Name: "Repo", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRepository(domain.Repository{ID: "repo-open", ProjectID: "open", Name: "OpenRepo", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutIssue(domain.Issue{ID: "issue-private", ProjectID: "private", Title: "Secret", Status: "todo", Kind: "requirement"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutIssue(domain.Issue{ID: "issue-open", ProjectID: "open", Title: "Public", Status: "todo", Kind: "requirement"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-private", Name: "Private LOOP", ProjectID: "private", Version: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-shared", Name: "Shared LOOP", ProjectID: "private", Shared: true, Version: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutAgent(domain.AgentDefinition{ID: "agent-private", Name: "Private Agent", ProjectID: "private", Prompt: "secret prompt"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutAgent(domain.AgentDefinition{ID: "agent-shared", Name: "Shared Agent", ProjectID: "private", Shared: true, Prompt: "shared"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSkill(domain.SkillDefinition{ID: "skill-private", Name: "Private Skill", ProjectID: "private", Content: "# secret"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSkillFiles("skill-private", []repo.SkillFileInput{{Path: "notes.txt", Content: []byte("private notes"), Mode: 0o644}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRun(domain.Run{
		ID: "run-private", Status: "succeeded", WorkflowID: "wf-private",
		ExecutionContext: domain.TelemetryContext{ProjectID: "private", IssueID: "issue-private"},
		Nodes:            map[string]*domain.NodeRun{},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutScheduleJob(domain.ScheduleJob{ID: "job-private", Name: "Nightly", ProjectID: "private", Cron: "0 0 * * *", WorkflowID: "wf-private"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveNotificationBot(domain.NotificationBot{
		ID: "bot-private", Name: "Bot", ProjectID: "private", Channel: "webhook", BotID: "bot-1", Enabled: true,
	}, "secret"); err != nil {
		t.Fatal(err)
	}
	if err := s.PutKnowledgeSubmission(domain.KnowledgeSubmission{
		ID: "kbs-private", ProjectID: "private", Title: "Note", Source: "docs", Path: "a.md", Content: "body", Status: "pending",
	}); err != nil {
		t.Fatal(err)
	}
	if err := saveAssistantConversation(s, ownerUser.ID, assistantConversation{
		ID: "sess-private", ProjectID: "private", Title: "Private chat",
		Messages: []assistantMessage{{Role: "user", Content: "hi"}},
	}); err != nil {
		t.Fatal(err)
	}

	assertContains := func(t *testing.T, cookie *http.Cookie, path, id string, want bool) {
		t.Helper()
		w := request(cookie, "GET", path, "")
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		ids := decodeIDs(w.Body.Bytes(), "")
		if ids[id] != want {
			t.Fatalf("%s id %s want present=%v got %v body=%s", path, id, want, ids, w.Body.String())
		}
	}
	assertStatus := func(t *testing.T, cookie *http.Cookie, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := request(cookie, method, path, body)
		if w.Code != want {
			t.Fatalf("%s %s: want %d got %d %s", method, path, want, w.Code, w.Body.String())
		}
		return w
	}

	t.Run("project list and detail", func(t *testing.T) {
		for _, cookie := range []*http.Cookie{owner, member, viewer, adminCookie} {
			assertContains(t, cookie, "/api/projects", "private", true)
			assertContains(t, cookie, "/api/projects", "open", true)
			assertStatus(t, cookie, "GET", "/api/projects/private", "", 200)
		}
		assertContains(t, outsider, "/api/projects", "private", false)
		assertContains(t, outsider, "/api/projects", "open", true)
		w := assertStatus(t, outsider, "GET", "/api/projects/private", "", 404)
		if !strings.Contains(w.Body.String(), projectNotFoundMessage) {
			t.Fatalf("outsider project detail body: %s", w.Body.String())
		}
		assertStatus(t, outsider, "GET", "/api/projects/open", "", 200)
	})

	t.Run("nested lists omit private resources", func(t *testing.T) {
		assertContains(t, outsider, "/api/issues", "issue-private", false)
		assertContains(t, outsider, "/api/issues", "issue-open", true)
		assertContains(t, outsider, "/api/repositories", "repo-private", false)
		assertContains(t, outsider, "/api/repositories", "repo-open", true)
		assertContains(t, outsider, "/api/workflows", "wf-private", false)
		assertContains(t, outsider, "/api/workflows", "wf-shared", true)
		assertContains(t, outsider, "/api/agents", "agent-private", false)
		assertContains(t, outsider, "/api/agents", "agent-shared", true)
		assertContains(t, outsider, "/api/skills", "skill-private", false)
		assertContains(t, outsider, "/api/runs", "run-private", false)
		assertContains(t, outsider, "/api/schedule-jobs", "job-private", false)
		assertContains(t, member, "/api/issues", "issue-private", true)
		assertContains(t, viewer, "/api/repositories", "repo-private", true)
		assertContains(t, adminCookie, "/api/workflows", "wf-private", true)
	})

	t.Run("nested detail endpoints return 404", func(t *testing.T) {
		paths := []string{
			"/api/issues/issue-private",
			"/api/issues/issue-private/images/x",
			"/api/issues/issue-private/conversations",
			"/api/issues/issue-private/runs",
			"/api/runs/run-private",
			"/api/runs/run-private/logs.txt",
			"/api/runs/run-private/stream",
			"/api/runs/run-private/workspace/tree",
			"/api/runs/run-private/workspace/file?path=README.md",
			"/api/runs/run-private/artifacts",
			"/api/repositories/repo-private",
			"/api/workflows/wf-private",
			"/api/agents/agent-private",
			"/api/agents/agent-private/revisions",
			"/api/skills/skill-private/files/notes.txt",
			"/api/projects/private/webhooks",
			"/api/projects/private/credentials",
			"/api/projects/private/business-domain/history",
			"/api/notification-bots?projectId=private",
			"/api/knowledge/submissions?projectId=private",
			"/api/knowledge/sources?projectId=private",
			"/api/analytics?projectId=private",
			"/api/workflow-metrics?projectId=private",
			"/api/assistant/references?projectId=private",
			"/api/assistant/sessions/sess-private",
		}
		for _, path := range paths {
			assertStatus(t, outsider, "GET", path, "", 404)
		}
		for _, cookie := range []*http.Cookie{member, viewer, adminCookie} {
			assertStatus(t, cookie, "GET", "/api/issues/issue-private", "", 200)
			assertStatus(t, cookie, "GET", "/api/runs/run-private", "", 200)
			assertStatus(t, cookie, "GET", "/api/repositories/repo-private", "", 200)
			assertStatus(t, cookie, "GET", "/api/workflows/wf-private", "", 200)
			assertStatus(t, cookie, "GET", "/api/agents/agent-private", "", 200)
			assertStatus(t, cookie, "GET", "/api/skills/skill-private/files/notes.txt", "", 200)
		}
		assertStatus(t, outsider, "GET", "/api/agents/agent-shared", "", 200)
	})

	t.Run("missing and unreadable nested ids share 404 body", func(t *testing.T) {
		missing := assertStatus(t, outsider, "GET", "/api/issues/does-not-exist", "", 404)
		private := assertStatus(t, outsider, "GET", "/api/issues/issue-private", "", 404)
		if missing.Body.String() != private.Body.String() {
			t.Fatalf("outsider can distinguish missing vs private: missing=%s private=%s", missing.Body.String(), private.Body.String())
		}
		if !strings.Contains(missing.Body.String(), projectNotFoundMessage) {
			t.Fatalf("expected unified project-not-found body, got %s", missing.Body.String())
		}
		missingRepo := assertStatus(t, outsider, "GET", "/api/repositories/does-not-exist", "", 404)
		privateRepo := assertStatus(t, outsider, "GET", "/api/repositories/repo-private", "", 404)
		if missingRepo.Body.String() != privateRepo.Body.String() {
			t.Fatalf("outsider can distinguish missing vs private repo: missing=%s private=%s", missingRepo.Body.String(), privateRepo.Body.String())
		}
	})

	t.Run("bootstrap hides private project graph", func(t *testing.T) {
		w := assertStatus(t, outsider, "GET", "/api/bootstrap", "", 200)
		for _, key := range []string{"projects", "repositories", "workflows"} {
			ids := decodeIDs(w.Body.Bytes(), key)
			if ids["private"] || ids["repo-private"] || ids["wf-private"] {
				t.Fatalf("bootstrap leaked private entries in %s: %v", key, ids)
			}
			if key == "projects" && !ids["open"] {
				t.Fatalf("bootstrap omitted open project")
			}
			if key == "workflows" && !ids["wf-shared"] {
				t.Fatalf("bootstrap omitted shared workflow")
			}
		}
		w = assertStatus(t, member, "GET", "/api/bootstrap", "", 200)
		ids := decodeIDs(w.Body.Bytes(), "projects")
		if !ids["private"] {
			t.Fatalf("member bootstrap missing private project")
		}
	})

	t.Run("join request stays available without project details", func(t *testing.T) {
		w := assertStatus(t, outsider, "POST", "/api/projects/private/join-requests", `{"role":"member","reason":"please"}`, 200)
		var got domain.ProjectJoinRequest
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.ProjectID != "private" || got.UserID == 0 {
			t.Fatalf("unexpected join request: %+v", got)
		}
		var leaked map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &leaked); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"name", "members", "ownerId", "description", "workflowId"} {
			if _, ok := leaked[key]; ok {
				t.Fatalf("join request leaked project field %s: %s", key, w.Body.String())
			}
		}
		list := assertStatus(t, outsider, "GET", "/api/project-join-requests", "", 200)
		if !strings.Contains(list.Body.String(), `"projectId":"private"`) {
			t.Fatalf("applicant should still see own join request: %s", list.Body.String())
		}
	})

	t.Run("auth disabled keeps open reads", func(t *testing.T) {
		t.Setenv("AGENTFLOW_AUTH_REQUIRED", "false")
		w := request(nil, "GET", "/api/projects", "")
		if w.Code != 200 {
			t.Fatalf("auth off projects: %d %s", w.Code, w.Body.String())
		}
		ids := decodeIDs(w.Body.Bytes(), "")
		if !ids["private"] || !ids["open"] {
			t.Fatalf("auth off should list every project: %v", ids)
		}
		w = request(nil, "GET", "/api/projects/private", "")
		if w.Code != 200 {
			t.Fatalf("auth off project detail: %d %s", w.Code, w.Body.String())
		}
	})
}

func TestProjectReadAccessServiceTokenWithoutUserKeepsReads(t *testing.T) {
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	h := New(s, engine.New(s, runtime.NewManager(t.TempDir())), nil, "", "")
	if err := s.PutProject(domain.Project{ID: "private", Name: "Private", OwnerID: 1, Members: []domain.ProjectMember{{UserID: 2, Role: "member"}}}); err != nil {
		t.Fatal(err)
	}

	t.Run("auth disabled keeps open reads", func(t *testing.T) {
		t.Setenv("AGENTFLOW_AUTH_REQUIRED", "false")
		r := httptest.NewRequest("GET", "http://localhost/api/projects", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"id":"private"`) {
			t.Fatalf("automation without user identity should still read projects: %d %s", w.Code, w.Body.String())
		}
		r = httptest.NewRequest("GET", "http://localhost/api/projects/private", nil)
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("automation project detail: %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("auth on without user identity keeps helper reads", func(t *testing.T) {
		t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
		d := deps{repo: s}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "http://localhost/api/projects", nil)
		if !d.projectReadable(c, "private") {
			t.Fatal("auth on + unresolved user should keep projectReadable open for automation")
		}
		visible := d.visibleProjects(c, s.Projects())
		found := false
		for _, p := range visible {
			if p.ID == "private" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("auth on + unresolved user should still list private project via helper, got %+v", visible)
		}
	})
}

func TestFilterRepositoriesAndIssuesKeepEmptyProject(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.PutUser(domain.User{LoginName: "filter-user"}); err != nil {
		t.Fatal(err)
	}
	user, _ := s.UserByLoginName("filter-user")
	if err := s.PutProject(domain.Project{ID: "owned", Name: "Owned", OwnerID: user.ID}); err != nil {
		t.Fatal(err)
	}
	d := deps{repo: s}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "http://localhost/api/repositories", nil)
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), requestUserContextKey{}, domainUserToAuth(user)))

	repos := d.filterRepositoriesByReadAccess(c, []domain.Repository{
		{ID: "empty", ProjectID: ""},
		{ID: "owned", ProjectID: "owned"},
		{ID: "hidden", ProjectID: "other"},
	})
	ids := map[string]bool{}
	for _, r := range repos {
		ids[r.ID] = true
	}
	if !ids["empty"] || !ids["owned"] || ids["hidden"] {
		t.Fatalf("filterRepositoriesByReadAccess = %v", ids)
	}
	issues := d.filterIssuesByReadAccess(c, []domain.Issue{
		{ID: "empty", ProjectID: ""},
		{ID: "owned", ProjectID: "owned"},
		{ID: "hidden", ProjectID: "other"},
	})
	ids = map[string]bool{}
	for _, issue := range issues {
		ids[issue.ID] = true
	}
	if !ids["empty"] || !ids["owned"] || ids["hidden"] {
		t.Fatalf("filterIssuesByReadAccess = %v", ids)
	}
}

func TestNotificationOpenProjectWriteStaysDenied(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	h := New(s, engine.New(s, runtime.NewManager(t.TempDir())), nil, "", "")

	register := func(login string) *http.Cookie {
		r := httptest.NewRequest("POST", "http://localhost/api/auth/register", bytes.NewBufferString(`{"login":"`+login+`","password":"secret1"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://localhost")
		r.RemoteAddr = "192.0.2.10:1234"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 || len(w.Result().Cookies()) != 1 {
			t.Fatalf("register %s: %d %s", login, w.Code, w.Body.String())
		}
		return w.Result().Cookies()[0]
	}
	_ = register("notify-admin") // first local user is platform admin
	outsider := register("notify-outsider")
	if err := s.PutProject(domain.Project{ID: "open", Name: "Open"}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest("POST", "http://localhost/api/notification-bots", bytes.NewBufferString(`{"projectId":"open","name":"Bot","botId":"wecom","secret":"super-secret","enabled":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://localhost")
	req.AddCookie(outsider)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code == 200 {
		t.Fatalf("non-member must not manage notification bots on open project: %s", w.Body.String())
	}
	if w.Code != 403 {
		t.Fatalf("expected write denial for open project bot, got %d %s", w.Code, w.Body.String())
	}

	get := httptest.NewRequest("GET", "http://localhost/api/notification-bots?projectId=open", nil)
	get.Header.Set("Origin", "http://localhost")
	get.AddCookie(outsider)
	gw := httptest.NewRecorder()
	h.ServeHTTP(gw, get)
	if gw.Code != 200 {
		t.Fatalf("open project notification list should stay readable: %d %s", gw.Code, gw.Body.String())
	}
}
