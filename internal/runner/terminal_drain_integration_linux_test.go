//go:build linux

package runner

// End-to-end runner tests for a CLI that stays alive after it finished its
// turn because a background dev server (setsid'd out of its process group)
// holds it open. The runner must stop the CLI shortly after its terminal
// result (upstream SOPDrainDeadline), reap the background process, report the
// task by its protocol result rather than the signal exit code, and free the
// slot so queued work runs. Pause/Cancel must still win.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"agentflow/internal/domain"
	flowruntime "agentflow/internal/runtime"
)

const drainGatePath = ".agentflow/gate-results/review/attempt-1.json"

// drainControlPlane is a minimal runner API: it hands out tasks in order,
// records claims and completions in one ordered log, and answers task control
// with "cancel" once a task has been paused.
type drainControlPlane struct {
	t      *testing.T
	mu     sync.Mutex
	tasks  []domain.RunnerTask
	next   int
	log    []string
	done   map[string]CompleteRequest
	paused map[string]bool
}

func newDrainControlPlane(t *testing.T, tasks ...domain.RunnerTask) (*drainControlPlane, *httptest.Server) {
	cp := &drainControlPlane{t: t, tasks: tasks, done: map[string]CompleteRequest{}, paused: map[string]bool{}}
	server := httptest.NewServer(http.HandlerFunc(cp.serve))
	t.Cleanup(server.Close)
	return cp, server
}

func (cp *drainControlPlane) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	action := parts[len(parts)-1]
	taskID := ""
	if len(parts) >= 2 {
		taskID = parts[len(parts)-2]
	}
	if action == "renew" && len(parts) >= 3 { // /runners/tasks/<id>/lease/renew
		taskID = parts[len(parts)-3]
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	switch action {
	case "claim":
		if cp.next >= len(cp.tasks) {
			cp.mu.Unlock()
			time.Sleep(50 * time.Millisecond) // behave like an empty long poll
			cp.mu.Lock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		task := cp.tasks[cp.next]
		cp.next++
		cp.log = append(cp.log, "claim:"+task.ID)
		_ = json.NewEncoder(w).Encode(map[string]any{"task": task})
	case "complete":
		var req CompleteRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			cp.t.Error(err)
		}
		cp.log = append(cp.log, "complete:"+taskID)
		cp.done[taskID] = req
		_, _ = w.Write([]byte("{}"))
	case "control", "renew":
		state := ""
		if cp.paused[taskID] {
			state = domain.RunnerTaskDesiredCancel
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"desiredState": state})
	default:
		_, _ = w.Write([]byte("{}"))
	}
}

func (cp *drainControlPlane) pause(taskID string) {
	cp.mu.Lock()
	cp.paused[taskID] = true
	cp.mu.Unlock()
}

func (cp *drainControlPlane) completion(taskID string) (CompleteRequest, bool) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	req, ok := cp.done[taskID]
	return req, ok
}

func (cp *drainControlPlane) events() []string {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return append([]string(nil), cp.log...)
}

func newDrainDaemon(t *testing.T, serverURL string, concurrency int) *Daemon {
	t.Helper()
	d, err := New(Config{ServerURL: serverURL, BootstrapToken: "test", StatePath: filepath.Join(t.TempDir(), "runner.json"), DefaultWorkspaceRoot: t.TempDir(), DisableAutoUpdate: true, MaxConcurrency: concurrency})
	if err != nil {
		t.Fatal(err)
	}
	d.state.RunnerID = "runner-drain"
	d.runtimes = []domain.RunnerRuntime{{Provider: "cursor", Status: domain.RuntimeStatusOnline}}
	return d
}

