package engine

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"time"

	"agentflow/internal/domain"
)

// CloudRunnerPool routes runs whose responsible user has no default
// execution machine to a platform runner carrying Label, instead of the
// control-plane host. Projects limits the routing to the listed project IDs
// ("*" matches every project). An empty Label disables the pool.
//
// Required makes the pool the only execution path for those projects: this
// host never runs their nodes, a run waits for a pool runner instead, and a
// pool run with workspace changes waits for its original runner to return.
type CloudRunnerPool struct {
	Label    string
	Projects []string
	Required bool
}

// poolBindWait bounds how long a node waits for an online pool runner.
var poolBindWait = 10 * time.Minute

// ConfigureCloudRunnerPool sets the pool used by runs started afterwards.
func (e *Engine) ConfigureCloudRunnerPool(pool CloudRunnerPool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	pool.Label = strings.TrimSpace(pool.Label)
	e.cloudPool = pool
}

// ParseCloudRunnerProjects splits a comma-separated project list.
func ParseCloudRunnerProjects(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// cloudPoolRunner picks an online pool runner for a new run of projectID.
// It reports false when the pool is off for the project or has no runner
// able to execute a run end to end; the run then executes on this host.
func (e *Engine) cloudPoolRunner(projectID string) (domain.Runner, bool) {
	e.mu.Lock()
	pool := e.cloudPool
	e.mu.Unlock()
	if !pool.serves(projectID) {
		return domain.Runner{}, false
	}
	return e.pickPoolRunner(pool.Label)
}

// ConversationCloudRunner allocates once. Later turns use the conversation's
// stored target and never pick another runner after an outage.
func (e *Engine) ConversationCloudRunner(projectID string) (string, error) {
	e.mu.Lock()
	pool := e.cloudPool
	e.mu.Unlock()
	if !pool.serves(projectID) {
		return "", nil
	}
	for _, runner := range e.repo.Runners() {
		if poolRunnerEligible(runner, pool.Label) && runner.SupportsConversationCLI() {
			return runner.ID, nil
		}
	}
	return "", fmt.Errorf("No online cloud executor currently supports conversations; upgrade the Runner and retry")
}

// serves reports whether the pool is enabled and covers projectID.
func (pool CloudRunnerPool) serves(projectID string) bool {
	return pool.Label != "" && cloudPoolServes(pool.Projects, projectID)
}

func (e *Engine) pickPoolRunner(label string, allowed ...func(domain.Runner) bool) (domain.Runner, bool) {
	candidates := e.eligiblePoolRunners(label)
	if len(allowed) > 0 && allowed[0] != nil {
		candidates = slices.DeleteFunc(candidates, func(runner domain.Runner) bool {
			return !allowed[0](runner)
		})
	}
	if len(candidates) == 0 {
		return domain.Runner{}, false
	}
	return candidates[rand.Intn(len(candidates))], true
}

// eligiblePoolRunners lists the registered runners that can take pool work
// for label right now.
func (e *Engine) eligiblePoolRunners(label string) []domain.Runner {
	var out []domain.Runner
	for _, runner := range e.repo.Runners() {
		if poolRunnerEligible(runner, label) {
			out = append(out, runner)
		}
	}
	return out
}

func poolRunnerEligible(runner domain.Runner, label string) bool {
	return runner.Status == domain.RunnerStatusOnline && poolRunnerCapable(runner, label)
}

func poolRunnerCapable(runner domain.Runner, label string) bool {
	// Pool runners receive every user's credentials, so only runners
	// registered with the platform bootstrap token (no owner) qualify;
	// a user's own machine cannot join by labelling itself.
	if runner.OwnerUserID != 0 || !runner.SupportsReportedOutputs() || !runner.SupportsIntegrate() {
		return false
	}
	for _, runnerLabel := range runner.Labels {
		if strings.TrimSpace(runnerLabel) == label {
			return true
		}
	}
	return false
}

func cloudPoolServes(projects []string, projectID string) bool {
	projectID = strings.TrimSpace(projectID)
	for _, p := range projects {
		if p == "*" || (projectID != "" && p == projectID) {
			return true
		}
	}
	return false
}

// cloudPoolRequired reports whether runs of projectID must execute in the
// pool rather than on this host.
func (e *Engine) cloudPoolRequired(projectID string) bool {
	e.mu.Lock()
	pool := e.cloudPool
	e.mu.Unlock()
	return pool.Required && pool.serves(projectID)
}

func (e *Engine) cloudPoolHasEligibleRunner(projectID string) bool {
	e.mu.Lock()
	pool := e.cloudPool
	e.mu.Unlock()
	return pool.serves(projectID) && len(e.eligiblePoolRunners(pool.Label)) > 0
}

func (e *Engine) localPlatformOnline() bool {
	if e.executes() {
		return true
	}
	e.mu.Lock()
	draining := e.draining
	fallback := strings.TrimSpace(e.fallbackWorkerURL)
	e.mu.Unlock()
	if draining {
		return false
	}
	return fallback != "" || e.repo.HasLiveWorker()
}

func (e *Engine) PlatformRunnerOnline(projectID string) bool {
	return (e.localPlatformOnline() && !e.cloudPoolRequired(projectID)) || e.cloudPoolHasEligibleRunner(projectID)
}

// CloudPoolStatus reports whether the cloud runner pool is configured and
// how many of its runners can take work right now.
func (e *Engine) CloudPoolStatus() (configured bool, online int) {
	label := e.cloudPoolLabel()
	if label == "" {
		return false, 0
	}
	return true, len(e.eligiblePoolRunners(label))
}

func (e *Engine) cloudPoolLabel() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cloudPool.Label
}

