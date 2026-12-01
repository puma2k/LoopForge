package engine

import (
	"context"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

type recordingSandbox struct {
	runtime.Sandbox
	workspace string
	closed    bool
}

func (s *recordingSandbox) ID() string        { return "sandbox" }
func (s *recordingSandbox) Workspace() string { return s.workspace }
func (s *recordingSandbox) Close(context.Context) error {
	s.closed = true
	return nil
}

func retryableRun(t *testing.T, store *repo.Store, id string) domain.Run {
	t.Helper()
	workflow := domain.WorkflowDefinition{
		ID: "wf", Version: 1,
		Nodes: []domain.WorkflowNode{{ID: "a"}, {ID: "b"}},
		Edges: []domain.WorkflowEdge{{Source: "a", Target: "b"}},
	}
	run := domain.Run{
		ID: id, Status: "failed", WorkflowSnapshot: workflow,
		Nodes: map[string]*domain.NodeRun{
			"a": {NodeID: "a", Status: "succeeded"},
			"b": {NodeID: "b", Status: "failed"},
		},
	}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	return run
}

func retryEngine(t *testing.T) (*Engine, *repo.Store) {
	t.Helper()
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	return New(store, runtime.NewManager(t.TempDir())), store
}

// Rerunning from the entry node restarts the whole LOOP; the old container writable layer still has leftovers from the previous attempt,
// and if it is not closed explicitly it stays up until the run finally succeeds.
func TestRetryFromEntryNodeDiscardsSandbox(t *testing.T) {
	t.Parallel()
	engine, store := retryEngine(t)
	run := retryableRun(t, store, "rerun-all")
	sandbox := &recordingSandbox{workspace: engine.sandboxes.RunWorkspace(run.ID)}
	engine.runEnvs[run.ID] = &runEnvironment{sandbox: sandbox}

	if err := engine.Retry(run.ID, "a", "Rerun from the start", ""); err != nil {
		t.Fatal(err)
	}

	if !sandbox.closed {
		t.Fatal("full rerun must tear the previous container down")
	}
	if _, held := engine.runEnvs[run.ID]; held {
		t.Fatal("stale sandbox handle survived the rerun")
	}
}

// When a requirement is retriggered (instead of clicking retry), a new run is created and the old run stays failed.
// Failed runs keep their workspace and container for retry; after a fresh start from scratch nobody reclaims them.
func TestSupersedeIssueRunsDiscardsReplacedSandbox(t *testing.T) {
	t.Parallel()
	engine, store := retryEngine(t)
	old := domain.Run{
		ID: "run-old", Status: "failed",
		ExecutionContext: domain.TelemetryContext{IssueID: "issue-1"},
		Nodes:            map[string]*domain.NodeRun{},
	}
	if err := store.PutRun(old); err != nil {
		t.Fatal(err)
	}
	sandbox := &recordingSandbox{workspace: engine.sandboxes.RunWorkspace(old.ID)}
	engine.runEnvs[old.ID] = &runEnvironment{sandbox: sandbox}

	engine.SupersedeIssueRuns("issue-1", "run-new")

	if !sandbox.closed {
		t.Fatal("a run replaced by a fresh dispatch must release its container")
	}
	if _, held := engine.runEnvs[old.ID]; held {
		t.Fatal("superseded sandbox handle survived")
	}
	// Keep the workspace so the previous scene can still be inspected.
	kept, _ := store.Run(old.ID)
	if !kept.WorkspaceCleanedAt.IsZero() {
		t.Fatal("superseding must not mark the old workspace as cleaned")
	}
}

// When the same requirement triggers another LOOP, do not reclaim this LOOP's container that is waiting to retry.
func TestSupersedeIssueRunsKeepsOtherSOPRuns(t *testing.T) {
	t.Parallel()
	engine, store := retryEngine(t)
	for _, run := range []domain.Run{
		{ID: "run-backend", WorkflowID: "backend", Status: "failed", ExecutionContext: domain.TelemetryContext{IssueID: "issue-1"}, Nodes: map[string]*domain.NodeRun{}},
		{ID: "run-frontend", WorkflowID: "frontend", Status: "running", ExecutionContext: domain.TelemetryContext{IssueID: "issue-1"}, Nodes: map[string]*domain.NodeRun{}},
	} {
		if err := store.PutRun(run); err != nil {
			t.Fatal(err)
		}
	}
	sandbox := &recordingSandbox{workspace: engine.sandboxes.RunWorkspace("run-backend")}
	engine.runEnvs["run-backend"] = &runEnvironment{sandbox: sandbox}

	engine.SupersedeIssueRuns("issue-1", "run-frontend")

	if sandbox.closed {
		t.Fatal("dispatching another LOOP released the failed LOOP's retry container")
	}
}

// Failed and waiting runs keep their workspace for retry/human decision, so containers stay resident too.
// After the idle TTL, reclaim only the container; keep the workspace and recreate the container on the next retry or approval.
func TestDiscardIdleRunContainersReleasesStaleFailedAndWaitingRuns(t *testing.T) {
	t.Parallel()
	engine, store := retryEngine(t)
	runs := []domain.Run{
		{ID: "run-failed", Status: "failed", Nodes: map[string]*domain.NodeRun{"a": {NodeID: "a", Status: "failed"}}},
		{ID: "run-approval", Status: "waiting", Nodes: map[string]*domain.NodeRun{"a": {NodeID: "a", Status: "waiting_approval"}}},
		{ID: "run-executing", Status: "waiting", Nodes: map[string]*domain.NodeRun{"a": {NodeID: "a", Status: "running"}}},
		{ID: "run-input", Status: "waiting", Nodes: map[string]*domain.NodeRun{"a": {NodeID: "a", Status: "pending_input"}}},
		{ID: "run-active", Status: "running", Nodes: map[string]*domain.NodeRun{"a": {NodeID: "a", Status: "running"}}},
	}
	sandboxes := map[string]*recordingSandbox{}
	for _, run := range runs {
		if err := store.PutRun(run); err != nil {
			t.Fatal(err)
		}
		sandboxes[run.ID] = &recordingSandbox{workspace: engine.sandboxes.RunWorkspace(run.ID)}
		engine.runEnvs[run.ID] = &runEnvironment{sandbox: sandboxes[run.ID]}
	}

	if n := engine.discardIdleRunContainers(context.Background(), time.Now().UTC().Add(3*time.Hour)); n != 2 {
		t.Fatalf("discarded %d containers, want 2", n)
	}
	for id, want := range map[string]bool{"run-failed": true, "run-approval": true, "run-executing": false, "run-input": false, "run-active": false} {
		if sandboxes[id].closed != want {
			t.Fatalf("%s closed=%v, want %v", id, sandboxes[id].closed, want)
		}
		if _, held := engine.runEnvs[id]; held == want {
			t.Fatalf("%s handle held=%v after discard", id, held)
		}
	}
	kept, _ := store.Run("run-failed")
	if !kept.WorkspaceCleanedAt.IsZero() {
		t.Fatal("discarding an idle container must keep the workspace for retry")
	}
}

func TestDiscardIdleRunContainersWaitsForIdleThreshold(t *testing.T) {
	t.Parallel()
	engine, store := retryEngine(t)
	for _, run := range []domain.Run{
		{ID: "run-failed", Status: "failed", Nodes: map[string]*domain.NodeRun{}},
		{ID: "run-waiting", Status: "waiting", Nodes: map[string]*domain.NodeRun{}},
	} {
		if err := store.PutRun(run); err != nil {
			t.Fatal(err)
		}
	}
	failed := &recordingSandbox{workspace: engine.sandboxes.RunWorkspace("run-failed")}
	waiting := &recordingSandbox{workspace: engine.sandboxes.RunWorkspace("run-waiting")}
	engine.runEnvs["run-failed"] = &runEnvironment{sandbox: failed}
	engine.runEnvs["run-waiting"] = &runEnvironment{sandbox: waiting}

	if n := engine.discardIdleRunContainers(context.Background(), time.Now().UTC().Add(10*time.Minute)); n != 0 || failed.closed || waiting.closed {
		t.Fatalf("a run that just failed must keep its container for a quick retry (n=%d)", n)
	}
	if n := engine.discardIdleRunContainers(context.Background(), time.Now().UTC().Add(time.Hour)); n != 1 || !failed.closed || waiting.closed {
		t.Fatalf("after an hour only the failed run is idle (n=%d failed=%v waiting=%v)", n, failed.closed, waiting.closed)
	}
}

func TestDiscardIdleRunContainersReleasesRunnerBoundLocalSandbox(t *testing.T) {
	t.Parallel()
	engine, store := retryEngine(t)
	run := domain.Run{
		ID: "run-moved", Status: "waiting",
		ExecutionContext: domain.TelemetryContext{ExecutionMode: domain.ExecutionModeRunner, ExecutionRunnerID: "builtin"},
		Nodes:            map[string]*domain.NodeRun{"a": {NodeID: "a", Status: "waiting_approval"}},
	}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	sandbox := &recordingSandbox{workspace: engine.sandboxes.RunWorkspace(run.ID)}
	engine.runEnvs[run.ID] = &runEnvironment{sandbox: sandbox}

	if n := engine.discardIdleRunContainers(context.Background(), time.Now().UTC().Add(3*time.Hour)); n != 1 || !sandbox.closed {
		t.Fatalf("a run that moved to a runner must still release its local container (n=%d closed=%v)", n, sandbox.closed)
	}
}

// Continuing from an interruption must reuse the same container; otherwise every retry rebuilds the image.
func TestRetryFromInterruptedNodeKeepsSandbox(t *testing.T) {
	t.Parallel()
	engine, store := retryEngine(t)
	run := retryableRun(t, store, "rerun-tail")
	sandbox := &recordingSandbox{workspace: engine.sandboxes.RunWorkspace(run.ID)}
	engine.runEnvs[run.ID] = &runEnvironment{sandbox: sandbox}

	if err := engine.Retry(run.ID, "b", "Continue from interruption", ""); err != nil {
		t.Fatal(err)
	}

	if sandbox.closed {
		t.Fatal("partial retry must reuse the existing container")
	}
	if _, held := engine.runEnvs[run.ID]; !held {
		t.Fatal("partial retry dropped the sandbox handle")
	}
}