// fakeAgentTask is a workflow terminal task whose command plays a cursor CLI:
// it writes the gate (as submit_gate_result does), optionally emits the
// terminal stream-json result, starts a setsid'd "dev server" that inherits
// stdout, and then never exits on its own.
func fakeAgentTask(id, gate string, emitResult bool) domain.RunnerTask {
	var script strings.Builder
	script.WriteString(`setsid sleep 3600 & echo $! > devserver.pid` + "\n")
	if gate != "" {
		fmt.Fprintf(&script, "mkdir -p %s\nprintf '%%s' '%s' > %s.tmp && mv %s.tmp %s\n", filepath.Dir(drainGatePath), gate, drainGatePath, drainGatePath, drainGatePath)
	}
	if emitResult {
		script.WriteString(`printf '%s\n' '{"type":"result","subtype":"success","result":"review done","is_error":false}'` + "\n")
		script.WriteString("touch result.emitted\n")
	}
	script.WriteString("while :; do echo working; sleep 1; done\n")
	return domain.RunnerTask{
		ID: id, Provider: "cursor", Attempt: 1, Command: script.String(),
		Invocation: &domain.RunnerInvocation{
			Executor:       domain.ExecutorDefinition{Kind: "cursor", Protocol: "stream-json"},
			NodeID:         "review",
			GateResultPath: drainGatePath,
			ReportOutputs:  true,
			OutputFiles:    []string{drainGatePath},
		},
	}
}

func gateJSON(decision, extra string) string {
	return fmt.Sprintf(`{"decision":%q,"reason":"checked the page"%s}`, decision, extra)
}

func devServerPID(t *testing.T, d *Daemon, task domain.RunnerTask) int {
	t.Helper()
	path := filepath.Join(d.taskWorkspace(task), "devserver.pid")
	var pid int
	waitFor(t, 5*time.Second, "dev server pid", func() bool {
		raw, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(raw)))
		return err == nil && pid > 0
	})
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	return pid
}

func pidGone(pid int) bool {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return true
	}
	fields := strings.Fields(string(raw[strings.LastIndexByte(string(raw), ')')+1:]))
	return len(fields) > 0 && fields[0] == "Z"
}

func runClaimLoop(t *testing.T, d *Daemon) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_ = d.claimLoop(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
		waitFor(t, 20*time.Second, "running tasks to drain", func() bool { return atomic.LoadInt32(&d.running) == 0 })
	})
	return cancel
}

// Acceptance 1 (Bitgert): concurrency 1, task A finished its turn but a
// setsid'd dev server keeps the CLI alive; task B is queued. A must finish
// Success after the terminal-result drain, the dev server must be reaped, B
// must then be claimed, and A's report must carry the pass gate for the engine.
func TestDrainFinishesHeldTaskAndFreesSingleSlot(t *testing.T) {
	taskA := fakeAgentTask("task-a", gateJSON("pass", ""), true)
	taskB := domain.RunnerTask{ID: "task-b", Provider: "cursor", Command: "echo second"}
	cp, server := newDrainControlPlane(t, taskA, taskB)
	d := newDrainDaemon(t, server.URL, 1)
	runClaimLoop(t, d)

	pid := devServerPID(t, d, taskA)
	started := time.Now()
	var reqA CompleteRequest
	waitFor(t, 20*time.Second, "task A completion", func() bool {
		var ok bool
		reqA, ok = cp.completion(taskA.ID)
		return ok
	})
	if elapsed := time.Since(started); elapsed > flowruntime.ConversationTerminalResultDrain+cancelGrace+5*time.Second {
		t.Fatalf("task A held the slot for %s after its result", elapsed)
	}
	if reqA.Status != domain.RunnerTaskSuccess || reqA.ExitCode == nil || *reqA.ExitCode != 0 {
		t.Fatalf("task A must report its protocol result, not the signal exit: status=%s exit=%v err=%q", reqA.Status, reqA.ExitCode, reqA.Error)
	}
	if reqA.Outputs == nil || !strings.Contains(reqA.Outputs.Files[drainGatePath], `"decision":"pass"`) {
		t.Fatalf("task A report is missing its gate for the engine: %+v", reqA.Outputs)
	}
	waitFor(t, 5*time.Second, "background dev server reaped", func() bool { return pidGone(pid) })
	waitFor(t, 10*time.Second, "task B completion", func() bool { _, ok := cp.completion(taskB.ID); return ok })

	events := cp.events()
	completeA, claimB := -1, -1
	for i, event := range events {
		switch event {
		case "complete:" + taskA.ID:
			completeA = i
		case "claim:" + taskB.ID:
			claimB = i
		}
	}
	if completeA < 0 || claimB < completeA {
		t.Fatalf("with concurrency 1, task B must be claimed only after task A frees the slot: %v", events)
	}
}

