package engine

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
)

// needsPersonalKey reports CLIs whose platform execution only has the
// personal-key path. The deterministic demo executor and unknown kinds are not
// credential-gated and must keep starting.
func needsPersonalKey(kind string) bool {
	switch kind {
	case "codebuddy", "codex", "claude-code":
		return true
	}
	return domain.IsAgentCLIKind(kind)
}

// executorLabel prefers the human name of the built-in executor.
func executorLabel(req SOPExecutorRequirement) string {
	return cmp.Or(req.Name, req.Kind, "executor")
}

// preflightSOPExecution runs for a run that would execute on the platform
// (cloud mode). When an agent node's executor lacks a personal key for the
// responsible user it either moves the run to an online runner owned by that
// user that is logged in to the CLI, or fails the run before it is created.
// Cloud runs whose executors all have credentials are untouched.
func (e *Engine) preflightSOPExecution(ec *domain.TelemetryContext, wf domain.WorkflowDefinition) error {
	if e == nil || ec == nil || ec.ResponsibleUserID <= 0 || ec.ExecutionPinned ||
		ec.ParentRunID != "" || ec.WorkspaceRunID != "" ||
		ec.ExecutionRunnerID != "" || ec.ExecutionMode != domain.ExecutionModeCloud {
		return nil
	}
	_, requirements, err := e.planSOPExecutors(wf, *ec, true)
	if err != nil {
		return nil // invalid executors are reported by the existing start checks
	}
	var missing []SOPExecutorRequirement
	for _, req := range requirements {
		if needsPersonalKey(req.Kind) && !req.Configured {
			missing = append(missing, req)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	diagnoses := e.diagnoseOwnedRunners(*ec, wf, requirements)
	for _, d := range diagnoses {
		if d.usable {
			label := executorLabel(missing[0])
			reason := fmt.Sprintf("Auto-routed to machine %s: %s has no personal key on the platform but is logged in there", d.runner.Name, label)
			ec.ExecutionRunnerID = d.runner.ID
			ec.ExecutionMode = domain.ExecutionModeRunner
			ec.RunnerWorkspaceLayout = domain.RunnerWorkspaceLayoutShared
			ec.ExecutionTargetReason = reason
			return nil
		}
	}
	return executorUnavailableError(*ec, missing, diagnoses)
}

type ownedRunnerDiagnosis struct {
	runner domain.Runner
	usable bool
	why    string // empty when usable; why the CLI cannot run there otherwise
	close  bool   // the machine has the CLI logged in, only something else blocks it
}

// diagnoseOwnedRunners checks every machine owned by the responsible user,
// ordered project default, personal default, then the rest by name.
func (e *Engine) diagnoseOwnedRunners(ec domain.TelemetryContext, wf domain.WorkflowDefinition, requirements []SOPExecutorRequirement) []ownedRunnerDiagnosis {
	defaults := e.repo.ResolveRunnerDefaults(ec.ResponsibleUserID, ec.ProjectID)
	rank := func(r domain.Runner) int {
		switch r.ID {
		case defaults.ProjectRunnerID:
			return 0
		case defaults.PersonalRunnerID:
			return 1
		}
		return 2
	}
	var owned []domain.Runner
	for _, r := range e.repo.Runners() {
		if r.OwnerUserID == ec.ResponsibleUserID {
			owned = append(owned, r)
		}
	}
	slices.SortStableFunc(owned, func(a, b domain.Runner) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	out := make([]ownedRunnerDiagnosis, 0, len(owned))
	for _, r := range owned {
		out = append(out, e.diagnoseRunner(ec, wf, r, requirements))
	}
	return out
}

func (e *Engine) diagnoseRunner(ec domain.TelemetryContext, wf domain.WorkflowDefinition, r domain.Runner, requirements []SOPExecutorRequirement) ownedRunnerDiagnosis {
	d := ownedRunnerDiagnosis{runner: r}
	var problems []string
	loginProblems := 0
	for _, req := range requirements {
		if req.Kind == "" {
			continue
		}
		label := executorLabel(req)
		switch {
		case !domain.SupportsRunnerLogin(req.Kind):
			// Personal-key-only CLI: a runner cannot supply the key.
		case !r.SupportsProvider(req.Kind):
			problems = append(problems, label+" is not installed or is disabled")
			loginProblems++
		case r.RuntimeAuthModeForUser(req.Kind, ec.ResponsibleUserID) != domain.RuntimeAuthLocal:
			problems = append(problems, label+" uses a personal key, not the machine login")
			loginProblems++
		case !runnerProviderOnline(r, req.Kind):
			problems = append(problems, label+" is offline there")
			loginProblems++
		}
	}
	if loginProblems == 0 {
		var blockers []string
		if !e.repo.CanUseRunner(r, ec.ProjectID, ec.ResponsibleUserID) {
			blockers = append(blockers, "not shared with this project")
		}
		if r.Status != domain.RunnerStatusOnline {
			blockers = append(blockers, "offline")
		} else if b := r.DefaultSelectionBlocker(); b != "" {
			blockers = append(blockers, "runner version "+cmp.Or(strings.TrimSpace(r.RunnerVersion), "unknown")+" is too old")
		}
		if len(blockers) == 0 {
			// Every required executor must be configured when bound to this machine.
			bound := ec
			bound.ExecutionRunnerID, bound.ExecutionMode = r.ID, domain.ExecutionModeRunner
			if _, reqs, err := e.planSOPExecutors(wf, bound, true); err == nil {
				for _, req := range reqs {
					if req.Kind != "" && !req.Configured {
						problems = append(problems, executorLabel(req)+" has no credential on this machine")
					}
				}
			}
			if len(problems) == 0 {
				d.usable = true
				return d
			}
		} else {
			problems = append(problems, blockers...)
			d.close = true
		}
	}
	d.why = strings.Join(problems, "; ")
	return d
}

func runnerProviderOnline(r domain.Runner, kind string) bool {
	for _, rt := range r.Runtimes {
		if strings.EqualFold(rt.Provider, kind) {
			return rt.Status == domain.RuntimeStatusOnline
		}
	}
	return false
}

func executorUnavailableError(ec domain.TelemetryContext, missing []SOPExecutorRequirement, diagnoses []ownedRunnerDiagnosis) error {
	var names []string
	for _, m := range missing {
		names = append(names, executorLabel(m))
	}
	msg := fmt.Sprintf("%s needs a personal API key on the platform, but you have not saved one in personal settings.", strings.Join(names, ", "))
	var near []string
	for _, d := range diagnoses {
		if d.close {
			near = append(near, fmt.Sprintf("'%s' (%s)", d.runner.Name, d.why))
		}
	}
	if len(near) > 0 {
		msg += " Runner(s) that are close to usable: " + strings.Join(near, ", ") + ". Fix that, or set it as this project's default machine."
	} else {
		msg += " No online machine of yours has it logged in; save a key in personal settings or log the CLI in on a machine and share it with this project."
	}
	return apperr.New(apperr.Conflict, msg).
		With("code", "executor_unavailable").
		With("executors", names)
}

// CheckSOPExecutorAvailability lets dispatch paths reject a run that could only
// fail on the platform (no personal key, no usable logged-in machine) before a
// task is reserved or an issue changes state. It does not create a run.
func (e *Engine) CheckSOPExecutorAvailability(workflowID string, ec domain.TelemetryContext) error {
	wf, ok := e.repo.Workflow(workflowID)
	if !ok {
		return nil
	}
	wf, err := e.prepareWorkflowForRun(wf)
	if err != nil {
		return nil // start reports configuration errors itself
	}
	if e.selectSOPExecutionTarget(&ec, true) {
		return nil
	}
	return e.preflightSOPExecution(&ec, wf)
}
