package engine

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"math/rand"
	"slices"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

const autoAssignOfflineGrace = 2 * time.Minute

// A platform candidate can execute locally or on a pool runner. All of those
// backends share one admission bucket and enter the ranking as one machine.
type autoAssignCandidate struct {
	runner           domain.Runner
	shared           bool
	executorDefaults map[string]domain.AssistantDefaults
}

func (c autoAssignCandidate) bucket() string {
	if c.shared {
		return "runner:" + c.runner.ID
	}
	return repo.PlatformAdmissionBucketKey
}

func (c autoAssignCandidate) bind(ec domain.TelemetryContext) domain.TelemetryContext {
	ec.ExecutionPool = domain.ExecutionPoolProjectAuto
	ec.ExecutionRunnerID = c.runner.ID
	ec.ExecutionMode = domain.ExecutionModeCloud
	ec.RunnerWorkspaceLayout = ""
	if c.runner.ID != "" {
		ec.ExecutionMode = domain.ExecutionModeRunner
		ec.RunnerWorkspaceLayout = domain.RunnerWorkspaceLayoutShared
	}
	return ec
}

func (e *Engine) platformAutoCandidates(projectID string, includeOffline bool) []autoAssignCandidate {
	e.mu.Lock()
	pool := e.cloudPool
	e.mu.Unlock()
	serves := pool.serves(projectID)
	var candidates []autoAssignCandidate
	if serves {
		for _, runner := range e.repo.Runners() {
			if poolRunnerCapable(runner, pool.Label) && (includeOffline || runner.Status == domain.RunnerStatusOnline) {
				candidates = append(candidates, autoAssignCandidate{runner: runner})
			}
		}
		rand.Shuffle(len(candidates), func(i, j int) { candidates[i], candidates[j] = candidates[j], candidates[i] })
	}
	if e.localPlatformOnline() && !(pool.Required && serves) {
		candidates = append(candidates, autoAssignCandidate{})
	}
	return candidates
}

func (e *Engine) autoAssignCandidates(ec domain.TelemetryContext, includeOffline bool) []autoAssignCandidate {
	project, ok := e.repo.Project(ec.ProjectID)
	if !ok || project.ArchivedAt != nil || !project.HasWritableMember(ec.ResponsibleUserID) {
		return nil
	}
	candidates := e.platformAutoCandidates(ec.ProjectID, includeOffline)
	for _, view := range e.repo.RunnersForUser(ec.ResponsibleUserID, ec.ProjectID) {
		runner := view.Runner
		if !view.CanUseInProject {
			continue
		}
		if includeOffline {
			// Check the protocol version even when the last heartbeat is stale.
			runner.Status = domain.RunnerStatusOnline
		}
		if runner.DefaultSelectionBlocker() == "" {
			candidates = append(candidates, autoAssignCandidate{runner: view.Runner, shared: true})
		}
	}
	return candidates
}

func autoAssignRunnerCapabilities(runner domain.Runner, wf domain.WorkflowDefinition, ec domain.TelemetryContext, repositories []domain.RepositoryContext) error {
	if runner.ID == "" {
		return nil
	}
	if err := runnerRepositoryCapabilityError(runner, repositories); err != nil {
		return err
	}
	if len(wf.ProjectCredentialIDs) > 0 && !runner.SupportsProjectCredentials() {
		return fmt.Errorf("Upgrade the executor machine to use project credentials")
	}
	if (ec.SharedScheduleID != "" || ec.ScheduleJobID != "") &&
		!(runner.SupportsReportedOutputs() && runner.SupportsIntegrate()) &&
		slices.ContainsFunc(repositories, func(rc domain.RepositoryContext) bool { return strings.TrimSpace(rc.IntegrateBranch) != "" }) {
		return fmt.Errorf("Upgrade the executor machine to merge scheduled-task integration branches")
	}
	return nil
}

func (e *Engine) planAutoAssignCandidate(candidate *autoAssignCandidate, wf domain.WorkflowDefinition, ec domain.TelemetryContext, repositories []domain.RepositoryContext) error {
	if err := autoAssignRunnerCapabilities(candidate.runner, wf, ec, repositories); err != nil {
		return err
	}
	if ec.ResponsibleUserID > 0 {
		defaults, requirements, err := e.planSOPExecutors(wf, candidate.bind(ec), true)
		if err != nil {
			return err
		}
		for _, req := range requirements {
			if !req.Configured {
				return fmt.Errorf("Add usable executor credentials in personal settings (%s)", cmp.Or(req.Name, req.Kind, "LOOP default executor"))
			}
		}
		candidate.executorDefaults = defaults
	}
	return nil
}

func (e *Engine) candidateSupportsSandbox(c autoAssignCandidate, driver string) bool {
	if c.runner.ID == "" {
		if driver == domain.SandboxDriverDocker {
			return !e.executes() || runtime.DockerReady()
		}
		return e.executes() && runtime.NativeSandboxAvailable(driver)
	}
	// Repository and credential support were checked before native isolation.
	return driver == domain.SandboxDriverDocker || c.runner.SupportsNativeSandbox(driver)
}

