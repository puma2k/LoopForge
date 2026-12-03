package repo

import (
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestRunnerDockerInventoryPersistsAndOmitsUnknown(t *testing.T) {
	s := newTestRunner(t)
	now := time.Now().UTC()
	if err := s.PutRunner(domain.Runner{ID: "docker-inv", Name: "inv", Status: domain.RunnerStatusOnline}); err != nil {
		t.Fatal(err)
	}
	runner, _ := s.Runner("docker-inv")
	if runner.DockerAvailable != nil {
		t.Fatalf("legacy runner should leave dockerAvailable unknown: %+v", runner.DockerAvailable)
	}
	if !runner.SupportsDockerSandbox() {
		t.Fatal("unknown docker field must be treated as available")
	}

	available := false
	if err := s.RunnerHeartbeat("docker-inv", nil, "1.0.0", RunnerHeartbeatInventory{
		DockerAvailable: &available,
		DockerReason:    "not installed",
	}, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	runner, _ = s.Runner("docker-inv")
	if runner.DockerAvailable == nil || *runner.DockerAvailable || runner.DockerReason != "not installed" {
		t.Fatalf("heartbeat docker inventory = %+v", runner)
	}
	if runner.SupportsDockerSandbox() {
		t.Fatal("reported missing docker must block docker sandboxes")
	}

	// Older heartbeats that omit dockerAvailable must not clear the stored value.
	if err := s.RunnerHeartbeat("docker-inv", nil, "1.0.1", RunnerHeartbeatInventory{}, now.Add(time.Second), now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	runner, _ = s.Runner("docker-inv")
	if runner.DockerAvailable == nil || *runner.DockerAvailable || runner.DockerReason != "not installed" {
		t.Fatalf("omit must preserve docker inventory: %+v", runner)
	}

	available = true
	if err := s.RunnerHeartbeat("docker-inv", nil, "1.0.2", RunnerHeartbeatInventory{
		DockerAvailable: &available,
		DockerVersion:   "28.0.1",
	}, now.Add(2*time.Second), now.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	runner, _ = s.Runner("docker-inv")
	if runner.DockerAvailable == nil || !*runner.DockerAvailable || runner.DockerVersion != "28.0.1" || runner.DockerReason != "" {
		t.Fatalf("available inventory = %+v", runner)
	}
}
