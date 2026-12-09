//go:build linux

package proctree

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// writeMockProcStat creates a mock /proc/<pid>/stat file in the given
// procRoot directory.
func writeMockProcStat(t *testing.T, procRoot string, pid int, stat string) {
	t.Helper()
	dir := filepath.Join(procRoot, fmt.Sprintf("%d", pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
}

// mockProcStatLine builds a /proc/<pid>/stat line with the given PID, PPID
// and starttime. The 22 fields after the comm field satisfy parseProcStat.
//
// Layout: <pid> (<comm>) S <ppid> 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 1 0 <starttime> 0 0
func mockProcStatLine(pid, ppid int, startTime uint64) string {
	return fmt.Sprintf("%d (test) S %d 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 1 0 %d 0 0", pid, ppid, startTime)
}

func descendantPIDs(ds []descendantProc) []int {
	pids := make([]int, len(ds))
	for i, d := range ds {
		pids[i] = d.pid
	}
	sort.Ints(pids)
	return pids
}

func TestSnapshotDescendantsFrom_BasicTree(t *testing.T) {
	root := t.TempDir()

	// Tree: 1 → 2 → 3, 1 → 4; PID 5 is unrelated.
	writeMockProcStat(t, root, 1, mockProcStatLine(1, 0, 100))
	writeMockProcStat(t, root, 2, mockProcStatLine(2, 1, 200))
	writeMockProcStat(t, root, 3, mockProcStatLine(3, 2, 300))
	writeMockProcStat(t, root, 4, mockProcStatLine(4, 1, 400))
	writeMockProcStat(t, root, 5, mockProcStatLine(5, 0, 500))

	pids := descendantPIDs(snapshotDescendantsFrom(root, 1))

	if len(pids) != 3 || pids[0] != 2 || pids[1] != 3 || pids[2] != 4 {
		t.Fatalf("expected [2 3 4], got %v", pids)
	}
}

func TestSnapshotDescendantsFrom_SetsidChild(t *testing.T) {
	root := t.TempDir()

	// CLI PID 10 spawned child 11 which called setsid(). While the parent
	// is still alive (or is a zombie before Wait), PPID remains 10.
	writeMockProcStat(t, root, 10, mockProcStatLine(10, 1, 1000))
	writeMockProcStat(t, root, 11, mockProcStatLine(11, 10, 1100))

	ds := snapshotDescendantsFrom(root, 10)
	if len(ds) != 1 || ds[0].pid != 11 {
		t.Fatalf("expected [{pid:11}], got %v", ds)
	}
	if ds[0].startTime != 1100 {
		t.Fatalf("expected startTime=1100, got %d", ds[0].startTime)
	}
}

func TestSnapshotDescendantsFrom_DeepChain(t *testing.T) {
	root := t.TempDir()

	// Chain: 1 → 2 → 3 → 4 → 5
	writeMockProcStat(t, root, 1, mockProcStatLine(1, 0, 100))
	writeMockProcStat(t, root, 2, mockProcStatLine(2, 1, 200))
	writeMockProcStat(t, root, 3, mockProcStatLine(3, 2, 300))
	writeMockProcStat(t, root, 4, mockProcStatLine(4, 3, 400))
	writeMockProcStat(t, root, 5, mockProcStatLine(5, 4, 500))

	pids := descendantPIDs(snapshotDescendantsFrom(root, 1))
	if len(pids) != 4 || pids[0] != 2 || pids[1] != 3 || pids[2] != 4 || pids[3] != 5 {
		t.Fatalf("expected [2 3 4 5], got %v", pids)
	}
}

func TestSnapshotDescendantsFrom_NoDescendants(t *testing.T) {
	root := t.TempDir()

	writeMockProcStat(t, root, 10, mockProcStatLine(10, 1, 1000))
	writeMockProcStat(t, root, 20, mockProcStatLine(20, 1, 2000))

	ds := snapshotDescendantsFrom(root, 10)
	if len(ds) != 0 {
		t.Fatalf("expected no descendants, got %v", ds)
	}
}

func TestSnapshotDescendantsFrom_EmptyProc(t *testing.T) {
	root := t.TempDir()
	ds := snapshotDescendantsFrom(root, 1)
	if len(ds) != 0 {
		t.Fatalf("expected no descendants, got %v", ds)
	}
}

func TestSnapshotDescendantsFrom_MissingProcRoot(t *testing.T) {
	ds := snapshotDescendantsFrom("/nonexistent-proc-root", 1)
	if ds != nil {
		t.Fatalf("expected nil for missing proc root, got %v", ds)
	}
}

func TestSnapshotDescendantsFrom_MalformedStatSkipped(t *testing.T) {
	root := t.TempDir()

	writeMockProcStat(t, root, 1, mockProcStatLine(1, 0, 100))
	writeMockProcStat(t, root, 2, mockProcStatLine(2, 1, 200))
	// PID 3 has a malformed stat file — should be silently skipped.
	dir := filepath.Join(root, "3")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}

	pids := descendantPIDs(snapshotDescendantsFrom(root, 1))
	if len(pids) != 1 || pids[0] != 2 {
		t.Fatalf("expected [2], got %v", pids)
	}
}

func TestSnapshotDescendantsFrom_NonNumericEntriesIgnored(t *testing.T) {
	root := t.TempDir()

	writeMockProcStat(t, root, 1, mockProcStatLine(1, 0, 100))
	writeMockProcStat(t, root, 2, mockProcStatLine(2, 1, 200))
	// Create non-numeric entries like /proc/self, /proc/net, etc.
	if err := os.MkdirAll(filepath.Join(root, "self"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "net"), 0o755); err != nil {
		t.Fatal(err)
	}

	pids := descendantPIDs(snapshotDescendantsFrom(root, 1))
	if len(pids) != 1 || pids[0] != 2 {
		t.Fatalf("expected [2], got %v", pids)
	}
}

func TestSnapshotDescendantsFrom_RootNotInProc(t *testing.T) {
	root := t.TempDir()

	// Root PID 99 has no entry in /proc (already exited).
	writeMockProcStat(t, root, 2, mockProcStatLine(2, 99, 200))

	ds := snapshotDescendantsFrom(root, 99)
	// PID 2's parent is 99, which is in the owned set, so 2 is a descendant.
	if len(ds) != 1 || ds[0].pid != 2 {
		t.Fatalf("expected [2], got %v", ds)
	}
}

func TestKillDescendantsFrom_PIDReuseProtection(t *testing.T) {
	root := t.TempDir()

	// Original snapshot recorded PID 42 with startTime 5000.
	snapshot := []descendantProc{{pid: 42, startTime: 5000}}

	// But now PID 42 has been reused (different startTime).
	writeMockProcStat(t, root, 42, mockProcStatLine(42, 1, 9999))

	// killDescendantsFrom should NOT kill PID 42 because start times differ.
	// (We can't directly observe the syscall.Kill call in a unit test, but
	// we verify the function does not panic and the logic is exercised.)
	killDescendantsFrom(root, snapshot)
}

func TestKillDescendantsFrom_ProcessAlreadyExited(t *testing.T) {
	root := t.TempDir()

	// Snapshot has PID 42, but it no longer exists in /proc.
	snapshot := []descendantProc{{pid: 42, startTime: 5000}}

	// Should silently skip the missing PID.
	killDescendantsFrom(root, snapshot)
}

func TestParseProcStat_Normal(t *testing.T) {
	stat := "42 (bash) S 1 42 42 0 -1 4194304 100 0 0 0 10 5 0 0 20 0 1 0 12345 0 0"
	ppid, startTime, err := parseProcStat(stat)
	if err != nil {
		t.Fatal(err)
	}
	if ppid != 1 {
		t.Fatalf("expected ppid=1, got %d", ppid)
	}
	if startTime != 12345 {
		t.Fatalf("expected startTime=12345, got %d", startTime)
	}
}

func TestParseProcStat_CommWithSpaces(t *testing.T) {
	// The comm field can contain spaces and special characters.
	stat := "42 (Web Content (1)) S 7 42 42 0 -1 4194304 100 0 0 0 10 5 0 0 20 0 1 0 99999 0 0"
	ppid, startTime, err := parseProcStat(stat)
	if err != nil {
		t.Fatal(err)
	}
	if ppid != 7 {
		t.Fatalf("expected ppid=7, got %d", ppid)
	}
	if startTime != 99999 {
		t.Fatalf("expected startTime=99999, got %d", startTime)
	}
}

func TestParseProcStat_CommWithParens(t *testing.T) {
	// A process name like "(sd-pam)" contains embedded parentheses.
	stat := "100 ((sd-pam)) S 99 100 100 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 54321 0 0"
	ppid, startTime, err := parseProcStat(stat)
	if err != nil {
		t.Fatal(err)
	}
	if ppid != 99 {
		t.Fatalf("expected ppid=99, got %d", ppid)
	}
	if startTime != 54321 {
		t.Fatalf("expected startTime=54321, got %d", startTime)
	}
}

func TestParseProcStat_MalformedNoParen(t *testing.T) {
	_, _, err := parseProcStat("not a valid stat line")
	if err == nil {
		t.Fatal("expected error for missing closing paren")
	}
}

func TestParseProcStat_TooFewFields(t *testing.T) {
	_, _, err := parseProcStat("42 (bash) S 1")
	if err == nil {
		t.Fatal("expected error for too few fields after comm")
	}
}

func TestSnapshotDescendantsFrom_StartTimesPreserved(t *testing.T) {
	root := t.TempDir()

	writeMockProcStat(t, root, 100, mockProcStatLine(100, 1, 5000))
	writeMockProcStat(t, root, 101, mockProcStatLine(101, 100, 5500))
	writeMockProcStat(t, root, 102, mockProcStatLine(102, 100, 6000))

	ds := snapshotDescendantsFrom(root, 100)
	startTimes := make(map[int]uint64)
	for _, d := range ds {
		startTimes[d.pid] = d.startTime
	}
	if startTimes[101] != 5500 {
		t.Fatalf("expected startTime[101]=5500, got %d", startTimes[101])
	}
	if startTimes[102] != 6000 {
		t.Fatalf("expected startTime[102]=6000, got %d", startTimes[102])
	}
}