func (e *Engine) prepareAutoAssign(ctx context.Context, wf domain.WorkflowDefinition, ec domain.TelemetryContext, repositories []domain.RepositoryContext, input string) ([]autoAssignCandidate, domain.SandboxProfile, string, error) {
	var profile domain.SandboxProfile
	if !wf.AutoSelectSandbox {
		var ok bool
		if profile, ok = e.repo.Sandbox(wf.SandboxProfileID); !ok {
			return nil, profile, "", fmt.Errorf("sandbox profile %q not found", wf.SandboxProfileID)
		}
	}
	var candidates []autoAssignCandidate
	var incompatible error
	for _, candidate := range e.autoAssignCandidates(ec, false) {
		if err := e.planAutoAssignCandidate(&candidate, wf, ec, repositories); err != nil {
			if incompatible == nil {
				incompatible = err
			}
			continue
		}
		candidates = append(candidates, candidate)
	}
	if len(candidates) == 0 {
		if incompatible != nil {
			return nil, profile, "", fmt.Errorf("No online executor machine can run this LOOP: %w", incompatible)
		}
		return nil, profile, "", fmt.Errorf("Project has no available online executor machine; start a platform executor or share an online machine")
	}
	if err := e.assignSOPWorkBranches(ctx, ec, repositories, input, time.Now().UTC(), candidates); err != nil {
		return nil, profile, "", err
	}
	// Repository naming can add a strict branch creation requirement.
	var branchIncompatible error
	candidates = slices.DeleteFunc(candidates, func(candidate autoAssignCandidate) bool {
		if err := autoAssignRunnerCapabilities(candidate.runner, wf, ec, repositories); err != nil {
			branchIncompatible = err
			return true
		}
		return false
	})
	if len(candidates) == 0 {
		return nil, profile, "", fmt.Errorf("No online executor machine can run this LOOP: %w", branchIncompatible)
	}
	var selection string
	if wf.AutoSelectSandbox {
		// Use any compatible backend with a usable selector credential. Its
		// choice is frozen before machines are ranked or a slot is reserved.
		selectorEC := ec
		for _, c := range candidates {
			if candidateEC := c.bind(ec); e.sopExecutorAccess(candidateEC).defaults().Executor != "" {
				selectorEC = candidateEC
				break
			}
		}
		var err error
		profile, selection, err = e.selectSOPSandboxForTargets(ctx, wf, selectorEC, repositories, input, "", func(profile domain.SandboxProfile) bool {
			return slices.ContainsFunc(candidates, func(c autoAssignCandidate) bool { return e.candidateSupportsSandbox(c, profile.Driver) })
		}, nil)
		if err != nil {
			return nil, profile, "", err
		}
	}
	platformAdded := false
	compatible := candidates[:0]
	for _, candidate := range candidates {
		if (!candidate.shared && platformAdded) || !e.candidateSupportsSandbox(candidate, profile.Driver) {
			continue
		}
		compatible = append(compatible, candidate)
		platformAdded = platformAdded || !candidate.shared
	}
	if len(compatible) == 0 {
		return nil, profile, "", fmt.Errorf("No online executor supports sandbox %s (%s) for this LOOP; enable a compatible sandbox or executor", profile.ID, profile.Driver)
	}
	return compatible, profile, selection, nil
}

func rankAutoAssignCandidates(candidates []autoAssignCandidate, loads map[string]domain.RunnerLoad, platformLimit int) []autoAssignCandidate {
	available := make([]autoAssignCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		limit := platformLimit
		if candidate.shared {
			limit = candidate.runner.RunLimit
		}
		load := loads[candidate.bucket()]
		if limit == 0 || (load.OccupiedRuns < limit && load.QueuedRuns == 0) {
			available = append(available, candidate)
		}
	}
	rand.Shuffle(len(available), func(i, j int) { available[i], available[j] = available[j], available[i] })
	slices.SortStableFunc(available, func(a, b autoAssignCandidate) int {
		left, right := loads[a.bucket()], loads[b.bucket()]
		return cmp.Or(cmp.Compare(left.RunningRuns, right.RunningRuns), cmp.Compare(left.OccupiedRuns, right.OccupiedRuns))
	})
	return available
}

func (e *Engine) submitAutoAssignRun(run domain.Run, candidates []autoAssignCandidate) error {
	var sharedIDs []string
	for _, candidate := range candidates {
		if candidate.shared {
			sharedIDs = append(sharedIDs, candidate.runner.ID)
		}
	}
	loads, err := e.repo.LoadSnapshots(sharedIDs)
	if err != nil {
		return err
	}
	for _, candidate := range rankAutoAssignCandidates(candidates, loads, e.repo.PlatformRunnerRunLimit()) {
		bound := run
		bound.ExecutionContext = candidate.bind(run.ExecutionContext)
		bound.WorkflowSnapshot.ExecutorDefaults = candidate.executorDefaults
		if admitted, err := e.repo.TryAdmitRunOnCandidate(bound, candidate.bucket()); err != nil || admitted {
			return err
		}
	}
	run.Events = slices.DeleteFunc(run.Events, func(event domain.RunEvent) bool { return event.Type == "run.started" })
	return e.repo.EnqueueProjectAutoRun(run)
}

