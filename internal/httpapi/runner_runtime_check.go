package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

const runnerRuntimeTestTimeout = 30 * time.Second

func (h *runnersHandlers) runnerRuntimeTest(c *gin.Context) {
	current, authenticated := h.requestUser(c.Request, true)
	if !authenticated {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Please log in first before testing the execution machine"})
		return
	}
	var input struct {
		RunnerID string `json:"runnerId"`
		Provider string `json:"provider"`
	}
	if !decode(c, &input) {
		return
	}
	provider := strings.TrimSpace(input.Provider)
	if provider != assistantEngineCodeBuddy && !slices.Contains(assistantCLIEngines(), provider) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Unsupported CLI"})
		return
	}
	runner, found := h.repo.Runner(strings.TrimSpace(input.RunnerID))
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "The execution machine does not exist"})
		return
	}
	if runner.OwnerUserID != current.ID {
		c.JSON(http.StatusForbidden, gin.H{"error": "You can only test the execution machine you are bound to."})
		return
	}
	if runner.Status != domain.RunnerStatusOnline {
		c.JSON(http.StatusConflict, gin.H{"error": "The execution machine is offline, please start Runner and try again"})
		return
	}
	if !runner.SupportsCLISettings() {
		c.JSON(http.StatusConflict, gin.H{"error": fmt.Sprintf("The execution machine needs to be upgraded to %s to test CLI", domain.RunnerVersionCLISettings)})
		return
	}
	if !runner.SupportsProvider(provider) {
		c.JSON(http.StatusConflict, gin.H{"error": "The CLI is not installed or has been disabled"})
		return
	}
	user, found := h.repo.User(current.ID)
	if !found {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Please log in first before testing the execution machine"})
		return
	}
	runnerLogin := runnerUsesLocalLogin(runner, provider)
	if key, _ := assistantEngineCredential(user, provider); key == "" && !runnerLogin {
		c.JSON(http.StatusBadRequest, gin.H{"error": assistantEngineMissingKey(provider)})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), runnerRuntimeTestTimeout)
	defer cancel()
	if err := h.assistant.testRunnerCLI(ctx, runner.ID, provider, runnerLogin, user); err != nil {
		status, message := assistantGenerationFailure(ctx, err)
		if status == http.StatusGatewayTimeout {
			message = "CLI Test timed out, please check the connection between the execution machine and the model service"
		} else if strings.Contains(err.Error(), "The execution machine does not have CLI installed.") {
			message = "The execution machine does not have the CLI installed"
		} else if assistantFailureGeneric(classifyAssistantFailure(ctx, err).Code) {
			message = "CLI test failed, please check the CLI, authentication and model service configuration on the execution machine"
		}
		c.JSON(status, gin.H{"error": message})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