func isPoolRun(run domain.Run) bool {
	return run.ExecutionContext.ExecutionPool == domain.ExecutionModeCloud
}

// bindPoolRunner makes sure a pool run is bound to an online pool runner
// before a node starts: the first node of a run started while the pool was
// empty, a cloud-mode run of a project that now requires the pool, and a run
// whose runner went offline before any node changed its checkout. Once code
// changes exist they live only in that checkout, so the run waits for that
// machine to return before continuing. Runs on a user's own machine are left
// alone.
func (e *Engine) bindPoolRunner(ctx context.Context, run domain.Run, nodeID string) (domain.Run, error) {
	if run.ExecutionContext.ExecutionPool == domain.ExecutionPoolProjectAuto {
		// Even a pool-backed auto assignment has a frozen workspace target.
		return run, e.validateAutoAssignBinding(run)
	}
	if run.ExecutionContext.ExecutionPinned {
		if id := run.ExecutionContext.ExecutionRunnerID; id != "" {
			if r, ok := e.repo.Runner(id); !ok || r.Status != domain.RunnerStatusOnline {
				return run, fmt.Errorf("The executor machine bound to this session is temporarily unavailable; wait for the original machine to recover")
			}
		}
		return run, nil
	}
	// Parallel first nodes bind together: the first picks the machine, the
	// others re-read the run and follow it.
	release := e.lockPoolBinding(run.ID)
	defer release()
	if fresh, ok := e.repo.RunProgress(run.ID); ok {
		run = fresh
	}
	ec := run.ExecutionContext
	convert := ec.ExecutionMode == domain.ExecutionModeCloud && e.cloudPoolRequired(ec.ProjectID)
	if convert && hasCodeWorkspace(run) && hasWorkspaceProgress(run, nodeID) {
		// The control-plane checkout already holds this run's changes.
		convert = false
	}
	if !isPoolRun(run) && !convert {
		return run, nil
	}
	previous := strings.TrimSpace(ec.ExecutionRunnerID)
	if previous != "" && !convert {
		runner, ok := e.repo.Runner(previous)
		if ok && runner.Status == domain.RunnerStatusOnline {
			return run, nil
		}
		// The checkout lives only on that machine: nodes do not push
		// intermediate commits, so another machine would continue without
		// the earlier nodes' code changes.
		if hasCodeWorkspace(run) && hasWorkspaceProgress(run, nodeID) {
			name := previous
			if ok && strings.TrimSpace(runner.Name) != "" {
				name = runner.Name
			}
			return e.waitForBoundPoolRunner(ctx, run, nodeID, name)
		}
	}
	label := e.cloudPoolLabel()
	if label == "" {
		return run, errors.New("Cloud executor pool is not configured; cannot assign an executor machine for this run")
	}
	deadline := time.Now().Add(poolBindWait)
	var compatible func(domain.Runner) bool
	if snapshot := run.WorkflowSnapshot.SandboxSnapshot; run.WorkflowSnapshot.AutoSelectSandbox && snapshot != nil && snapshot.Profile.Driver != domain.SandboxDriverDocker {
		repositories := run.RepositoryContexts()
		compatible = func(runner domain.Runner) bool {
			return sopNativeRunnerSupports(runner, snapshot.Profile.Driver, run.WorkflowSnapshot, repositories)
		}
	}
	var runner domain.Runner
	announced := false
	for {
		var ok bool
		if runner, ok = e.pickPoolRunner(label, compatible); ok {
			break
		}
		if time.Now().After(deadline) {
			return run, fmt.Errorf("Cloud executor pool (%s) had no online executor machines within %d minutes; confirm an executor is started and online, then retry", label, int(poolBindWait/time.Minute))
		}
		if !announced {
			announced = true
			e.updateRun(run.ID, func(c *domain.Run) {
				e.event(c, nodeID, "execution.waiting", fmt.Sprintf("Cloud executor pool (%s) has no online executor machines; waiting up to %d minutes", label, int(poolBindWait/time.Minute)))
			})
		}
		select {
		case <-ctx.Done():
			return run, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	e.updateRun(run.ID, func(c *domain.Run) {
		c.ExecutionContext.ExecutionMode = domain.ExecutionModeRunner
		c.ExecutionContext.ExecutionPool = domain.ExecutionModeCloud
		c.ExecutionContext.ExecutionRunnerID = runner.ID
		c.ExecutionContext.RunnerWorkspaceLayout = domain.RunnerWorkspaceLayoutShared
		msg := fmt.Sprintf("Assigned cloud executor machine %s", runner.Name)
		if previous != "" {
			name := previous
			if old, ok := e.repo.Runner(previous); ok && strings.TrimSpace(old.Name) != "" {
				name = old.Name
			}
			msg = fmt.Sprintf("Executor machine %s is unavailable; switched to cloud executor %s and fetching code again", name, runner.Name)
		}
		e.event(c, nodeID, "execution.bound", msg)
	})
	bound, ok := e.repo.RunProgress(run.ID)
	if !ok {
		return run, errors.New("run not found")
	}
	// This host's sandbox is no longer the execution environment. Drain only
	// detaches it, and the idle sweep skips a run once it has a runner, so
	// the old container would stay up on sleep infinity.
	e.discardLocalSandbox(run.ID)
	return bound, nil
}

// A worker can resume interrupted runs before the builtin runner reconnects
// during a deploy. Presence alone does not mean the checkout was lost: retain
// the binding and give that runner the same grace period as an empty pool.
func (e *Engine) waitForBoundPoolRunner(ctx context.Context, run domain.Run, nodeID, name string) (domain.Run, error) {
	waitCtx, cancel := context.WithTimeout(ctx, poolBindWait)
	defer cancel()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	e.updateRun(run.ID, func(c *domain.Run) {
		e.event(c, nodeID, "execution.waiting", fmt.Sprintf("Executor machine %s is temporarily offline; waiting for the original machine so the existing workspace can continue, up to %d minutes", name, int(poolBindWait/time.Minute)))
	})
	for {
		if waitCtx.Err() != nil {
			if ctx.Err() != nil {
				return run, ctx.Err()
			}
			return run, fmt.Errorf("Executor machine %s did not come back online within %d minutes; the workspace and prior node code changes remain on that machine. Wait for it to recover and retry, or rerun from the start", name, int(poolBindWait/time.Minute))
		}
		if runner, ok := e.repo.Runner(run.ExecutionContext.ExecutionRunnerID); ok && runner.Status == domain.RunnerStatusOnline {
			e.updateRun(run.ID, func(c *domain.Run) {
				e.event(c, nodeID, "execution.resumed", fmt.Sprintf("Executor machine %s is back online; continuing with the original workspace", name))
			})
			current, ok := e.repo.RunProgress(run.ID)
			if !ok {
				return run, errors.New("run not found")
			}
			return current, nil
		}
		select {
		case <-waitCtx.Done():
		case <-ticker.C:
		}
	}
}
