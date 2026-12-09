// Package proctree tracks and reaps the descendants of a process, including
// ones that escaped its process group with setsid() (background shells, dev
// servers). The runner's host execution path and the runtime's local sandbox
// both use it, so there is a single implementation of the /proc walk and its
// PID-reuse protection. On non-Linux platforms the tracker is a no-op.
package proctree
