package runtime

import (
	"os/exec"
	"sync/atomic"

	"agentflow/internal/proctree"
)

// descendantReaper reaps the process tree of a command run without a PID
// namespace (the local sandbox driver). A background shell or dev server that
// called setsid() leaves the command's process group, so the group SIGKILL in
// runCommand cannot reach it. The tracker records such children while the
// command is alive, before the kernel reparents them to init.
//
// Cancellation always reaps the whole tree: a canceled task (Pause, agent done,
// stall) must not leave its background processes running. On a normal exit only
// commands that own their process group are reaped, which extends the existing
// "kill the group when the command ends" behaviour to setsid escapees and keeps
// every other command's lifetime unchanged.
type descendantReaper struct {
	tracker  atomic.Pointer[proctree.Tracker]
	canceled atomic.Bool
	stop     chan struct{}
}

// newDescendantReaper wraps cmd.Cancel so a context cancel reaps tracked
// descendants before the command itself is signalled. Call it before Start.
func newDescendantReaper(cmd *exec.Cmd) *descendantReaper {
	r := &descendantReaper{stop: make(chan struct{})}
	if cancel := cmd.Cancel; cancel != nil {
		cmd.Cancel = func() error {
			r.canceled.Store(true)
			if tracker := r.tracker.Load(); tracker != nil {
				tracker.SnapshotNow()
				tracker.KillAll()
			}
			return cancel()
		}
	}
	return r
}

// started begins tracking once the command has a PID.
func (r *descendantReaper) started(pid int) {
	tracker := proctree.NewTracker(pid)
	r.tracker.Store(tracker)
	tracker.Start(r.stop)
}

// finish stops tracking and reaps the recorded descendants when the command
// was canceled or owns its process group.
func (r *descendantReaper) finish(ownsGroup bool) {
	tracker := r.tracker.Load()
	if tracker == nil {
		return
	}
	close(r.stop)
	if ownsGroup || r.canceled.Load() {
		tracker.KillAll()
	}
}
