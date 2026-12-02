package engine

import (
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

func TestStartConversationWorkspaceWithOneRepository(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	projectID := "chat-ws"
	if err := st.PutProject(domain.Project{ID: projectID, Name: "Chat"}); err != nil {
		t.Fatal(err)
	}
	local := t.TempDir()
	if err := st.PutRepository(domain.Repository{
		ID: "web", Name: "web", ProjectID: projectID, DefaultBranch: "main",
		CloneURL: "https://example.invalid/web.git", LocalPath: local,
	}); err != nil {
		t.Fatal(err)
	}
	e := New(st, runtime.NewManager(t.TempDir()))
	blank, err := e.StartConversationWorkspace("blank", domain.TelemetryContext{ProjectID: projectID}, repo.TestNativeSandboxID, nil)
	if err != nil || len(blank.RepositoryContexts()) != 0 {
		t.Fatalf("blank = %+v %v", blank, err)
	}
	rc := domain.RepositoryContext{
		RepositoryID: "web", Name: "web", CloneURL: "https://example.invalid/web.git",
		BaseBranch: "main", DefaultBranch: "main", LocalPath: local,
	}
	scoped, err := e.StartConversationWorkspace("scoped", domain.TelemetryContext{ProjectID: projectID}, repo.TestNativeSandboxID, []domain.RepositoryContext{rc})
	if err != nil {
		t.Fatal(err)
	}
	got := scoped.RepositoryContexts()
	if len(got) != 1 || got[0].RepositoryID != "web" || got[0].WorkspaceDir != "web" {
		t.Fatalf("scoped contexts = %+v", got)
	}
	if got[0].WorkBranch != "" {
		t.Fatalf("unexpected work branch %q", got[0].WorkBranch)
	}
	if _, err := e.StartConversationWorkspace("too-many", domain.TelemetryContext{ProjectID: projectID}, repo.TestNativeSandboxID, []domain.RepositoryContext{rc, rc}); err == nil {
		t.Fatal("accepted two repositories")
	}
}