func (e *Engine) autoAssignPlan(run domain.Run, target string, runner *domain.Runner) (repo.AutoAssignPlan, bool) {
	wf, ec := run.WorkflowSnapshot, run.ExecutionContext
	if wf.SandboxSnapshot == nil {
		return repo.AutoAssignPlan{}, false
	}
	var candidates []autoAssignCandidate
	message := "Auto-assigned to" + domain.PlatformRunnerName
	if runner == nil {
		candidates = e.platformAutoCandidates(ec.ProjectID, false)
	} else if runner.DefaultSelectionBlocker() == "" && e.repo.CanUseRunner(*runner, ec.ProjectID, ec.ResponsibleUserID) {
		candidates = []autoAssignCandidate{{runner: *runner, shared: true}}
		message = "Auto-assigned to executor machine " + cmp.Or(runner.Name, runner.ID)
	}
	for _, candidate := range candidates {
		if candidate.bucket() == target && e.planAutoAssignCandidate(&candidate, wf, ec, run.RepositoryContexts()) == nil &&
			e.candidateSupportsSandbox(candidate, wf.SandboxSnapshot.Profile.Driver) {
			return repo.AutoAssignPlan{ExecutionContext: candidate.bind(ec), ExecutorDefaults: candidate.executorDefaults, EventMessage: message}, true
		}
	}
	return repo.AutoAssignPlan{}, false
}

func (e *Engine) checkAutoRunReachable(run domain.Run, now time.Time) string {
	wf, ec := run.WorkflowSnapshot, run.ExecutionContext
	if wf.SandboxSnapshot == nil {
		return "Auto-assign is missing the selected sandbox; restart the LOOP"
	}
	offline := false
	graceStart := run.QueueEnteredAt
	for _, candidate := range e.autoAssignCandidates(ec, true) {
		if e.planAutoAssignCandidate(&candidate, wf, ec, run.RepositoryContexts()) != nil ||
			!e.candidateSupportsSandbox(candidate, wf.SandboxSnapshot.Profile.Driver) {
			continue
		}
		if candidate.runner.ID == "" || candidate.runner.Status == domain.RunnerStatusOnline {
			return ""
		}
		offline = true
		if since := runnerOfflineSince(candidate.runner); since.After(graceStart) {
			graceStart = since
		}
	}
	if offline {
		if now.Sub(graceStart) <= autoAssignOfflineGrace {
			return ""
		}
		return "Compatible project executor machines have been offline for more than 2 minutes; start an executor and retry"
	}
	return "Project has no compatible executor machine; check machine sharing, sandboxes, and executor credentials, then retry"
}

func runnerOfflineSince(runner domain.Runner) time.Time {
	// Offline transitions stamp UpdatedAt. Edits to an offline runner can
	// also advance it, conservatively extending the grace period.
	if runner.LastSeenAt != nil && runner.LastSeenAt.After(runner.UpdatedAt) {
		return *runner.LastSeenAt
	}
	return runner.UpdatedAt
}

func (e *Engine) validateAutoAssignBinding(run domain.Run) error {
	id := run.ExecutionContext.ExecutionRunnerID
	if id == "" {
		if run.ExecutionContext.ExecutionMode == domain.ExecutionModeCloud {
			return nil
		}
		return fmt.Errorf("LOOP is waiting for an executor machine to be auto-assigned")
	}
	runner, ok := e.repo.Runner(id)
	if !ok || runner.Status != domain.RunnerStatusOnline {
		return fmt.Errorf("Cannot reconnect to the original execution environment: executor machine %s is temporarily unavailable", id)
	}
	if run.ConcurrencyExempt {
		if !e.repo.CanUseRunner(runner, run.ExecutionContext.ProjectID, run.ExecutionContext.ResponsibleUserID) {
			return repo.ErrRunnerProjectDenied
		}
	} else if runner.OwnerUserID != 0 {
		return fmt.Errorf("Original executor machine %s left the platform executor pool", id)
	}
	return nil
}

func (e *Engine) autoAssignEvaluator() *repo.AutoAssignEvaluator {
	return &repo.AutoAssignEvaluator{
		EvaluateAutoRun:       e.autoAssignPlan,
		CheckAutoRunReachable: e.checkAutoRunReachable,
		OnAutoRunFailed:       e.publish,
	}
}

func (e *Engine) promoteQueuedRuns() {
	promoted, err := e.repo.PromoteQueuedRunsWithAuto(e.autoAssignEvaluator())
	if err != nil {
		log.Printf("promote queued runs: %v", err)
	}
	for _, id := range promoted {
		e.publish(id)
	}
}
