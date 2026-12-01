package engine

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"errors"
	"testing"
)

func TestHardFailureRoutesToHuman(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		node domain.WorkflowNode
		wf   domain.WorkflowDefinition
		want bool
	}{
		{"node human", domain.WorkflowNode{OnFailure: "human"}, domain.WorkflowDefinition{}, true},
		{"sop flag", domain.WorkflowNode{}, domain.WorkflowDefinition{HardFailureHuman: true}, true},
		{"explicit fail wins", domain.WorkflowNode{OnFailure: "fail"}, domain.WorkflowDefinition{HardFailureHuman: true}, false},
		{"explicit reject wins", domain.WorkflowNode{OnFailure: "reject"}, domain.WorkflowDefinition{HardFailureHuman: true}, false},
		{"default", domain.WorkflowNode{}, domain.WorkflowDefinition{}, false},
	}
	for _, tc := range cases {
		if got := hardFailureRoutesToHuman(tc.node, tc.wf); got != tc.want {
			t.Fatalf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestNodeFailedAtHumanOnExhaustedAttempts(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	e := New(store, nil)
	run := domain.Run{
		ID:     "run-hf-human",
		Status: "running",
		WorkflowSnapshot: domain.WorkflowDefinition{
			ID: "wf", Name: "wf",
			Nodes: []domain.WorkflowNode{{ID: "n1", Name: "step", Type: "script", MaxAttempts: 1, OnFailure: "human"}},
		},
		Nodes: map[string]*domain.NodeRun{
			"n1": {Status: "running", Attempt: 1},
		},
	}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	e.nodeFailedAt(run.ID, run.WorkflowSnapshot.Nodes[0], 1, run.Generation, errors.New("boom script"), false)
	got, ok := store.RunState(run.ID)
	if !ok {
		t.Fatal("missing run")
	}
	nr := got.Nodes["n1"]
	if nr == nil || nr.Status != "waiting_approval" {
		t.Fatalf("node status = %+v", nr)
	}
	if nr.Activity != "执行失败，等待人工决策" {
		t.Fatalf("activity = %q", nr.Activity)
	}
}

func TestNodeFailedAtDefaultStillFails(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	e := New(store, nil)
	run := domain.Run{
		ID:     "run-hf-fail",
		Status: "running",
		WorkflowSnapshot: domain.WorkflowDefinition{
			ID: "wf", Name: "wf",
			Nodes: []domain.WorkflowNode{{ID: "n1", Name: "step", Type: "script", MaxAttempts: 1}},
		},
		Nodes: map[string]*domain.NodeRun{
			"n1": {Status: "running", Attempt: 1},
		},
	}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	e.nodeFailedAt(run.ID, run.WorkflowSnapshot.Nodes[0], 1, run.Generation, errors.New("boom"), false)
	got, _ := store.RunState(run.ID)
	if got.Nodes["n1"].Status != "failed" {
		t.Fatalf("want failed, got %s", got.Nodes["n1"].Status)
	}
}

func TestNodeFailedAtSOPFlagHuman(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	e := New(store, nil)
	run := domain.Run{
		ID:     "run-hf-sop",
		Status: "running",
		WorkflowSnapshot: domain.WorkflowDefinition{
			ID: "wf", Name: "wf", HardFailureHuman: true,
			Nodes: []domain.WorkflowNode{{ID: "n1", Name: "step", Type: "script", MaxAttempts: 1}},
		},
		Nodes: map[string]*domain.NodeRun{
			"n1": {Status: "running", Attempt: 1},
		},
	}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	e.nodeFailedAt(run.ID, run.WorkflowSnapshot.Nodes[0], 1, run.Generation, errors.New("crash"), false)
	got, _ := store.RunState(run.ID)
	if got.Nodes["n1"].Status != "waiting_approval" {
		t.Fatalf("want waiting_approval, got %s", got.Nodes["n1"].Status)
	}
}

func TestNodeFailedAtExplicitFailBeatsSOPFlag(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	e := New(store, nil)
	run := domain.Run{
		ID:     "run-hf-explicit",
		Status: "running",
		WorkflowSnapshot: domain.WorkflowDefinition{
			ID: "wf", Name: "wf", HardFailureHuman: true,
			Nodes: []domain.WorkflowNode{{ID: "n1", Name: "step", Type: "script", MaxAttempts: 1, OnFailure: "fail"}},
		},
		Nodes: map[string]*domain.NodeRun{
			"n1": {Status: "running", Attempt: 1},
		},
	}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	e.nodeFailedAt(run.ID, run.WorkflowSnapshot.Nodes[0], 1, run.Generation, errors.New("crash"), false)
	got, _ := store.RunState(run.ID)
	if got.Nodes["n1"].Status != "failed" {
		t.Fatalf("want failed, got %s", got.Nodes["n1"].Status)
	}
}
