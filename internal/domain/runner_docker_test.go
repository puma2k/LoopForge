package domain

import "testing"

func TestSupportsDockerSandboxUnknownIsAvailable(t *testing.T) {
	if !(Runner{}).SupportsDockerSandbox() {
		t.Fatal("unknown dockerAvailable must be treated as available")
	}
	available := true
	if !(Runner{DockerAvailable: &available}).SupportsDockerSandbox() {
		t.Fatal("true dockerAvailable must be available")
	}
	available = false
	if (Runner{DockerAvailable: &available}).SupportsDockerSandbox() {
		t.Fatal("false dockerAvailable must block")
	}
}

func TestDockerUnavailableMessage(t *testing.T) {
	got := DockerUnavailableMessage("cuong")
	want := "Docker is not installed (or not reachable) on runner cuong; install Docker or choose another runner"
	if got != want {
		t.Fatalf("message = %q", got)
	}
}