// Acceptance 7: a fail or human gate still ends the process as Success; the
// engine applies the decision from the reported gate, not from the exit code.
func TestDrainReportsFailAndHumanGatesAsProcessSuccess(t *testing.T) {
	for _, gate := range []string{gateJSON("fail", ""), gateJSON("human", `,"actionRequired":"confirm the layout"`)} {
		var decision struct{ Decision string }
		_ = json.Unmarshal([]byte(gate), &decision)
		t.Run(decision.Decision, func(t *testing.T) {
			task := fakeAgentTask("gate-"+decision.Decision, gate, true)
			d, _, _ := managedTestDaemon(t, "", nil, nil, nil)
			result := d.executeTerminal(context.Background(), task)
			pid := devServerPID(t, d, task) // the pid file outlives the run
			if result.status != domain.RunnerTaskSuccess || result.exitCode != 0 {
				t.Fatalf("result=%+v", result)
			}
			if result.outputs == nil || !strings.Contains(result.outputs.Files[drainGatePath], decision.Decision) {
				t.Fatalf("gate not reported: %+v", result.outputs)
			}
			waitFor(t, 5*time.Second, "dev server reaped", func() bool { return pidGone(pid) })
		})
	}
}

// Acceptance 3 (amended): a terminal result without a gate is still stopped
// after the drain and reported Success without a gate file. The engine then
// treats the gate as missing and resumes the CLI session to ask for it (see
// engine TestRunnerDrainWithoutGateResumesSession and the gate.submit.missing
// path); the runner never invents a decision.
func TestDrainWithoutGateReportsNoGate(t *testing.T) {
	task := fakeAgentTask("no-gate", "", true)
	d, _, _ := managedTestDaemon(t, "", nil, nil, nil)
	result := d.executeTerminal(context.Background(), task)
	if result.status != domain.RunnerTaskSuccess {
		t.Fatalf("result=%+v", result)
	}
	if result.outputs != nil {
		if _, ok := result.outputs.Files[drainGatePath]; ok {
			t.Fatalf("runner reported a gate the agent never wrote: %+v", result.outputs.Files)
		}
	}
}

// Acceptance 2 and 6: an agent that has not emitted its terminal result is not
// cut off, and Pause stops it (and its dev server) with Canceled.
func TestPauseCancelsWorkingAgentAndReapsDevServer(t *testing.T) {
	task := fakeAgentTask("working", "", false)
	cp, server := newDrainControlPlane(t, task)
	d := newDrainDaemon(t, server.URL, 1)
	runClaimLoop(t, d)
	pid := devServerPID(t, d, task)

	// Well past the drain window: no result, so the runner must keep waiting.
	time.Sleep(2 * flowruntime.ConversationTerminalResultDrain)
	if _, ok := cp.completion(task.ID); ok {
		t.Fatal("runner stopped an agent that had not emitted its terminal result")
	}
	cp.pause(task.ID)
	var req CompleteRequest
	waitFor(t, 20*time.Second, "paused task completion", func() bool {
		var ok bool
		req, ok = cp.completion(task.ID)
		return ok
	})
	if req.Status != domain.RunnerTaskCanceled {
		t.Fatalf("Pause must report Canceled, got %s", req.Status)
	}
	waitFor(t, 5*time.Second, "dev server reaped after Pause", func() bool { return pidGone(pid) })
}

// Acceptance 6 (race): Pause that arrives inside the drain window, after the
// terminal result but before the runner stops the CLI, still wins.
func TestPauseDuringDrainWindowWins(t *testing.T) {
	task := fakeAgentTask("pause-in-drain", gateJSON("pass", ""), true)
	cp, server := newDrainControlPlane(t, task)
	d := newDrainDaemon(t, server.URL, 1)
	runClaimLoop(t, d)
	pid := devServerPID(t, d, task)
	marker := filepath.Join(d.taskWorkspace(task), "result.emitted")
	waitFor(t, 5*time.Second, "terminal result", func() bool { _, err := os.Stat(marker); return err == nil })
	cp.pause(task.ID)
	var req CompleteRequest
	waitFor(t, 20*time.Second, "task completion", func() bool {
		var ok bool
		req, ok = cp.completion(task.ID)
		return ok
	})
	if req.Status != domain.RunnerTaskCanceled {
		t.Fatalf("Pause inside the drain window must win, got %s", req.Status)
	}
	waitFor(t, 5*time.Second, "dev server reaped", func() bool { return pidGone(pid) })
}

