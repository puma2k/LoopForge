package httpapi

import (
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestExecutionTargetInRunView(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.PutRunner(domain.Runner{ID: "toan", Name: "toan", OS: "linux", RunnerVersion: "1.2.3", Status: domain.RunnerStatusOnline}); err != nil {
		t.Fatal(err)
	}
	cloud := withExecutionTarget(st, domain.Run{ID: "c", ExecutionContext: domain.TelemetryContext{ExecutionMode: domain.ExecutionModeCloud}})
	if cloud.ExecutionTarget == nil || cloud.ExecutionTarget.Mode != "cloud" || cloud.ExecutionTarget.RunnerID != "" {
		t.Fatalf("cloud target = %+v", cloud.ExecutionTarget)
	}
	routed := withExecutionTarget(st, domain.Run{ID: "r", ExecutionContext: domain.TelemetryContext{
		ExecutionMode: domain.ExecutionModeRunner, ExecutionRunnerID: "toan", ExecutionTargetReason: "Auto-routed to machine toan: Claude Code has no personal key on the platform but is logged in there"}})
	got := routed.ExecutionTarget
	if got == nil || got.Mode != "runner" || got.RunnerID != "toan" || got.RunnerName != "toan" || got.RunnerOS != "linux" || got.RunnerVersion != "1.2.3" || got.Reason == "" {
		t.Fatalf("runner target = %+v", got)
	}
	if pending := withExecutionTarget(st, domain.Run{ID: "q"}); pending.ExecutionTarget != nil {
		t.Fatalf("unassigned run has target %+v", pending.ExecutionTarget)
	}
}
