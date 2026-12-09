//go:build !linux

package proctree

// Tracker is a no-op on non-Linux platforms; /proc is not available,
// so there is no process tree to walk. macOS and Windows descendant cleanup
// are explicitly out of scope (see plan §1).
type Tracker struct{}

// NewTracker returns an inert tracker on non-Linux platforms.
func NewTracker(_ int) *Tracker { return &Tracker{} }

// Start is a no-op on non-Linux platforms.
func (t *Tracker) Start(_ <-chan struct{}) {}

// SnapshotNow is a no-op on non-Linux platforms.
func (t *Tracker) SnapshotNow() {}

// KillAll is a no-op on non-Linux platforms.
func (t *Tracker) KillAll() {}
