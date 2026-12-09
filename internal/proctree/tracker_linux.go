//go:build linux

package proctree

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// descendantProc holds the PID and start time of a process discovered during
// a /proc tree walk. The start time (field 22 from /proc/<pid>/stat, in
// clock ticks since boot) is compared before signalling to guard against
// PID reuse.
type descendantProc struct {
	pid       int
	startTime uint64
}

const defaultProcRoot = "/proc"

// descendantPollInterval is how often Tracker re-walks /proc while
// the root process is alive. It is deliberately short: a child that calls
// setsid() escapes the process group and, the instant the root exits, the
// kernel reparents it to init (PPID 1) — erasing the PPID link a post-mortem
// walk would need. Sampling frequently while the root lives captures such a
// child before it is hidden.
const descendantPollInterval = 250 * time.Millisecond

// Tracker accumulates every descendant of a root PID observed over
// the lifetime of that root. It exists to defeat the exit-time reparent race:
// a one-shot snapshot taken after the root has started exiting (for example,
// when its stdout/stderr pipes reach EOF) can miss setsid'd children that have
// already been reparented to init. By sampling the tree repeatedly *while the
// root is still alive* — and once more immediately before the root is
// terminated — we record those children so they can be SIGKILLed during
// teardown even after they escape the process group.
type Tracker struct {
	rootPID  int
	procRoot string
	interval time.Duration

	mu   sync.Mutex
	seen map[int]descendantProc
}

// NewTracker creates a tracker for rootPID backed by the real /proc.
func NewTracker(rootPID int) *Tracker {
	return &Tracker{
		rootPID:  rootPID,
		procRoot: defaultProcRoot,
		interval: descendantPollInterval,
		seen:     make(map[int]descendantProc),
	}
}

// Start launches the background poller. It samples the descendant tree once
// immediately and then every interval until stop is closed. The caller must
// close stop exactly once (typically from the teardown path) to end the
// goroutine. Start must be called at most once per tracker.
func (t *Tracker) Start(stop <-chan struct{}) {
	go func() {
		t.SnapshotNow()
		ticker := time.NewTicker(t.interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				t.SnapshotNow()
			}
		}
	}()
}

// SnapshotNow walks /proc once right now and merges any newly observed
// descendants into the accumulated set. Call it directly — in addition to the
// background poller — immediately before terminating the root, so that a
// descendant spawned inside the final poll gap is still captured while the
// root is provably alive. Safe for concurrent use with the poller goroutine.
func (t *Tracker) SnapshotNow() {
	ds := snapshotDescendantsFrom(t.procRoot, t.rootPID)
	if len(ds) == 0 {
		return
	}
	t.mu.Lock()
	for _, d := range ds {
		// Keep the most recently observed start time for a PID: if the PID
		// was recycled during the task, the latest occupant is what we want
		// to reconcile against at kill time.
		t.seen[d.pid] = d
	}
	t.mu.Unlock()
}

// KillAll SIGKILLs every accumulated descendant. Before signalling each PID it
// re-reads the start time from /proc so that a PID the kernel has since
// recycled for an unrelated process is left alone (PID-reuse protection).
// Errors are silently ignored (best-effort). Call it once, after the root's
// process group has been terminated, to reap setsid escapees that the group
// signal could not reach.
func (t *Tracker) KillAll() {
	t.mu.Lock()
	ds := make([]descendantProc, 0, len(t.seen))
	for _, d := range t.seen {
		ds = append(ds, d)
	}
	t.mu.Unlock()
	killDescendantsFrom(t.procRoot, ds)
}

// snapshotDescendantsFrom walks procRoot to build the transitive descendant
// tree rooted at rootPID. It returns every descendant's PID and start time so
// that the caller can kill them later with PID-reuse protection. The root PID
// itself is excluded from the result. Errors reading individual /proc entries
// are silently skipped (the process may have already exited).
//
// It accepts a custom proc root so that unit tests can supply a mock /proc
// filesystem.
//
// This MUST be called while rootPID's /proc entry still exists and, more
// importantly, while rootPID is still alive. After rootPID exits, setsid'd
// children are reparented to init (PPID 1) and become unfindable by tree walk
// even before cmd.Wait reaps the root zombie.
func snapshotDescendantsFrom(procRoot string, rootPID int) []descendantProc {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil
	}

	type procInfo struct {
		ppid      int
		startTime uint64
	}

	procs := make(map[int]procInfo)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		ppid, st, err := readProcStatFrom(procRoot, pid)
		if err != nil {
			continue // process may have already exited
		}
		procs[pid] = procInfo{ppid: ppid, startTime: st}
	}

	// Build transitive closure from rootPID. This follows the same
	// algorithm as the Docker conversation supervisor's Python
	// descendants() function (internal/runtime/conversation_docker_process.go).
	owned := map[int]bool{rootPID: true}
	for {
		changed := false
		for pid, info := range procs {
			if !owned[pid] && owned[info.ppid] {
				owned[pid] = true
				changed = true
			}
		}
		if !changed {
			break
		}
	}

	// Collect descendants (root itself is excluded).
	var result []descendantProc
	for pid := range owned {
		if pid == rootPID {
			continue
		}
		if info, ok := procs[pid]; ok {
			result = append(result, descendantProc{pid: pid, startTime: info.startTime})
		}
	}
	return result
}

// killDescendantsFrom sends SIGKILL to each process in a previously captured
// snapshot. Before signalling, it re-reads the process start time from
// procRoot to guard against PID reuse. Errors are silently ignored
// (best-effort). It accepts a custom proc root for testing.
func killDescendantsFrom(procRoot string, descendants []descendantProc) {
	for _, d := range descendants {
		_, currentStart, err := readProcStatFrom(procRoot, d.pid)
		if err != nil {
			continue // process already exited
		}
		if currentStart != d.startTime {
			continue // PID has been reused by a different process
		}
		_ = syscall.Kill(d.pid, syscall.SIGKILL)
	}
}

// readProcStatFrom reads /proc/<pid>/stat from a given proc root and returns
// the parent PID (field 4) and start time (field 22, clock ticks since boot).
func readProcStatFrom(procRoot string, pid int) (ppid int, startTime uint64, err error) {
	data, err := os.ReadFile(fmt.Sprintf("%s/%d/stat", procRoot, pid))
	if err != nil {
		return 0, 0, err
	}
	return parseProcStat(string(data))
}

// parseProcStat extracts PPID (field 4) and start time (field 22) from a
// /proc/<pid>/stat line. The comm field (field 2) is enclosed in parentheses
// and may contain spaces or other special characters, so we locate the last
// ')' to skip it reliably.
//
// Field layout after the comm (0-indexed from the character after ") "):
//
//	[0]=state  [1]=ppid  [2]=pgrp  ...  [19]=starttime  ...
func parseProcStat(stat string) (ppid int, startTime uint64, err error) {
	idx := strings.LastIndex(stat, ")")
	if idx < 0 || idx+2 >= len(stat) {
		return 0, 0, fmt.Errorf("malformed stat: no closing paren")
	}
	// Fields after ") " start at field 3; ppid is field 4 (index 1),
	// starttime is field 22 (index 19).
	rest := stat[idx+2:]
	fields := strings.Fields(rest)
	if len(fields) < 20 {
		return 0, 0, fmt.Errorf("malformed stat: need ≥20 fields after comm, got %d", len(fields))
	}
	ppid, err = strconv.Atoi(fields[1])
	if err != nil {
		return 0, 0, fmt.Errorf("parse ppid: %w", err)
	}
	startTime, err = strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("parse starttime: %w", err)
	}
	return ppid, startTime, nil
}
