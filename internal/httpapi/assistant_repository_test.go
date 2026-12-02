package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/runtime"

	"github.com/gin-gonic/gin"
)

func chatRepositoryFixture(t *testing.T) (*assistantHandlers, domain.User, *AgentToolSession) {
	t.Helper()
	h, user, s := chatSandboxFixture(t)
	if err := h.repo.PutProject(domain.Project{ID: "other", Name: "Other", OwnerID: user.ID}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []domain.Repository{
		{ID: "chat-repo-a", Name: "frontend", ProjectID: "workbench", DefaultBranch: "main", CloneURL: "https://example.invalid/frontend.git"},
		{ID: "chat-repo-b", Name: "backend", ProjectID: "workbench", DefaultBranch: "main", CloneURL: "https://example.invalid/backend.git"},
		{ID: "other-repo", Name: "other", ProjectID: "other", DefaultBranch: "main", CloneURL: "https://example.invalid/other.git"},
		{ID: "empty-repo", Name: "empty", ProjectID: "workbench", DefaultBranch: "main"},
	} {
		if err := h.repo.PutRepository(row); err != nil {
			t.Fatal(err)
		}
	}
	return h, user, s
}

func TestValidateConversationRepositoryPath(t *testing.T) {
	for _, path := range []string{"", "packages/api", "src"} {
		if err := validateConversationRepositoryPath(path); err != nil {
			t.Fatalf("%q rejected: %v", path, err)
		}
	}
	for _, path := range []string{"/abs", "..", "../x", "a/../b", `a\b`, "a\x00b", "."} {
		if err := validateConversationRepositoryPath(path); err == nil {
			t.Fatalf("%q accepted", path)
		}
	}
}

func TestConversationRepositoryHTTPValidatesScopeAndLocks(t *testing.T) {
	h, user, s := chatRepositoryFixture(t)
	selectRepo := func(id, path string, actor domain.User) (int, domain.AssistantSession) {
		t.Helper()
		payload, _ := json.Marshal(map[string]string{"repositoryId": id, "repositoryPath": path})
		c, rec := workbenchContext(actor, "PUT", "/", bytes.NewBuffer(payload))
		c.Params = gin.Params{{Key: "id", Value: s.ChatSessionID}}
		h.sessionRepository(c)
		var stored domain.AssistantSession
		_ = json.Unmarshal(rec.Body.Bytes(), &stored)
		return rec.Code, stored
	}
	if code, _ := selectRepo("other-repo", "", user); code != 400 {
		t.Fatalf("foreign repo: %d", code)
	}
	if code, _ := selectRepo("empty-repo", "", user); code != 400 {
		t.Fatalf("repo without clone/local: %d", code)
	}
	if code, _ := selectRepo("chat-repo-a", "../evil", user); code != 400 {
		t.Fatalf("traversal: %d", code)
	}
	if code, saved := selectRepo("chat-repo-a", "packages/api", user); code != 200 || saved.RepositoryID != "chat-repo-a" || saved.RepositoryPath != "packages/api" {
		t.Fatalf("valid pick: %d %+v", code, saved)
	}
	if code, saved := selectRepo("", "", user); code != 200 || saved.RepositoryID != "" || saved.RepositoryPath != "" {
		t.Fatalf("clear pick: %d %+v", code, saved)
	}
	personal := domain.AssistantSession{ID: "personal-chat", UserID: user.ID}
	if err := h.repo.PutAssistantSession(user.ID, personal); err != nil {
		t.Fatal(err)
	}
	c, rec := workbenchContext(user, "PUT", "/", bytes.NewBufferString(`{"repositoryId":"chat-repo-a"}`))
	c.Params = gin.Params{{Key: "id", Value: personal.ID}}
	h.sessionRepository(c)
	if rec.Code != 403 {
		t.Fatalf("personal session: %d", rec.Code)
	}
	if _, saved := selectRepo("chat-repo-b", "", user); saved.RepositoryID != "chat-repo-b" {
		t.Fatalf("reselect: %+v", saved)
	}
	run := domain.Run{ID: "ws-bound", Kind: domain.RunKindWorkspace, Status: "waiting",
		WorkflowSnapshot: domain.WorkflowDefinition{SandboxProfileID: "business"},
		Repositories:     []domain.RepositoryContext{{RepositoryID: "chat-repo-b", Name: "backend", WorkspaceDir: "backend"}},
		ExecutionContext: domain.TelemetryContext{ProjectID: "workbench"}}
	if err := h.repo.PutRun(run); err != nil {
		t.Fatal(err)
	}
	stored, _ := h.repo.AssistantSession(user.ID, s.ChatSessionID)
	stored.WorkspaceRunID = run.ID
	stored.OwnWorkspaceRunIDs = []string{run.ID}
	if err := h.repo.PutAssistantSession(user.ID, stored); err != nil {
		t.Fatal(err)
	}
	if code, _ := selectRepo("chat-repo-a", "", user); code != 409 {
		t.Fatalf("locked after workspace: %d", code)
	}
	if code, _ := selectRepo("chat-repo-b", "", user); code != 200 {
		t.Fatalf("same pick while locked: %d", code)
	}
}

func TestConversationWorkspaceStartsWithOneRepositoryContext(t *testing.T) {
	h, user, s := chatRepositoryFixture(t)
	h.engine = engine.New(h.repo, runtime.NewManager(t.TempDir()))
	if err := h.repo.SetAssistantSessionRepository(user.ID, s.ChatSessionID, "chat-repo-a", "apps/web"); err != nil {
		t.Fatal(err)
	}
	s.RepositoryID, s.RepositoryPath = "chat-repo-a", "apps/web"
	gateway := agentToolGateway{deps: h.deps}
	bound, err := gateway.bindConversationWorkspace(context.Background(), s, workspaceOpenChoice{SandboxID: "business"})
	if err != nil || !bound.Created {
		t.Fatalf("open scoped: %+v %v", bound, err)
	}
	contexts := bound.Run.RepositoryContexts()
	if len(contexts) != 1 || contexts[0].RepositoryID != "chat-repo-a" || contexts[0].WorkspaceDir == "" {
		t.Fatalf("expected one repository context: %+v", contexts)
	}
	if contexts[0].WorkBranch != "" {
		t.Fatalf("conversation checkout must stay on base branch, got work branch %q", contexts[0].WorkBranch)
	}
	rel := conversationWorkspaceWorkingDirRel(bound.Run, s.RepositoryPath)
	if rel != contexts[0].WorkspaceDir+"/apps/web" {
		t.Fatalf("working dir rel = %q", rel)
	}
}

func TestConversationWorkspaceDoesNotReuseDifferentRepositoryPick(t *testing.T) {
	h, user, s := chatRepositoryFixture(t)
	h.engine = engine.New(h.repo, runtime.NewManager(t.TempDir()))
	gateway := agentToolGateway{deps: h.deps}
	blank, err := gateway.bindConversationWorkspace(context.Background(), s, workspaceOpenChoice{SandboxID: "business"})
	if err != nil || !blank.Created || len(blank.Run.RepositoryContexts()) != 0 {
		t.Fatalf("blank workspace: %+v %v", blank, err)
	}
	s.workspaceRunID = ""
	s.ChatSessionID = "scoped-chat"
	s.RepositoryID = "chat-repo-a"
	if err := h.repo.PutAssistantSession(user.ID, domain.AssistantSession{
		ID: s.ChatSessionID, ProjectID: s.ProjectID, OwnWorkspaceRunIDs: []string{blank.Run.ID},
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.repo.SetAssistantSessionRepository(user.ID, s.ChatSessionID, "chat-repo-a", ""); err != nil {
		t.Fatal(err)
	}
	scoped, err := gateway.bindConversationWorkspace(context.Background(), s, workspaceOpenChoice{SandboxID: "business"})
	if err != nil || !scoped.Created || scoped.Run.ID == blank.Run.ID {
		t.Fatalf("must not reuse blank workspace for a pick: %+v %v", scoped, err)
	}
	if got := scoped.Run.RepositoryContexts(); len(got) != 1 || got[0].RepositoryID != "chat-repo-a" {
		t.Fatalf("scoped contexts = %+v", got)
	}
}

func TestConversationRepositoryPromptAndOpenNotice(t *testing.T) {
	h, user, s := chatRepositoryFixture(t)
	h.engine = engine.New(h.repo, runtime.NewManager(t.TempDir()))
	gateway := agentToolGateway{deps: h.deps}
	blankDesc := gateway.workspaceOpenDescriptorFor(s).Description
	if !strings.Contains(blankDesc, "blank writable directory") || !strings.Contains(blankDesc, `"name":"frontend"`) {
		t.Fatalf("unscoped descriptor lost blank/catalog text: %s", blankDesc)
	}
	s.RepositoryID = "chat-repo-a"
	s.RepositoryPath = "packages/api"
	if err := h.repo.SetAssistantSessionRepository(user.ID, s.ChatSessionID, "chat-repo-a", "packages/api"); err != nil {
		t.Fatal(err)
	}
	scopedDesc := gateway.workspaceOpenDescriptorFor(s).Description
	if strings.Contains(scopedDesc, "blank writable directory") {
		t.Fatal("scoped descriptor still advertises a blank workspace")
	}
	if !strings.Contains(scopedDesc, "scoped to repository frontend") || strings.Contains(scopedDesc, `"name":"backend"`) {
		t.Fatalf("scoped descriptor should omit other repos: %s", scopedDesc)
	}
	system := h.assistantWorkspaceSystemPromptFor(s)
	if !strings.Contains(system, "scoped to repository frontend") {
		t.Fatalf("system prompt missing scope: %s", system)
	}
	for _, banned := range []string{
		"The current directory is the workspace root",
		"prepare every configured repo from the project catalog",
		"blank writable directory",
		"Run git clone with the user-provided URL or a catalog cloneUrl",
	} {
		if strings.Contains(system, banned) {
			t.Fatalf("scoped system prompt still contains blank/clone guidance %q", banned)
		}
	}
	blankSystem := h.assistantWorkspaceSystemPromptFor(&AgentToolSession{ProjectID: s.ProjectID})
	for _, required := range []string{
		"The current directory is the workspace root",
		"prepare every configured repo from the project catalog",
	} {
		if !strings.Contains(blankSystem, required) {
			t.Fatalf("blank system prompt lost %q", required)
		}
	}
	prompt, _, err := h.workspaceRepositoryPrompt(s, t.TempDir(), "", 0)
	if err != nil || !strings.Contains(prompt, "out of scope") || strings.Contains(prompt, workspaceRepositoryHeading) {
		t.Fatalf("scoped catalog prompt = %q err=%v", prompt, err)
	}
	bound, err := gateway.bindConversationWorkspace(context.Background(), s, workspaceOpenChoice{SandboxID: "business"})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{"runId": bound.Run.ID, "created": true}
	_ = out
	notice := ""
	if bound.Created {
		var b strings.Builder
		if repos := bound.Run.RepositoryContexts(); len(repos) == 1 {
			rc := repos[0]
			b.WriteString(" Workspace is scoped to repository ")
			b.WriteString(rc.Name)
		}
		notice = b.String()
	}
	if !strings.Contains(notice, "scoped to repository") {
		t.Fatalf("created notice missing scope: %q", notice)
	}
}

func TestConversationWorkspaceWorkingDirRel(t *testing.T) {
	run := domain.Run{Repositories: []domain.RepositoryContext{{RepositoryID: "a", WorkspaceDir: "frontend"}}}
	if got := conversationWorkspaceWorkingDirRel(run, "packages/api"); got != "frontend/packages/api" {
		t.Fatalf("got %q", got)
	}
	if got := conversationWorkspaceWorkingDirRel(run, ""); got != "frontend" {
		t.Fatalf("repo only = %q", got)
	}
	if got := conversationWorkspaceWorkingDirRel(domain.Run{}, "x"); got != "" {
		t.Fatalf("blank run = %q", got)
	}
}

func TestNewSessionAcceptsRepositoryChoice(t *testing.T) {
	h, user, _ := chatRepositoryFixture(t)
	body := map[string]any{
		"id": "new-repo-chat", "projectId": "workbench",
		"repositoryId": "chat-repo-a", "repositoryPath": "src",
		"messages": []any{},
	}
	raw, _ := json.Marshal(body)
	c, rec := workbenchContext(user, "PUT", "/api/assistant/sessions/new-repo-chat", bytes.NewBuffer(raw))
	c.Params = gin.Params{{Key: "id", Value: "new-repo-chat"}}
	c.Request.URL.Path = "/api/assistant/sessions/new-repo-chat"
	h.session(c)
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var saved domain.AssistantSession
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.RepositoryID != "chat-repo-a" || saved.RepositoryPath != "src" {
		t.Fatalf("saved = %+v", saved)
	}
}
