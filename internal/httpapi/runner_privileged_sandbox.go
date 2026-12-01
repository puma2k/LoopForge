package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

func decodePrivilegedSandboxSetting(c *gin.Context) (bool, bool) {
	var input struct {
		Allowed *bool `json:"allowed"`
	}
	if !decode(c, &input) {
		return false, false
	}
	if input.Allowed == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "allowed needs to be a Boolean value"})
		return false, false
	}
	return *input.Allowed, true
}

func (h *runnersHandlers) platformRunnerPrivilegedSandboxSet(c *gin.Context) {
	if !h.platformAdminWrite(c) {
		return
	}
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(http.StatusForbidden, gin.H{"error": "Only platform administrators can perform this operation"})
		return
	}
	allowed, ok := decodePrivilegedSandboxSetting(c)
	if !ok {
		return
	}
	if err := h.repo.SetPlatformRunnerPrivilegedSandbox(c.Request.Context(), allowed, user.ID); err != nil {
		respond(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *runnersHandlers) runnerPrivilegedSandboxSet(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Please log in first to manage the execution machine"})
		return
	}
	if !requireWriteOrigin(c) {
		return
	}
	runner, found := h.repo.Runner(strings.TrimSpace(c.Param("id")))
	if !found {
		runnerPreferenceError(c, repo.ErrRunnerNotFound)
		return
	}
	if runner.OwnerUserID == 0 || runner.OwnerUserID != user.ID {
		c.JSON(http.StatusForbidden, gin.H{"error": "You can only set up your own bound execution machine"})
		return
	}
	if !runner.SupportsPrivilegedSandboxSettings() {
		c.JSON(http.StatusConflict, gin.H{"error": "Please upgrade Runner first before configuring the privileged Docker sandbox"})
		return
	}
	allowed, ok := decodePrivilegedSandboxSetting(c)
	if !ok {
		return
	}
	if err := h.repo.SetRunnerPrivilegedSandbox(c.Request.Context(), runner.ID, user.ID, allowed); err != nil {
		if errors.Is(err, repo.ErrRunnerNotFound) {
			runnerPreferenceError(c, err)
		} else {
			respond(c, err)
		}
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *runnersHandlers) runnerPrivilegedSandboxSetting(c *gin.Context) {
	runner, ok := h.runnerSessionAuth(c)
	if !ok {
		return
	}
	allowed, err := h.repo.RunnerPrivilegedSandbox(c.Request.Context(), runner)
	if err != nil {
		respond(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"allowed": allowed})
}
