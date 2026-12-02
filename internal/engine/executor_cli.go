package engine

import (
	"slices"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// Sources reported on executor / assistant CLI catalogs. Keep these stable:
// the agent wizard and chat pickers key off "runner" for the on-machine label.
const (
	CLISourcePersonal = "personal"
	CLISourcePlatform = "platform"
	CLISourceRunner   = "runner"
)

// ExecutorCLIStatus is the shared picker answer for one CLI kind: whether
// (user, project) can select it, where that availability comes from, and
// which usable online runners report a satisfiable login for it.
type ExecutorCLIStatus struct {
	Configured  bool     `json:"configured"`
	Source      string   `json:"source,omitempty"`
	Runners     int      `json:"runners,omitempty"`
	RunnerNames []string `json:"runnerNames,omitempty"`
}

// ExecutorCLIStatuses reports configured status for every built-in CLI kind
// the pickers list. A kind is configured when the caller has a personal key,
// the platform sponsors CodeBuddy, or any usable online runner reports a
// satisfiable credential for it. Runner-login CLIs need authMode=local on a
// machine the user may use in the project (CanUseRunner / owned for personal
// SOPs); key-based CLIs keep the existing personal/shared key rules.
//
// The resolved default machine is always considered (union), so today's
// default-runner and personal-key cases stay configured. Secrets are never
// returned; only runner display names are included.
func ExecutorCLIStatuses(s *repo.Store, userID int64, projectID string) map[string]ExecutorCLIStatus {
	out := make(map[string]ExecutorCLIStatus)
	if s == nil || userID <= 0 {
		return out
	}
	user, ok := s.User(userID)
	if !ok {
		return out
	}
	sharedCodeBuddy := resolveCodeBuddyCredential(s, userID).Sponsored
	for _, ex := range repo.BuiltInExecutors() {
		status := ExecutorCLIStatus{}
		if user.HasExecutorCredential(ex.Kind) {
			status.Configured = true
			status.Source = CLISourcePersonal
		} else if ex.Kind == "codebuddy" && sharedCodeBuddy {
			status.Configured = true
			status.Source = CLISourcePlatform
		}
		out[ex.Kind] = status
	}

	seen := map[string]bool{}
	consider := func(runner domain.Runner) {
		if runner.ID == "" || seen[runner.ID] || runner.Status != domain.RunnerStatusOnline {
			return
		}
		seen[runner.ID] = true
		for kind, status := range out {
			if !runnerProvidesCLI(runner, userID, kind) {
				continue
			}
			name := strings.TrimSpace(runner.Name)
			if name == "" {
				name = runner.ID
			}
			if !slices.Contains(status.RunnerNames, name) {
				status.RunnerNames = append(status.RunnerNames, name)
			}
			status.Runners = len(status.RunnerNames)
			if !status.Configured {
				status.Configured = true
				status.Source = CLISourceRunner
			}
			out[kind] = status
		}
	}

	// Keep the resolved default in the union even when project "auto" leaves
	// Runner empty for new runs: pickers still honor a saved personal default
	// that CanUseRunner accepts.
	consider(s.ResolveRunnerDefaults(userID, projectID).Runner)
	for _, view := range s.RunnersForUser(userID, projectID) {
		if !s.CanUseRunner(view.Runner, projectID, userID) {
			continue
		}
		consider(view.Runner)
	}
	return out
}

// ExecutorCLIStatuses also unions online cloud-pool runners when the project
// is served by the pool and the user has no resolved default machine, matching
// ExecutorCredentials / selectSOPExecutionTarget.
func (e *Engine) ExecutorCLIStatuses(userID int64, projectID string) map[string]ExecutorCLIStatus {
	out := ExecutorCLIStatuses(e.repo, userID, projectID)
	if e == nil || e.repo == nil || userID <= 0 {
		return out
	}
	if e.repo.ResolveRunnerDefaults(userID, projectID).Runner.ID != "" {
		return out
	}
	e.mu.Lock()
	pool := e.cloudPool
	e.mu.Unlock()
	if !pool.serves(projectID) {
		return out
	}
	for _, runner := range e.eligiblePoolRunners(pool.Label) {
		if runner.Status != domain.RunnerStatusOnline {
			continue
		}
		for kind, status := range out {
			if !runnerProvidesCLI(runner, userID, kind) {
				continue
			}
			name := strings.TrimSpace(runner.Name)
			if name == "" {
				name = runner.ID
			}
			if !slices.Contains(status.RunnerNames, name) {
				status.RunnerNames = append(status.RunnerNames, name)
			}
			status.Runners = len(status.RunnerNames)
			if !status.Configured {
				status.Configured = true
				status.Source = CLISourceRunner
			}
			out[kind] = status
		}
	}
	return out
}

// runnerProvidesCLI reports whether an online runner can satisfy credentials
// for kind K for userID. Runner-login CLIs need local auth for that user;
// key-based CLIs are never opened by runner presence alone.
func runnerProvidesCLI(runner domain.Runner, userID int64, kind string) bool {
	if !runner.SupportsProvider(kind) || !domain.SupportsRunnerLogin(kind) {
		return false
	}
	return runner.RuntimeAuthModeForUser(kind, userID) == domain.RuntimeAuthLocal
}
