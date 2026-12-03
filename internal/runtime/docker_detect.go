package runtime

import (
	"context"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const dockerDetectTimeout = 3 * time.Second

// DockerStatus is the non-secret Docker inventory a runner reports to the
// control plane: binary present and daemon reachable via `docker info`.
type DockerStatus struct {
	Available bool
	Version   string
	Reason    string
}

// DetectDocker reports whether the docker CLI is on PATH and the daemon
// answers `docker info` within a short timeout. Callers use this at runner
// startup and on each inventory/heartbeat rescan.
func DetectDocker(ctx context.Context) DockerStatus {
	if _, err := exec.LookPath("docker"); err != nil {
		return DockerStatus{Reason: "not installed"}
	}
	infoCtx, cancel := context.WithTimeout(ctx, dockerDetectTimeout)
	defer cancel()
	if out, err := exec.CommandContext(infoCtx, "docker", "info").CombinedOutput(); err != nil {
		reason := "daemon not reachable"
		if infoCtx.Err() != nil {
			reason = "daemon not reachable (timeout)"
		} else if msg := firstDockerErrorLine(string(out)); msg != "" {
			reason = "daemon not reachable: " + msg
		}
		return DockerStatus{Reason: reason}
	}
	version := probeDockerServerVersion(ctx)
	return DockerStatus{Available: true, Version: version}
}

func probeDockerServerVersion(ctx context.Context) string {
	versionCtx, cancel := context.WithTimeout(ctx, dockerDetectTimeout)
	defer cancel()
	out, err := exec.CommandContext(versionCtx, "docker", "version", "--format", "{{.Server.Version}}").Output()
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(out))
	if idx := strings.IndexByte(line, '\n'); idx >= 0 {
		line = strings.TrimSpace(line[:idx])
	}
	if len(line) > 64 {
		line = line[:64]
	}
	return line
}

func firstDockerErrorLine(output string) string {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "error") || strings.Contains(lower, "cannot connect") || strings.Contains(lower, "is the docker daemon running") {
			if len(line) > 160 {
				line = line[:160]
			}
			return line
		}
	}
	return ""
}

var dockerReady struct {
	sync.Mutex
	checked time.Time
	ok      bool
}

// DockerReady reports whether the Docker daemon answers, cached for a minute
// because the UI asks on every page load.
func DockerReady() bool {
	dockerReady.Lock()
	defer dockerReady.Unlock()
	if time.Since(dockerReady.checked) < time.Minute {
		return dockerReady.ok
	}
	ok := DetectDocker(context.Background()).Available
	dockerReady.checked, dockerReady.ok = time.Now(), ok
	return ok
}

// ResetDockerReadyCache clears the DockerReady cache. Tests use it after
// changing PATH or installing a fake docker binary.
func ResetDockerReadyCache() {
	dockerReady.Lock()
	dockerReady.checked = time.Time{}
	dockerReady.ok = false
	dockerReady.Unlock()
}
