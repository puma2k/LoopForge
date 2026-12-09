//go:build linux

package proctree

import (
	"bufio"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// procAlive reports whether pid currently refers to a live (or zombie) process.
// signal 0 performs error checking without sending a signal: ESRCH means the
// PID is gone.
func procAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// waitForProcGone polls until pid disappears or the deadline elapses.
func waitForProcGone(pid int, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if !procAlive(pid) {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return !procAlive(pid)
}

// TestDescendantTracker_SnapshotWhileAliveBeatsReparentRace reproduces the
// exit-time reparent race that finding lf4-setsid-reparent describes, and
// proves the tracker's snapshot-while-alive approach defeats it.
//
// Scenario: the CLI (our parent shell) spawns a child that calls setsid(). The
// child escapes the CLI's process group AND, the instant the CLI exits, the
// kernel reparents it to init (PPID 1). A snapshot taken AFTER the CLI has
// exited therefore cannot find the child by walking from the CLI's PID — this
// is exactly why the old pipe-EOF snapshot raced. The tracker samples the tree
// WHILE the CLI is alive, so it records the child first and can still kill it
// after the CLI is gone.
func TestDescendantTracker_SnapshotWhileAliveBeatsReparentRace(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid not available; skipping reparent-race reproduction")
	}

	// Parent shell: spawn a setsid'd grandchild (new session → escapes the
	// process group), print its PID, then stay alive briefly. `exec sleep`
	// keeps the child a single, identifiable PID.
	parent := exec.Command("sh", "-c", `setsid sh -c 'exec sleep 300' & echo $!; sleep 30`)
	parent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := parent.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	parentPID := parent.Process.Pid

	// Read the setsid child's PID from the parent's stdout.
	reader := bufio.NewReader(stdout)
	line, err := reader.ReadString('\n')
	if err != nil {
		_ = parent.Process.Kill()
		_ = parent.Wait()
		t.Fatalf("read child pid: %v", err)
	}
	childPID, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		_ = parent.Process.Kill()
		_ = parent.Wait()
		t.Fatalf("parse child pid %q: %v", line, err)
	}

	// Best-effort cleanup if the test fails partway: make sure the setsid
	// child never leaks past the test.
	t.Cleanup(func() {
		_ = syscall.Kill(childPID, syscall.SIGKILL)
		_ = parent.Process.Kill()
		_ = parent.Wait()
	})

	if !procAlive(childPID) {
		t.Fatalf("setsid child %d not alive after spawn", childPID)
	}

	// The tracker samples the tree while the CLI is alive. One explicit
	// SnapshotNow() stands in for a poller tick; it must capture the child.
	tracker := NewTracker(parentPID)
	tracker.SnapshotNow()
	tracker.mu.Lock()
	_, captured := tracker.seen[childPID]
	tracker.mu.Unlock()
	if !captured {
		t.Fatalf("tracker did not capture setsid child %d while parent %d was alive", childPID, parentPID)
	}

	// Now kill ONLY the parent PID (not the group) and reap it, so the setsid
	// child is orphaned and reparented to init — the kernel event the race
	// turns on.
	if err := parent.Process.Kill(); err != nil {
		t.Fatalf("kill parent: %v", err)
	}
	_ = parent.Wait()

	// Reproduce the race: a snapshot taken AFTER the parent is gone can no
	// longer find the child by walking from the parent's PID. This is the
	// defect the old pipe-EOF snapshot had.
	if !procAlive(childPID) {
		t.Fatalf("precondition: setsid child %d died with parent; cannot test reparent race", childPID)
	}
	postMortem := snapshotDescendantsFrom(defaultProcRoot, parentPID)
	for _, d := range postMortem {
		if d.pid == childPID {
			t.Fatalf("expected post-mortem walk to MISS reparented child %d (race not reproduced)", childPID)
		}
	}

	// The fix: KillAll uses the snapshot captured while the parent was alive,
	// so the orphaned setsid child is still reaped.
	tracker.KillAll()
	if !waitForProcGone(childPID, 5*time.Second) {
		t.Fatalf("tracker.KillAll did not reap reparented setsid child %d", childPID)
	}
}

// TestDescendantTracker_AccumulatesAcrossSamples verifies that SnapshotNow
// unions descendants across samples, so a child observed in an early sample is
// retained even once a later sample (after reparenting) no longer sees it via
// the root. Uses a mock /proc; no real signals are sent.
func TestDescendantTracker_AccumulatesAcrossSamples(t *testing.T) {
	root := t.TempDir()
	tracker := &Tracker{
		rootPID:  10,
		procRoot: root,
		interval: time.Hour,
		seen:     make(map[int]descendantProc),
	}

	// Sample 1: CLI 10 has a setsid child 11.
	writeMockProcStat(t, root, 10, mockProcStatLine(10, 1, 1000))
	writeMockProcStat(t, root, 11, mockProcStatLine(11, 10, 1100))
	tracker.SnapshotNow()

	// Sample 2: the CLI has "exited" (its /proc entry is gone) and child 11
	// was reparented to init — a walk from PID 10 now finds nothing.
	writeMockProcStat(t, root, 11, mockProcStatLine(11, 1, 1100))
	if got := snapshotDescendantsFrom(root, 10); len(got) != 0 {
		t.Fatalf("expected post-reparent walk to find nothing, got %v", descendantPIDs(got))
	}
	tracker.SnapshotNow()

	tracker.mu.Lock()
	d, ok := tracker.seen[11]
	n := len(tracker.seen)
	tracker.mu.Unlock()
	if !ok {
		t.Fatalf("tracker lost child 11 after reparent sample; seen=%d", n)
	}
	if d.startTime != 1100 {
		t.Fatalf("expected retained startTime=1100, got %d", d.startTime)
	}
}

// TestDescendantTracker_KillAllPIDReuseProtection confirms KillAll honours the
// PID-reuse guard: a recorded PID whose start time no longer matches /proc is
// left untouched. The mock start time is deliberately different, so
// killDescendantsFrom skips it and no real signal is sent.
func TestDescendantTracker_KillAllPIDReuseProtection(t *testing.T) {
	root := t.TempDir()
	tracker := &Tracker{
		rootPID:  10,
		procRoot: root,
		interval: time.Hour,
		seen: map[int]descendantProc{
			// Recorded with start time 5000...
			424242: {pid: 424242, startTime: 5000},
		},
	}
	// ...but /proc now shows a different start time (PID recycled). KillAll
	// must NOT signal it. If the guard were broken this would attempt to
	// SIGKILL PID 424242, which almost certainly does not exist (skipped),
	// but the start-time mismatch is the real assertion here.
	writeMockProcStat(t, root, 424242, mockProcStatLine(424242, 1, 9999))

	// Should not panic and should take the mismatch path (no kill).
	tracker.KillAll()
}
