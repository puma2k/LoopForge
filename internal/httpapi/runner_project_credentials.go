package httpapi

import (
	"context"
	"fmt"
	"slices"

	"agentflow/internal/domain"
)

func (h *runnersHandlers) runnerTaskProjectCredentialEnv(ctx context.Context, task domain.RunnerTask, runner domain.Runner) (map[string]string, error) {
	if len(task.ProjectCredentialIDs) == 0 {
		return nil, nil
	}
	run, ok := h.repo.RunState(task.RunID)
	if !ok || !slices.Equal(task.ProjectCredentialIDs, run.WorkflowSnapshot.ProjectCredentialIDs) {
		return nil, fmt.Errorf("The project credential binding for the task has expired, please try again")
	}
	if task.LeaseOwner != runner.ID || task.RunnerID != runner.ID || run.ExecutionContext.ExecutionRunnerID != runner.ID {
		return nil, fmt.Errorf("The task execution machine is inconsistent with the running binding")
	}
	if !runner.SupportsProjectCredentials() {
		return nil, fmt.Errorf("The execution machine needs to be upgraded to %s to use project credentials", domain.RunnerVersionProjectCredentials)
	}
	return h.engine.ResolveRunProjectCredentialEnv(ctx, run)
}
