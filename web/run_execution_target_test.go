package web

import (
	"os/exec"
	"testing"
)

func TestRunExecutionTarget(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "run_execution_target_test.js", appBundlePath(t)).CombinedOutput(); err != nil {
		t.Fatalf("run execution target: %v\n%s", err, out)
	}
}
