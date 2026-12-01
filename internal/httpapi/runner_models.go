package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"

	"github.com/gin-gonic/gin"
)

func (h *runnersHandlers) probeRunnerModels(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	runner, ok := h.runnerModelOwner(c)
	if !ok {
		return
	}
	var req struct {
		Provider string `json:"provider"`
		UseSaved bool   `json:"useSaved"`
	}
	if !decode(c, &req) {
		return
	}
	provider := strings.TrimSpace(req.Provider)
	if !runnerUsesLocalLogin(runner, provider) {
		c.JSON(http.StatusConflict, cliModelProbeResult{Error: "Please enable account login for this CLI first"})
		return
	}
	var saved []domain.CLIModel
	if req.UseSaved {
		saved = runner.LoginModels[provider]
		if provider == runtime.AgentCLIAntigravity {
			stored, _ := h.repo.User(runner.OwnerUserID)
			saved = assistantEngineCustomModels(stored, provider)
		}
	}
	status, result := runnerLoginModelCatalog(c.Request.Context(), h.runnerControls, runner, provider, saved)
	c.JSON(status, result)
}

func (h *runnersHandlers) runnerModelOwner(c *gin.Context) (domain.Runner, bool) {
	user, ok := h.requestUser(c.Request, true)
	if !ok || user.ID <= 0 {
		c.JSON(http.StatusUnauthorized, cliModelProbeResult{Error: "Please log in first and then manage the account model"})
		return domain.Runner{}, false
	}
	runner, found := h.repo.Runner(strings.TrimSpace(c.Param("id")))
	if !found {
		c.JSON(http.StatusNotFound, cliModelProbeResult{Error: "The execution machine does not exist"})
		return domain.Runner{}, false
	}
	if runner.OwnerUserID != user.ID {
		c.JSON(http.StatusForbidden, cliModelProbeResult{Error: "You can only manage the account model of the execution machine bound to you."})
		return domain.Runner{}, false
	}
	return runner, true
}

func runnerHasSeparateLoginModels(provider string) bool {
	return provider == assistantEngineCodex || provider == assistantEngineClaude
}

func (h *runnersHandlers) saveRunnerLoginModels(c *gin.Context) {
	runner, ok := h.runnerModelOwner(c)
	if !ok {
		return
	}
	var req struct {
		Provider string            `json:"provider"`
		Models   []domain.CLIModel `json:"models"`
	}
	if !decode(c, &req) {
		return
	}
	provider := strings.TrimSpace(req.Provider)
	if !runnerHasSeparateLoginModels(provider) || req.Models == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Please provide the account model directory of Codex or Claude Code"})
		return
	}
	if !runnerUsesLocalLogin(runner, provider) {
		c.JSON(http.StatusConflict, gin.H{"error": "Please enable account login for this CLI first"})
		return
	}
	if err := h.repo.SetRunnerLoginModels(runner.ID, runner.OwnerUserID, provider, req.Models); err != nil {
		if _, ok := apperr.As(err); ok {
			respond(c, err)
		} else if errors.Is(err, repo.ErrRunnerNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "The execution machine does not exist"})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save account model directory"})
		}
		return
	}
	runner, _ = h.repo.Runner(runner.ID)
	c.JSON(http.StatusOK, runnerViewForUser(runner, runner.OwnerUserID))
}

func runnerLoginModelCatalog(ctx context.Context, controls *runnerControlHub, runner domain.Runner, provider string, saved []domain.CLIModel) (int, cliModelProbeResult) {
	if models := runnerLoginModelsWithEfforts(provider, saved); len(models) > 0 {
		return http.StatusOK, cliModelProbeResult{Models: models, Source: "saved"}
	}
	if runner.Status != domain.RunnerStatusOnline || !runner.SupportsProvider(provider) || controls == nil {
		return http.StatusServiceUnavailable, cliModelProbeResult{Error: "The execution machine or selected CLI is currently unavailable"}
	}
	if !runner.SupportsCLISettings() {
		return http.StatusConflict, cliModelProbeResult{Error: fmt.Sprintf("Obtaining the account model requires Runner %s or above.", domain.RunnerVersionCLISettings)}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	response, err := controls.requestWorkspace(ctx, runner.ID, domain.RunnerWorkspaceRequest{
		Operation: domain.RunnerWorkspaceOperationLoginModels, ModelProvider: provider,
	})
	if err != nil {
		return http.StatusServiceUnavailable, cliModelProbeResult{Error: "Unable to connect to the execution machine, please try again later."}
	}
	if response.Error != "" {
		return http.StatusBadGateway, cliModelProbeResult{Error: response.Error}
	}
	var models []domain.CLIModel
	if err := json.Unmarshal(response.Payload, &models); err != nil {
		return http.StatusBadGateway, cliModelProbeResult{Error: "The execution machine returned an invalid model list"}
	}
	models = runnerLoginModelsWithEfforts(provider, models)
	if len(models) == 0 {
		return http.StatusOK, cliModelProbeResult{Error: "The account does not return available models. You can add models manually."}
	}
	return http.StatusOK, cliModelProbeResult{Models: models, Source: "runner"}
}

func runnerLoginModelsWithEfforts(provider string, models []domain.CLIModel) []domain.CLIModel {
	models = slices.DeleteFunc(slices.Clone(models), func(model domain.CLIModel) bool {
		return model.ID == assistantDefaultModel || model.ID == provider+":"+assistantDefaultModel || !assistantValidEngineModel(model.ID)
	})
	if provider == runtime.AgentCLIAntigravity {
		models = runtime.FoldAgyAccountModels(models)
	}
	for i, model := range models {
		levels := append([]string{}, assistantModelEffortsInCatalog(provider+":"+model.ID, models, true)...)
		if model.ReasoningEfforts != nil {
			models[i].ReasoningEfforts = &levels
		} else {
			models[i].DiscoveredReasoningEfforts = &levels
		}
	}
	return models
}
