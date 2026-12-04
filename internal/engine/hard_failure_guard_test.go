package engine

import (
	"errors"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func hardFailureRun(id string, wf domain.WorkflowDefinition, nr *domain.NodeRun) domain.Run {
	return domain.Run{ID: id, Status: "waiting", WorkflowSnapshot: wf, Nodes: map[string]*domain.NodeRun{"implement": nr}}
}

func TestApproveRefusesHardFailedAgentWithoutRequiredArtifacts(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	e := New(store, nil)
	wf := domain.WorkflowDefinition{ID: "wf", Name: "wf", Nodes: []domain.WorkflowNode{{
		ID: "implement", Name: "implement", Type: "agent", ArtifactOutputs: []domain.ArtifactContract{
			{Name: "pr-request", Path: "pr-request.json", Required: true},
			{Name: "notes", Path: "notes.md"},
		},
	}}}
	run := hardFailureRun("run-hf-approve", wf, &domain.NodeRun{Status: "waiting_approval", Attempt: 1,
		Error:    "Requirement owner has no Claude Code API Key; configure it in personal settings",
		Activity: "Execution failed; awaiting human decision"})
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	err = e.Approve(run.ID, "implement", "discord")
	var blocked *HardFailureApprovalError
	if !errors.As(err, &blocked) || !errors.Is(err, ErrHardFailureApproval) {
		t.Fatalf("Approve err = %v", err)
	}
	if len(blocked.Missing) != 1 || blocked.Missing[0] != "pr-request" || !strings.Contains(err.Error(), "pr-request") {
		t.Fatalf("missing = %v / %q", blocked.Missing, err.Error())
	}
	got, _ := store.RunState(run.ID)
	if got.Nodes["implement"].Status != "waiting_approval" {
		t.Fatalf("node status = %q; a refused approval must leave the node parked", got.Nodes["implement"].Status)
	}
}

func TestApproveRefusesHardFailureWhenExecutorNeverRan(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	e := New(store, nil)
	wf := domain.WorkflowDefinition{ID: "wf", Nodes: []domain.WorkflowNode{{ID: "implement", Type: "agent"}}}
	run := hardFailureRun("run-hf-noran", wf, &domain.NodeRun{Status: "waiting_approval", Attempt: 1, Error: "crash", Activity: hardFailureActivity})
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	if err := e.Approve(run.ID, "implement", ""); !errors.Is(err, ErrHardFailureApproval) {
		t.Fatalf("0-token hard failure approved: %v", err)
	}
}

func TestApproveStillWorksForAgentThatRanAndHasArtifacts(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	e := New(store, nil)
	wf := domain.WorkflowDefinition{ID: "wf", Nodes: []domain.WorkflowNode{{ID: "implement", Type: "agent",
		ArtifactOutputs: []domain.ArtifactContract{{Name: "pr-request", Path: "pr-request.json", Required: true}}}}}
	run := hardFailureRun("run-hf-ok", wf, &domain.NodeRun{Status: "waiting_approval", Attempt: 1, Error: "late timeout", Activity: hardFailureActivity,
		Usage: domain.TokenUsage{TotalTokens: 500}})
	run.Artifacts = []domain.Artifact{{ID: "a1", RunID: run.ID, NodeID: "implement", Attempt: 1, Name: "pr-request", Path: "pr-request.json"}}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	if err := e.Approve(run.ID, "implement", ""); err != nil {
		t.Fatalf("legitimate approval refused: %v", err)
	}
}

func TestCredentialFailureEndsNodeFailedEvenWithHardFailureHuman(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	e := New(store, nil)
	node := domain.WorkflowNode{ID: "implement", Name: "implement", Type: "agent", MaxAttempts: 3}
	run := domain.Run{ID: "run-hf-cred", Status: "running",
		WorkflowSnapshot: domain.WorkflowDefinition{ID: "wf", HardFailureHuman: true, Nodes: []domain.WorkflowNode{node}},
		Nodes:            map[string]*domain.NodeRun{"implement": {Status: "running", Attempt: 1}}}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	e.nodeFailedAt(run.ID, node, 1, run.Generation, errors.New("Requirement owner has no Claude Code API Key; configure it in personal settings"), false)
	got, _ := store.RunState(run.ID)
	if st := got.Nodes["implement"].Status; st != "failed" {
		t.Fatalf("node status = %q, want failed (no retry, no human gate)", st)
	}
}