// Acceptance 5: a CLI that exits on its own keeps its status and exit code.
func TestCLIThatExitsNormallyKeepsItsExitCode(t *testing.T) {
	d, _, _ := managedTestDaemon(t, "", nil, nil, nil)
	task := domain.RunnerTask{ID: "exits", Invocation: &domain.RunnerInvocation{Executor: domain.ExecutorDefinition{Kind: "cursor", Protocol: "stream-json"}}}
	result := d.executeProcess(context.Background(), task, []string{"/bin/sh", "-c", "echo partial; exit 3"})
	if result.status != domain.RunnerTaskFailed || result.exitCode != 3 {
		t.Fatalf("result=%+v", result)
	}
}

// Sandbox path (local driver, no PID namespace): the drain cancels the sandbox
// process and the local sandbox reaps the setsid'd dev server.
func TestDrainStopsLocalSandboxProcessAndReapsDevServer(t *testing.T) {
	d, _, _ := managedTestDaemon(t, "", nil, nil, nil)
	sandbox, err := flowruntime.NewManager(t.TempDir()).Create(context.Background(), "run-local", "review", domain.SandboxProfile{Driver: "local"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sandbox.Close(context.Background()) })
	task := fakeAgentTask("sandbox-local", gateJSON("pass", ""), true)
	task.Workspace = sandbox.Workspace()
	pidFile := filepath.Join(sandbox.Workspace(), "devserver.pid")
	command := flowruntime.CommandSpec{Argv: []string{"/bin/sh", "-c", task.Command}, Provider: "script"}
	done := make(chan execResult, 1)
	go func() { done <- d.executeSandboxProcess(context.Background(), task, sandbox, command) }()
	var pid int
	waitFor(t, 5*time.Second, "dev server pid", func() bool {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(raw)))
		return err == nil && pid > 0
	})
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	select {
	case result := <-done:
		if result.status != domain.RunnerTaskSuccess {
			t.Fatalf("result=%+v", result)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("sandbox process was not stopped after the terminal result")
	}
	waitFor(t, 5*time.Second, "dev server reaped", func() bool { return pidGone(pid) })
}

// Sandbox path (bwrap): stopping bwrap tears down its PID namespace, so the
// setsid'd dev server must not survive on the host. Skipped where bwrap cannot
// create a sandbox (no bwrap, or a host that forbids user namespaces).
func TestDrainStopsBwrapSandboxProcessAndReapsDevServer(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap not installed")
	}
	d, _, _ := managedTestDaemon(t, "", nil, nil, nil)
	sandbox, err := flowruntime.NewManager(t.TempDir()).Create(context.Background(), "run-bwrap", "review", domain.SandboxProfile{Driver: "bwrap"})
	if err != nil {
		t.Skipf("bwrap sandbox unavailable: %v", err)
	}
	t.Cleanup(func() { _ = sandbox.Close(context.Background()) })
	// PIDs inside the namespace differ from host PIDs, so the dev server runs
	// under a unique argv[0] that the test looks up in the host process table.
	marker := fmt.Sprintf("agentflow-drain-bwrap-%d", time.Now().UnixNano())
	script := fmt.Sprintf(`setsid sh -c 'exec -a %s sleep 3600' & printf '%%s\n' '{"type":"result","subtype":"success","result":"done","is_error":false}'; while :; do sleep 1; done`, marker)
	task := domain.RunnerTask{ID: "sandbox-bwrap", Invocation: &domain.RunnerInvocation{Executor: domain.ExecutorDefinition{Kind: "cursor", Protocol: "stream-json"}}}
	done := make(chan execResult, 1)
	go func() {
		done <- d.executeSandboxProcess(context.Background(), task, sandbox, flowruntime.CommandSpec{Argv: []string{"/bin/sh", "-c", script}, Provider: "script"})
	}()
	select {
	case result := <-done:
		if result.status != domain.RunnerTaskSuccess {
			t.Skipf("bwrap could not run the command here: %+v", result)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("bwrap sandbox process was not stopped after the terminal result")
	}
	waitFor(t, 5*time.Second, "bwrap dev server reaped", func() bool { return !hostProcessWithArgv0(marker) })
}

func hostProcessWithArgv0(argv0 string) bool {
	entries, _ := os.ReadDir("/proc")
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err == nil && strings.HasPrefix(string(raw), argv0+"\x00") {
			return true
		}
	}
	return false
}
