//go:build linux

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// setsidSleepScript starts a background sleep that leaves the command's process
// group (like a dev server an agent launched), records its PID, then blocks.
const setsidSleepScript = `setsid sleep 3600 >/dev/null 2>&1 & echo $! > sleep.pid; while :; do sleep 0.1; done`

func readSleepPID(t *testing.T, workspace string) int {
	t.Helper()
	var pid int
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(filepath.Join(workspace, "sleep.pid"))
		if err == nil {
			if pid, err = strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("background sleep never recorded its PID")
	return 0
}

func processGone(pid int, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return true
		}
		// A zombie still answers signal 0; it is dead for our purposes.
		if raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat")); err == nil {
			if fields := strings.Fields(string(raw[strings.LastIndexByte(string(raw), ')')+1:])); len(fields) > 0 && fields[0] == "Z" {
				return true
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func runLocalSetsidCommand(t *testing.T, ownGroup bool) (int, <-chan error, context.CancelFunc) {
	t.Helper()
	workspace := t.TempDir()
	sandbox := &localSandbox{id: "local-descendants", workspace: workspace}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		_, err := sandbox.Exec(ctx, CommandSpec{Argv: []string{"/bin/sh", "-c", setsidSleepScript}, OwnProcessGroup: ownGroup}, nil)
		done <- err
	}()
	pid := readSleepPID(t, workspace)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	return pid, done, cancel
}

func TestLocalSandboxCancelReapsSetsidDescendants(t *testing.T) {
	for _, ownGroup := range []bool{false, true} {
		t.Run("ownGroup="+strconv.FormatBool(ownGroup), func(t *testing.T) {
			pid, done, cancel := runLocalSetsidCommand(t, ownGroup)
			// Let the tracker observe the child while the shell is alive.
			time.Sleep(400 * time.Millisecond)
			cancel()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("local sandbox Exec did not return after cancel")
			}
			if !processGone(pid, 5*time.Second) {
				t.Fatalf("setsid background process %d survived local sandbox cancel", pid)
			}
		})
	}
}

func TestLocalSandboxGroupCommandReapsSetsidDescendantsOnExit(t *testing.T) {
	workspace := t.TempDir()
	sandbox := &localSandbox{id: "local-exit", workspace: workspace}
	script := `setsid sleep 3600 >/dev/null 2>&1 & echo $! > sleep.pid; sleep 0.5`
	if _, err := sandbox.Exec(context.Background(), CommandSpec{Argv: []string{"/bin/sh", "-c", script}, OwnProcessGroup: true}, nil); err != nil {
		t.Fatal(err)
	}
	pid := readSleepPID(t, workspace)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if !processGone(pid, 5*time.Second) {
		t.Fatalf("setsid background process %d survived its process-group command", pid)
	}
}
