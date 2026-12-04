package engine

import (
	"errors"
	"strings"
	"testing"
	"time"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func preflightFixture(t *testing.T) (*Engine, *repo.Store, domain.WorkflowDefinition) {
	t.Helper()
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.PutProject(domain.Project{ID: "p1", Name: "P1", OwnerID: 1}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutAgent(domain.AgentDefinition{ID: "impl", Name: "Impl", ProjectID: "p1", ExecutorID: "claude"}); err != nil {
		t.Fatal(err)
	}
	wf := domain.WorkflowDefinition{ID: "wf", ProjectID: "p1", Nodes: []domain.WorkflowNode{{ID: "implement", Type: "agent", AgentID: "impl"}}}
	return &Engine{repo: st}, st, wf
}

func putLoginRunner(t *testing.T, st *repo.Store, id, name string, owner int64, status string, shared bool) {
	t.Helper()
	r := domain.Runner{ID: id, Name: name, OwnerUserID: owner, Status: status, RunnerVersion: "99.0.0", OS: "linux",
		Runtimes: []domain.RunnerRuntime{{Provider: "claude-code", AuthMode: domain.RuntimeAuthLocal, Status: domain.RuntimeStatusOnline}}}
	if err := st.PutRunner(r); err != nil {
		t.Fatal(err)
	}
	if shared {
		if err := st.SetRunnerSharedProjects(id, owner, []string{"p1"}); err != nil {
			t.Fatal(err)
		}
	}
}

func cloudContext() domain.TelemetryContext {
	return domain.TelemetryContext{ProjectID: "p1", ResponsibleUserID: 1, ExecutionMode: domain.ExecutionModeCloud}
}

func TestPreflightAutoRoutesToLoggedInRunnerWhenKeyMissing(t *testing.T) {
	e, st, wf := preflightFixture(t)
	putLoginRunner(t, st, "other", "zeta", 1, domain.RunnerStatusOnline, true)
	putLoginRunner(t, st, "toan", "toan", 1, domain.RunnerStatusOnline, true)
	if err := st.SetProjectDefaultRunner(1, "p1", "toan"); err != nil {
		t.Fatal(err)
	}
	ec := cloudContext()
	if err := e.preflightSOPExecution(&ec, wf); err != nil {
		t.Fatal(err)
	}
	if ec.ExecutionRunnerID != "toan" || ec.ExecutionMode != domain.ExecutionModeRunner {
		t.Fatalf("not routed to the project default runner: %+v", ec)
	}
	if !strings.HasPrefix(ec.ExecutionTargetReason, "Auto-routed to machine toan: ") || !strings.Contains(ec.ExecutionTargetReason, "has no personal key on the platform but is logged in there") {
		t.Fatalf("reason = %q", ec.ExecutionTargetReason)
	}
}

func TestPreflightFallsBackToAnyOwnedRunnerAndSkipsOffline(t *testing.T) {
	e, st, wf := preflightFixture(t)
	putLoginRunner(t, st, "off", "aaa-offline", 1, domain.RunnerStatusOffline, true)
	putLoginRunner(t, st, "on", "zzz-online", 1, domain.RunnerStatusOnline, true)
	ec := cloudContext()
	if err := e.preflightSOPExecution(&ec, wf); err != nil {
		t.Fatal(err)
	}
	if ec.ExecutionRunnerID != "on" {
		t.Fatalf("runner = %q", ec.ExecutionRunnerID)
	}
}

func TestPreflightFailsFastNamingNearUsableRunner(t *testing.T) {
	e, st, wf := preflightFixture(t)
	putLoginRunner(t, st, "toan", "toan", 1, domain.RunnerStatusOffline, false)
	ec := cloudContext()
	err := e.preflightSOPExecution(&ec, wf)
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.Kind != apperr.Conflict {
		t.Fatalf("want a conflict error, got %v", err)
	}
	for _, want := range []string{"Claude Code", "personal API key", "'toan'", "offline", "not shared with this project"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("message %q lacks %q", err.Error(), want)
		}
	}
	if ec.ExecutionRunnerID != "" || ec.ExecutionMode != domain.ExecutionModeCloud {
		t.Fatalf("context mutated on failure: %+v", ec)
	}
}

func TestPreflightFailsFastWithNoRunner(t *testing.T) {
	e, _, wf := preflightFixture(t)
	ec := cloudContext()
	if err := e.preflightSOPExecution(&ec, wf); err == nil || !strings.Contains(err.Error(), "personal API key") {
		t.Fatalf("err = %v", err)
	}
}

func TestPreflightKeepsCloudWhenKeyPresent(t *testing.T) {
	e, st, wf := preflightFixture(t)
	putLoginRunner(t, st, "toan", "toan", 1, domain.RunnerStatusOnline, true)
	if _, err := st.UpdateUserCredentials(1, repo.UserCredentialUpdate{ClaudeCodeAPIKey: "fixture-key"}); err != nil {
		t.Fatal(err)
	}
	ec := cloudContext()
	if err := e.preflightSOPExecution(&ec, wf); err != nil {
		t.Fatal(err)
	}
	if ec.ExecutionRunnerID != "" || ec.ExecutionMode != domain.ExecutionModeCloud || ec.ExecutionTargetReason != "" {
		t.Fatalf("cloud run was rerouted: %+v", ec)
	}
}

func TestPreflightIgnoresRunnerOwnedByAnotherUser(t *testing.T) {
	e, st, wf := preflightFixture(t)
	p1, _ := st.Project("p1")
	p1.Members = []domain.ProjectMember{{UserID: 7, Role: "member"}}
	if err := st.PutProject(p1); err != nil {
		t.Fatal(err)
	}
	putLoginRunner(t, st, "theirs", "theirs", 7, domain.RunnerStatusOnline, true)
	ec := cloudContext()
	if err := e.preflightSOPExecution(&ec, wf); err == nil {
		t.Fatal("another user's login must not satisfy the requirement")
	}
}

func TestIgnoredRunnerPreferencesExplainFallback(t *testing.T) {
	_, st, _ := preflightFixture(t)
	// The bug case: user 2 saved a project default, but is not a member.
	putLoginRunner(t, st, "toan", "toan", 2, domain.RunnerStatusOnline, false)
	if err := st.PutProject(domain.Project{ID: "p2", Name: "P2", OwnerID: 1, Members: []domain.ProjectMember{{UserID: 2, Role: "member"}}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRunnerSharedProjects("toan", 2, []string{"p2"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetProjectDefaultRunner(2, "p2", "toan"); err != nil {
		t.Fatal(err)
	}
	// Membership is lost afterwards: the preference row stays but is ignored.
	p, _ := st.Project("p2")
	p.Members = []domain.ProjectMember{}
	if err := st.PutProject(p); err != nil {
		t.Fatal(err)
	}
	got := st.IgnoredRunnerPreferences(2, "p2")
	if len(got) != 1 || got[0].Scope != "project" || got[0].RunnerID != "toan" || !strings.Contains(got[0].Reason, "not a member") {
		t.Fatalf("ignored = %+v", got)
	}
	if err := st.SetDefaultRunner(2, "toan", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := st.IgnoredRunnerPreferences(2, "p2"); len(got) != 2 || got[1].Scope != "personal" {
		t.Fatalf("ignored = %+v", got)
	}
}
