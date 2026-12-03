package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectDockerMissingBinary(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	ResetDockerReadyCache()
	status := DetectDocker(context.Background())
	if status.Available || status.Reason != "not installed" {
		t.Fatalf("missing docker: %+v", status)
	}
	if DockerReady() {
		t.Fatal("DockerReady should be false when docker is missing")
	}
}

func TestDetectDockerDaemonDown(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = info ]; then echo 'Cannot connect to the Docker daemon' >&2; exit 1; fi\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	ResetDockerReadyCache()
	status := DetectDocker(context.Background())
	if status.Available || !strings.Contains(status.Reason, "daemon not reachable") {
		t.Fatalf("daemon down: %+v", status)
	}
}

func TestDetectDockerOK(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \"$1\" in\n  info) exit 0 ;;\n  version) echo '28.0.1'; exit 0 ;;\nesac\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	ResetDockerReadyCache()
	status := DetectDocker(context.Background())
	if !status.Available || status.Version != "28.0.1" || status.Reason != "" {
		t.Fatalf("docker ok: %+v", status)
	}
	if !DockerReady() {
		t.Fatal("DockerReady should be true")
	}
}
