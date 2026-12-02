package engine

import (
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func loginRuntime(provider string) domain.RunnerRuntime {
	return domain.RunnerRuntime{Provider: provider, AuthMode: domain.RuntimeAuthLocal, Status: domain.RuntimeStatusOnline}
}

// (a) No default runner + project-shared online runner with claude-code local
// login -> configured via source=runner.
func TestExecutorCLIStatusesSharedRunnerWithoutDefault(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.PutUser(domain.User{ID: 7, LoginName: "cli-shared"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(domain.Project{ID: "proj-a", Name: "A", OwnerID: 7}); err != nil {
		t.Fatal(err)
	}
	machine := domain.Runner{
		ID: "shared-claude", Name: "Claude box", OwnerUserID: 7,
		Status: domain.RunnerStatusOnline, RunnerVersion: "99.0.0",
		Runtimes: []domain.RunnerRuntime{loginRuntime("claude-code")},
	}
	if err := st.PutRunner(machine); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRunnerSharedProjects(machine.ID, 7, []string{"proj-a"}); err != nil {
		t.Fatal(err)
	}
	status := ExecutorCLIStatuses(st, 7, "proj-a")["claude-code"]
	if !status.Configured || status.Source != CLISourceRunner || status.Runners != 1 {
		t.Fatalf("shared runner claude = %+v", status)
	}
	if len(status.RunnerNames) != 1 || status.RunnerNames[0] != "Claude box" {
		t.Fatalf("runner names = %v", status.RunnerNames)
	}
}

// (b) Offline, disabled runtime, or not shared to the project -> false.
func TestExecutorCLIStatusesRejectsUnusableRunners(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.PutUser(domain.User{ID: 8, LoginName: "cli-reject"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"proj-b", "proj-other"} {
		if err := st.PutProject(domain.Project{ID: id, Name: id, OwnerID: 8}); err != nil {
			t.Fatal(err)
		}
	}
	put := func(id, status string, rt domain.RunnerRuntime, share ...string) {
		t.Helper()
		machine := domain.Runner{ID: id, OwnerUserID: 8, Status: status, RunnerVersion: "99.0.0", Runtimes: []domain.RunnerRuntime{rt}}
		if err := st.PutRunner(machine); err != nil {
			t.Fatal(err)
		}
		if len(share) > 0 {
			if err := st.SetRunnerSharedProjects(id, 8, share); err != nil {
				t.Fatal(err)
			}
		}
	}
	put("offline", domain.RunnerStatusOffline, loginRuntime("claude-code"), "proj-b")
	put("disabled", domain.RunnerStatusOnline, domain.RunnerRuntime{
		Provider: "claude-code", AuthMode: domain.RuntimeAuthLocal, Status: domain.RuntimeStatusDisabled,
	}, "proj-b")
	put("unshared", domain.RunnerStatusOnline, loginRuntime("claude-code"), "proj-other")

	status := ExecutorCLIStatuses(st, 8, "proj-b")["claude-code"]
	if status.Configured {
		t.Fatalf("unusable runners counted: %+v", status)
	}
}

// (c) Runner owned by another user + runner-login CLI -> false for this user
// (RuntimeAuthModeForUser forces personal).
func TestExecutorCLIStatusesForeignOwnerRunnerLogin(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	for _, u := range []domain.User{{ID: 1, LoginName: "owner"}, {ID: 2, LoginName: "member"}} {
		if err := st.PutUser(u); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutProject(domain.Project{ID: "shared-p", Name: "Shared", OwnerID: 1,
		Members: []domain.ProjectMember{{UserID: 2, Role: domain.ProjectRoleMember}}}); err != nil {
		t.Fatal(err)
	}
	machine := domain.Runner{
		ID: "owner-claude", OwnerUserID: 1, Status: domain.RunnerStatusOnline, RunnerVersion: "99.0.0",
		Runtimes: []domain.RunnerRuntime{loginRuntime("claude-code")},
	}
	if err := st.PutRunner(machine); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRunnerSharedProjects(machine.ID, 1, []string{"shared-p"}); err != nil {
		t.Fatal(err)
	}
	if got := ExecutorCLIStatuses(st, 2, "shared-p")["claude-code"]; got.Configured {
		t.Fatalf("foreign owner runner-login counted for member: %+v", got)
	}
	if got := ExecutorCLIStatuses(st, 1, "shared-p")["claude-code"]; !got.Configured || got.Source != CLISourceRunner {
		t.Fatalf("owner should use local login: %+v", got)
	}
}

// (d) Personal key and default-runner cases stay configured (union).
func TestExecutorCLIStatusesKeepsPersonalKeyAndDefaultRunner(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.PutUser(domain.User{ID: 9, LoginName: "cli-keys", CodexAPIKey: "fixture-codex"}); err != nil {
		t.Fatal(err)
	}
	if got := ExecutorCLIStatuses(st, 9, "")["codex"]; !got.Configured || got.Source != CLISourcePersonal {
		t.Fatalf("personal key: %+v", got)
	}
	machine := domain.Runner{
		ID: "default-agy", OwnerUserID: 9, Status: domain.RunnerStatusOnline, RunnerVersion: "99.0.0",
		Runtimes: []domain.RunnerRuntime{loginRuntime("agy")},
	}
	if err := st.PutRunner(machine); err != nil {
		t.Fatal(err)
	}
	if err := st.SetDefaultRunner(9, machine.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	status := ExecutorCLIStatuses(st, 9, "")
	if !status["codex"].Configured || status["codex"].Source != CLISourcePersonal {
		t.Fatalf("codex personal key lost: %+v", status["codex"])
	}
	if !status["agy"].Configured || status["agy"].Source != CLISourceRunner {
		t.Fatalf("default runner agy: %+v", status["agy"])
	}
}

// (f) Default machine lacks claude-code; a shared runner reports it -> start
// routes onto auto-assign and lands on that runner.
func TestSOPReroutesToRunnerProvidingRequiredCLI(t *testing.T) {
	e, st := retryEngine(t)
	e.ConfigureExecution("reroute-api", "reroute-host", time.Minute, false)
	if err := st.PutProject(domain.Project{ID: "reroute-p", Name: "Reroute", OwnerID: 1}); err != nil {
		t.Fatal(err)
	}
	defaultMachine := domain.Runner{
		ID: "default-codex-only", Name: "codex-only", OwnerUserID: 1,
		Status: domain.RunnerStatusOnline, RunnerVersion: "99.0.0",
		Runtimes: []domain.RunnerRuntime{
			{Provider: "terminal", Status: domain.RuntimeStatusOnline},
			loginRuntime("codex"),
		},
	}
	claudeMachine := domain.Runner{
		ID: "shared-claude-reroute", Name: "claude-box", OwnerUserID: 1,
		Status: domain.RunnerStatusOnline, RunnerVersion: "99.0.0",
		Runtimes: []domain.RunnerRuntime{
			{Provider: "terminal", Status: domain.RuntimeStatusOnline},
			loginRuntime("claude-code"),
		},
	}
	for _, machine := range []domain.Runner{defaultMachine, claudeMachine} {
		if err := st.PutRunner(machine); err != nil {
			t.Fatal(err)
		}
		if err := st.SetRunnerSharedProjects(machine.ID, 1, []string{"reroute-p"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetProjectDefaultRunner(1, "reroute-p", defaultMachine.ID); err != nil {
		t.Fatal(err)
	}
	agent := domain.AgentDefinition{ID: "claude-agent", Name: "Claude", ProjectID: "reroute-p", ExecutorID: "claude"}
	if err := st.PutAgent(agent); err != nil {
		t.Fatal(err)
	}
	wf := domain.WorkflowDefinition{
		ID: "reroute-wf", Name: "Reroute", ProjectID: "reroute-p", SandboxProfileID: repo.DefaultSandboxProfileID,
		Nodes: []domain.WorkflowNode{{ID: "work", Name: "Work", Type: "agent", AgentID: agent.ID}},
	}
	if err := st.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	run, err := e.StartWithRepositoriesContext(wf.ID, "hi", nil, domain.TelemetryContext{
		ProjectID: "reroute-p", ResponsibleUserID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if run.ExecutionContext.ExecutionPool != domain.ExecutionPoolProjectAuto {
		t.Fatalf("expected auto-assign pool, got %+v", run.ExecutionContext)
	}
	// Wait until admitted onto the Claude machine (or already bound).
	deadline := time.Now().Add(3 * time.Second)
	for {
		current, ok := st.RunState(run.ID)
		if !ok {
			t.Fatal("run missing")
		}
		if current.ExecutionContext.ExecutionRunnerID == claudeMachine.ID {
			access := e.sopExecutorAccess(current.ExecutionContext)
			if !access.configured("claude-code") {
				t.Fatalf("bound machine does not provide claude-code: %+v", current.ExecutionContext)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("run did not bind to claude runner: %+v status=%s", current.ExecutionContext, current.Status)
		}
		e.PromoteQueuedRunsAsync()
		time.Sleep(20 * time.Millisecond)
	}
}

func TestExecutorCLIStatusesCloudPoolUnion(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.PutUser(domain.User{ID: 42, LoginName: "pool-cli"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(domain.Project{ID: "pool-p", Name: "Pool", OwnerID: 42}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutRunner(domain.Runner{
		ID: "pool-claude", Status: domain.RunnerStatusOnline, RunnerVersion: "99.0.0",
		Labels: []string{"pool"}, Runtimes: []domain.RunnerRuntime{loginRuntime("claude-code")},
	}); err != nil {
		t.Fatal(err)
	}
	e := &Engine{repo: st}
	e.ConfigureCloudRunnerPool(CloudRunnerPool{Label: "pool", Projects: []string{"pool-p"}})
	status := e.ExecutorCLIStatuses(42, "pool-p")["claude-code"]
	if !status.Configured || status.Source != CLISourceRunner {
		t.Fatalf("cloud pool claude = %+v", status)
	}
}
