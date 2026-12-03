package engine

import (
	"context"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func boolPtr(v bool) *bool { return &v }

func TestCandidateSupportsSandboxRespectsDockerInventory(t *testing.T) {
	e, _ := retryEngine(t)
	missing := autoAssignCandidate{runner: domain.Runner{
		ID: "no-docker", OS: "linux", NativeSandboxAvailable: true, DockerAvailable: boolPtr(false),
	}}
	unknown := autoAssignCandidate{runner: domain.Runner{ID: "legacy", OS: "linux", NativeSandboxAvailable: true}}
	ok := autoAssignCandidate{runner: domain.Runner{
		ID: "with-docker", OS: "linux", DockerAvailable: boolPtr(true),
	}}
	if e.candidateSupportsSandbox(missing, domain.SandboxDriverDocker) {
		t.Fatal("missing docker should not support docker sandboxes")
	}
	if !e.candidateSupportsSandbox(unknown, domain.SandboxDriverDocker) {
		t.Fatal("unknown docker field must not block")
	}
	if !e.candidateSupportsSandbox(ok, domain.SandboxDriverDocker) {
		t.Fatal("reported docker should support docker sandboxes")
	}
	if !e.candidateSupportsSandbox(missing, domain.SandboxDriverNative) {
		t.Fatal("native should still be available when docker is missing")
	}
}

func TestResolveSandboxForRunnerFallsBackToNativeOrFailsClearly(t *testing.T) {
	e, store := retryEngine(t)
	runner := domain.Runner{
		ID: "cuong", Name: "cuong", OS: "linux", Status: domain.RunnerStatusOnline,
		RunnerVersion: "99.0.0", NativeSandboxAvailable: true, DockerAvailable: boolPtr(false),
		DockerReason: "not installed",
	}
	if err := store.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	docker := domain.SandboxProfile{
		ID: "needs-docker", Name: "Needs Docker", ProjectID: "platform",
		Driver: domain.SandboxDriverDocker, Dockerfile: &domain.SandboxDockerfile{Content: "FROM alpine"},
	}
	if err := store.PutSandbox(docker); err != nil {
		t.Fatal(err)
	}

	got, err := e.resolveSandboxForRunner(runner.ID, docker, "platform", true)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != repo.TestNativeSandboxID || got.Driver == domain.SandboxDriverDocker {
		t.Fatalf("auto-select fallback = %+v", got)
	}

	_, err = e.resolveSandboxForRunner(runner.ID, docker, "platform", false)
	if err == nil || !strings.Contains(err.Error(), "Docker is not installed") || !strings.Contains(err.Error(), "cuong") {
		t.Fatalf("fixed docker profile error = %v", err)
	}
}

func TestSelectSOPSandboxSkipsDockerWhenRunnerLacksIt(t *testing.T) {
	e, store := retryEngine(t)
	runner := domain.Runner{
		ID: "no-docker", Name: "no-docker", OS: "linux", Status: domain.RunnerStatusOnline,
		RunnerVersion: domain.RunnerVersionGitSSH, NativeSandboxAvailable: true, DockerAvailable: boolPtr(false),
	}
	if err := store.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	wf := domain.WorkflowDefinition{ProjectID: "platform", AutoSelectSandbox: true}
	ec := domain.TelemetryContext{ProjectID: "platform", ExecutionRunnerID: runner.ID, ExecutionPinned: true}
	e.SelectSOPSandbox = func(context.Context, SOPSandboxSelection) string { return repo.TestNativeSandboxID }
	profile, _, err := e.selectSOPSandbox(context.Background(), wf, &ec, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if profile.Driver == domain.SandboxDriverDocker {
		t.Fatalf("selected docker despite missing docker: %+v", profile)
	}
	if ec.ExecutionRunnerID != runner.ID {
		t.Fatalf("runner remapped to %q", ec.ExecutionRunnerID)
	}
}
