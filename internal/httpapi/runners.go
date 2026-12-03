package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	stdsync "sync"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

// CLI Runner connection API (cli-connect.md).
//
// Runner-agent endpoints authenticate with their own credentials and are
// therefore exempt from user access auth: register uses the shared bootstrap
// token, everything else uses the runner's session token. Management
// endpoints (list runners, create/cancel tasks) stay behind user auth.
//
// Task reliability never depends on a live connection: the task table is the
// queue, the long poll is only a wakeup path, and WebSocket is the low-latency
// control path.
//
// Routing (gin registration, for server.go reference):
//
// Management plane (userAccessAuth protected):
//
//	g.GET("/api/runners", h.runners)
//	g.POST("/api/runners/register", h.runnerRegister)
//	g.POST("/api/runners/deregister", h.runnerDeregister)
//	g.POST("/api/runners/disconnect", h.runnerDisconnect)
//	g.POST("/api/runners/bind-codes", h.issueRunnerBindCode)
//	g.GET("/api/runners/default", h.runnerDefault)
//	g.DELETE("/api/runners/:id", h.runnerRemove)
//	g.PUT("/api/runners/default", h.runnerDefaultSet)
//	g.PUT("/api/runners/runtimes", h.runnerRuntimeStatus)
//	g.POST("/api/runners/runtimes", h.runnerRuntimeStatus)
//	g.GET("/api/runners/tasks", h.runnerTasksCollection)
//	g.POST("/api/runners/tasks", h.runnerTasksCollection)
//	g.POST("/api/runners/tasks/claim", h.runnerTaskClaim)
//	g.GET("/api/runners/tasks/:id", h.runnerTaskGet)
//	g.POST("/api/runners/tasks/:id/cancel", h.runnerTaskCancel)
//	g.GET("/api/runners/tasks/:id/events", h.runnerTaskEventsOut)
//	g.POST("/api/runners/tasks/:id/events", h.runnerTaskEventsIngest)
//	g.POST("/api/runners/tasks/:id/start", h.runnerTaskStart)
//	g.POST("/api/runners/tasks/:id/lease/renew", h.runnerTaskLeaseRenew)
//	g.POST("/api/runners/tasks/:id/complete", h.runnerTaskComplete)
//	g.GET("/api/runners/tasks/:id/control", h.runnerTaskControl)
//
// Machine side /runners/* (exempt from userAccessAuth, runner uses its own credentials):
//
//	g.GET("/runners/install.sh", serveBindCLIScript) (defined in server.go)
//	g.GET("/runners/agentflow-runner", serveRunnerBinary)
//	g.GET("/runners/health", h.health) (defined in server.go)
//	g.POST("/runners/register", h.runnerRegister)
//	g.POST("/runners/deregister", h.runnerDeregister)
//	g.POST("/runners/disconnect", h.runnerDisconnect)
//	g.POST("/runners/heartbeat", h.runnerHeartbeat)
//	g.POST("/runners/tasks/claim", h.runnerTaskClaim)
//	g.POST("/runners/tasks/:id/start", h.runnerTaskStart)
//	g.POST("/runners/tasks/:id/lease/renew", h.runnerTaskLeaseRenew)
//	g.POST("/runners/tasks/:id/events", h.runnerTaskEventsIngest)
//	g.POST("/runners/tasks/:id/complete", h.runnerTaskComplete)
//	g.GET("/runners/tasks/:id/control", h.runnerTaskControl)

const (
	runnerLongPollDefault    = 30 * time.Second
	runnerDBPollDefault      = time.Second
	runnerOfflineThreshold   = 90 * time.Second
	runnerTaskLeaseTTL       = 120 * time.Second
	runnerSweepInterval      = 15 * time.Second
	runnerSessionTokenPrefix = "afr_"
	runnerSessionTTL         = 30 * 24 * time.Hour
)

type runnersHandlers struct {
	*deps
	runnerWaiters   *runnerWaiterRegistry
	runnerControls  *runnerControlHub
	assistant       *assistantHandlers
	runnerBindMu    stdsync.Mutex
	runnerBindCodes map[string]runnerBindCode
}

// ---------- waiter registry ----------

// runnerWaiterRegistry wakes long-polling runners when a task may have become
// claimable. Notify is only "there might be work": the DB claim is still the
// single source of truth, so a lost or spurious wakeup is harmless.
type runnerWaiterRegistry struct {
	mu      stdsync.Mutex
	nextID  int64
	waiters map[int64]*runnerWaiter
}

type runnerWaiter struct {
	id        int64
	providers []string
	ch        chan struct{}
}

func newRunnerWaiterRegistry() *runnerWaiterRegistry {
	return &runnerWaiterRegistry{waiters: map[int64]*runnerWaiter{}}
}

func (r *runnerWaiterRegistry) register(providers []string) *runnerWaiter {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextID++
	w := &runnerWaiter{id: r.nextID, providers: providers, ch: make(chan struct{}, 1)}
	r.waiters[w.id] = w
	return w
}

func (r *runnerWaiterRegistry) unregister(w *runnerWaiter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.waiters, w.id)
}

func (r *runnerWaiterRegistry) notify(providers []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, w := range r.waiters {
		if !w.accepts(providers) {
			continue
		}
		select {
		case w.ch <- struct{}{}:
		default:
		}
	}
}

// accepts reports whether any of providers matches one the waiter is polling
// for, compared case-insensitively.
func (w *runnerWaiter) accepts(providers []string) bool {
	return slices.ContainsFunc(providers, func(p string) bool {
		return slices.ContainsFunc(w.providers, func(v string) bool { return strings.EqualFold(v, p) })
	})
}

// ---------- background sweeper ----------

// startRunnerSweeper recovers tasks whose lease expired (runner slept or
// crashed) and marks silent runners offline. Both thresholds follow the
// defaults recommended in cli-connect.md.
func (h *runnersHandlers) startRunnerSweeper() {
	go func() {
		ticker := time.NewTicker(runnerSweepInterval)
		defer ticker.Stop()
		for range ticker.C {
			now := time.Now().UTC()
			h.repo.MarkOfflineRunners(runnerOfflineThreshold, now)
			recovered, err := h.repo.ExpireRunnerTasks(now)
			if err != nil {
				continue
			}
			for _, task := range recovered {
				h.engine.NotifyRunnerTaskChanged(task.ID)
			}
		}
	}()
}

// ---------- authentication ----------

func runnerBootstrapToken() string {
	return strings.TrimSpace(os.Getenv("AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN"))
}

func constantTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// runnerFromSession resolves the Bearer session token issued at registration.
func (h *runnersHandlers) runnerFromSession(r *http.Request) (domain.Runner, bool) {
	raw, ok := bearerToken(r)
	if !ok || !strings.HasPrefix(raw, runnerSessionTokenPrefix) {
		return domain.Runner{}, false
	}
	sum := sha256.Sum256([]byte(raw))
	return h.repo.RunnerSessionByHash(hex.EncodeToString(sum[:]))
}

// runnerSessionAuth resolves the runner session for task-plane handlers and
// writes the 401 response when the credential is missing or invalid.
func (h *runnersHandlers) runnerSessionAuth(c *gin.Context) (domain.Runner, bool) {
	runner, ok := h.runnerFromSession(c.Request)
	if !ok {
		c.Header("WWW-Authenticate", `Bearer realm="AgentFlow Runner"`)
		c.JSON(http.StatusUnauthorized, map[string]string{"error": "invalid runner session"})
	}
	return runner, ok
}

func newRunnerSessionToken() (string, string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	plain := runnerSessionTokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(plain))
	return plain, hex.EncodeToString(sum[:]), nil
}

// ---------- management endpoints ----------

// Route: g.GET("/api/runners", h.runners)
func (h *runnersHandlers) runners(c *gin.Context) {
	projectID := strings.TrimSpace(c.Query("projectId"))
	mine := strings.TrimSpace(c.Query("mine")) == "1"
	user, signedIn := h.requestUser(c.Request, true)
	if !mine && projectID == "" && (!signedIn || h.isPlatformAdmin(c.Request)) {
		list := domain.PublicRunners(h.repo.Runners())
		if !signedIn {
			for i := range list {
				list[i].SharedProjectIDs = nil
				list[i].LoginModels = nil
			}
		}
		c.JSON(http.StatusOK, list)
		return
	}
	if !signedIn {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Please log in first to view the execution machine"})
		return
	}
	if mine {
		projectID = ""
	}
	list := h.repo.RunnersForUser(user.ID, projectID)
	var loads map[string]domain.RunnerLoad
	if mine || projectID != "" {
		ids := make([]string, 0, len(list))
		for _, runner := range list {
			ids = append(ids, runner.ID)
		}
		var err error
		loads, err = h.repo.RunnerLoadSnapshots(ids)
		if err != nil {
			respond(c, err)
			return
		}
	}
	for i := range list {
		list[i].Runner = runnerViewForUser(list[i].Runner, user.ID)
		if load, ok := loads[list[i].ID]; ok {
			list[i].Load = &load
		}
	}
	c.JSON(http.StatusOK, list)
}

func runnerViewForUser(runner domain.Runner, userID int64) domain.Runner {
	runner = domain.PublicRunner(runner)
	if userID > 0 && runner.OwnerUserID == userID {
		for provider, models := range runner.LoginModels {
			runner.LoginModels[provider] = runnerLoginModelsWithEfforts(provider, models)
		}
		return runner
	}
	runner.SharedProjectIDs = nil
	runner.LoginModels = nil
	runner.Labels = nil
	for i := range runner.Runtimes {
		runner.Runtimes[i].BinaryPath = ""
		runner.Runtimes[i].AuthMode = domain.RuntimeAuthPersonal
	}
	return runner
}

// runnerDefault returns the user's default execution machine.
// Route: g.GET("/api/runners/default", h.runnerDefault)
func (h *runnersHandlers) runnerDefault(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(http.StatusUnauthorized, map[string]string{"error": "Please log in first to manage the execution machine"})
		return
	}
	projectID := strings.TrimSpace(c.Query("projectId"))
	var defaults repo.RunnerDefaults
	if c.Query("conversation") == "1" {
		defaults = h.repo.ResolveConversationRunnerDefaults(user.ID, projectID)
	} else {
		defaults = h.repo.ResolveRunnerDefaults(user.ID, projectID)
	}
	runner := defaults.Runner
	platform, err := h.platformRunnerStatus(c.Request.Context(), projectID, h.isPlatformAdmin(c.Request))
	if err != nil {
		respond(c, err)
		return
	}
	result := map[string]any{
		"runnerId":       runner.ID,
		"runner":         runnerViewForUser(runner, user.ID),
		"online":         runner.Status == domain.RunnerStatusOnline,
		"cloudPool":      gin.H{"configured": platform.CloudPool, "online": platform.CloudPoolOnline},
		"platformRunner": platform,
		// minRunnerVersion lets the runners page disable「Set as Default」with the
		// same rule PUT /api/runners/default enforces.
		"minRunnerVersion":                  domain.RunnerVersionDefaultSelection,
		"minPrivilegedSandboxRunnerVersion": domain.RunnerVersionPrivilegedSandbox,
	}
	if projectID != "" {
		result["personalRunnerId"] = defaults.PersonalRunnerID
		result["projectRunnerId"] = defaults.ProjectRunnerID
		result["projectRunnerMode"] = defaults.ProjectRunnerMode
	}
	c.JSON(http.StatusOK, result)
}

func (h *runnersHandlers) platformRunnerStatus(ctx context.Context, projectID string, canEdit bool) (domain.PlatformRunnerStatus, error) {
	loads, err := h.repo.LoadSnapshots(nil)
	if err != nil {
		return domain.PlatformRunnerStatus{}, err
	}
	allowed, err := h.repo.PlatformRunnerPrivilegedSandbox(ctx)
	if err != nil {
		return domain.PlatformRunnerStatus{}, err
	}
	load := loads[repo.PlatformAdmissionBucketKey]
	status := domain.PlatformRunnerStatus{
		Name: domain.PlatformRunnerName, Status: domain.RunnerStatusOffline,
		RunLimit: h.repo.PlatformRunnerRunLimit(), CanEditLimit: canEdit, Load: &load,
		AllowPrivilegedSandbox: allowed,
	}
	if h.engine != nil {
		status.CloudPool, status.CloudPoolOnline = h.engine.CloudPoolStatus()
		if h.engine.PlatformRunnerOnline(projectID) {
			status.Status = domain.RunnerStatusOnline
		}
	}
	return status, nil
}

// Routing: g.PUT("/api/runners/:id/shared-projects", h.runnerSharedProjectsSet)
func (h *runnersHandlers) runnerSharedProjectsSet(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Please log in first to manage the execution machine"})
		return
	}
	var input struct {
		ProjectIDs []string `json:"projectIds"`
	}
	if !decode(c, &input) {
		return
	}
	if input.ProjectIDs == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Please provide projectIds, an empty array means cancel sharing"})
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	if err := h.repo.SetRunnerSharedProjects(id, user.ID, input.ProjectIDs); err != nil {
		if errors.Is(err, repo.ErrRunnerProjectDenied) {
			c.JSON(http.StatusForbidden, gin.H{"error": "Can only be shared to projects that you have write access to"})
			return
		}
		runnerPreferenceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func runnerPreferenceError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, repo.ErrRunnerNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "The execution machine does not exist"})
	case errors.Is(err, repo.ErrRunnerShareForbidden), errors.Is(err, repo.ErrRunnerProjectDenied):
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
	}
}

// runnerRemove unbinds one of the caller's own offline machines, for a machine
// that is gone for good and can no longer deregister itself.
// Routing: g.DELETE("/api/runners/:id", h.runnerRemove)
func (h *runnersHandlers) runnerRemove(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(http.StatusUnauthorized, map[string]string{"error": "Please log in first to manage the execution machine"})
		return
	}
	runner, found := h.repo.Runner(strings.TrimSpace(c.Param("id")))
	if !found {
		c.JSON(http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if runner.OwnerUserID != user.ID {
		c.JSON(http.StatusForbidden, map[string]string{"error": "You can only remove the execution machine you are bound to."})
		return
	}
	if runner.Status == domain.RunnerStatusOnline {
		c.JSON(http.StatusConflict, map[string]string{"error": "The machine is online. Please execute the uninstall command on the machine first, or stop it and then remove it."})
		return
	}
	if err := h.repo.DeregisterRunner(runner.ID, time.Now().UTC()); err != nil && err != repo.ErrRunnerNotFound {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]bool{"ok": true})
}

// runnerRunLimitSet sets how many top-level LOOP runs one of the caller's own
// machines may hold at once. 0 sets unlimited mode.
// Routing: g.PUT("/api/runners/:id/run-limit", h.runnerRunLimitSet)
func (h *runnersHandlers) runnerRunLimitSet(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(http.StatusUnauthorized, map[string]string{"error": "Please log in first to manage the execution machine"})
		return
	}
	var input struct {
		RunLimit *int `json:"runLimit"`
	}
	if !decode(c, &input) {
		return
	}
	if input.RunLimit == nil || *input.RunLimit < 0 {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "runLimit needs to be a non-negative integer, 0 means no limit"})
		return
	}
	runner, found := h.repo.Runner(strings.TrimSpace(c.Param("id")))
	if !found {
		c.JSON(http.StatusNotFound, map[string]string{"error": "The execution machine does not exist"})
		return
	}
	if runner.OwnerUserID == 0 || runner.OwnerUserID != user.ID {
		c.JSON(http.StatusForbidden, map[string]string{"error": "You can only set up your own bound execution machine"})
		return
	}
	if err := h.repo.SetRunnerRunLimit(runner.ID, *input.RunLimit); err != nil {
		if err == repo.ErrRunnerNotFound {
			c.JSON(http.StatusNotFound, map[string]string{"error": "The execution machine does not exist"})
			return
		}
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if h.engine != nil && (*input.RunLimit == 0 || (runner.RunLimit > 0 && *input.RunLimit > runner.RunLimit)) {
		h.engine.PromoteQueuedRunsAsync()
	}
	runner, _ = h.repo.Runner(runner.ID)
	c.JSON(http.StatusOK, domain.PublicRunner(runner))
}

func (h *runnersHandlers) platformRunnerRunLimitSet(c *gin.Context) {
	if !h.platformAdminWrite(c) {
		return
	}
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(http.StatusForbidden, gin.H{"error": "Only platform administrators can perform this operation"})
		return
	}
	var input struct {
		RunLimit *int `json:"runLimit"`
	}
	if !decode(c, &input) {
		return
	}
	if input.RunLimit == nil || *input.RunLimit < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "runLimit needs to be a non-negative integer, 0 means no limit"})
		return
	}
	previous := h.repo.PlatformRunnerRunLimit()
	if err := h.repo.SetPlatformRunnerRunLimit(*input.RunLimit, user.ID); err != nil {
		respond(c, err)
		return
	}
	if h.engine != nil && (*input.RunLimit == 0 || (previous > 0 && *input.RunLimit > previous)) {
		h.engine.PromoteQueuedRunsAsync()
	}
	status, err := h.platformRunnerStatus(c.Request.Context(), strings.TrimSpace(c.Query("projectId")), true)
	if err != nil {
		respond(c, err)
		return
	}
	c.JSON(http.StatusOK, status)
}

// runnerDefaultSet selects the user's personal default or a project override.
// Routing: g.PUT("/api/runners/default", h.runnerDefaultSet)
func (h *runnersHandlers) runnerDefaultSet(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(http.StatusUnauthorized, map[string]string{"error": "Please log in first to manage the execution machine"})
		return
	}
	var input struct {
		RunnerID string `json:"runnerId"`
		Mode     string `json:"mode"`
	}
	if !decode(c, &input) {
		return
	}
	runnerID := strings.TrimSpace(input.RunnerID)
	projectID := strings.TrimSpace(c.Query("projectId"))
	mode := strings.TrimSpace(input.Mode)
	switch mode {
	case "", domain.RunnerSelectionModeAuto, domain.RunnerSelectionModePlatform:
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project execution mode"})
		return
	}
	if mode != "" {
		if projectID == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Only per-project configuration execution mode is supported"})
			return
		}
		if runnerID != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Only one option can be selected between execution mode and specified execution machine."})
			return
		}
	}
	if runnerID != "" {
		runner, found := h.repo.Runner(runnerID)
		if !found {
			c.JSON(http.StatusNotFound, map[string]string{"error": "The execution machine does not exist"})
			return
		}
		if projectID == "" && runner.OwnerUserID != user.ID {
			c.JSON(http.StatusForbidden, map[string]string{"error": "You can only choose the execution machine you are bound to."})
			return
		}
		if projectID != "" && !h.repo.CanUseRunner(runner, projectID, user.ID) {
			runnerPreferenceError(c, repo.ErrRunnerProjectDenied)
			return
		}
		if reason := runner.DefaultSelectionBlocker(); reason != "" {
			c.JSON(http.StatusConflict, map[string]string{"error": reason})
			return
		}
	}
	if projectID != "" {
		if err := h.repo.SetProjectRunnerPreference(user.ID, projectID, runnerID, mode); err != nil {
			runnerPreferenceError(c, err)
			return
		}
		message := "Has been set as your default execution machine for this project"
		switch {
		case mode == domain.RunnerSelectionModeAuto:
			message = "LOOP automatic allocation has been turned on for this project"
		case mode == domain.RunnerSelectionModePlatform:
			message = "This project has been set to use the platform execution machine"
		case runnerID == "":
			message = "The default execution machine for this project has been cleared"
		}
		defaults := h.repo.ResolveRunnerDefaults(user.ID, projectID)
		c.JSON(http.StatusOK, gin.H{"runnerId": defaults.Runner.ID, "projectRunnerMode": defaults.ProjectRunnerMode, "message": message})
		return
	}
	if err := h.repo.SetDefaultRunner(user.ID, runnerID, time.Now().UTC()); err != nil {
		if err == repo.ErrRunnerNotFound {
			c.JSON(http.StatusNotFound, map[string]string{"error": "The execution machine does not exist"})
			return
		}
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if runnerID == "" {
		c.JSON(http.StatusOK, gin.H{"runnerId": "", "projectRunnerMode": "", "message": "Switched back to cloud execution"})
	} else {
		c.JSON(http.StatusOK, gin.H{"runnerId": runnerID, "projectRunnerMode": "", "message": "It has been set as the default execution machine. Your tasks and sandbox will be executed on this machine."})
	}
}

// runnerRuntimeStatus updates per-provider runtime status/auth mode. The
// trailing sub-path of the legacy /api/runners/runtimes/... form was always
// ignored, so this is registered as a flat PUT|POST route.
// Routing: g.PUT("/api/runners/runtimes", h.runnerRuntimeStatus)
//
//	g.POST("/api/runners/runtimes", h.runnerRuntimeStatus)
func (h *runnersHandlers) runnerRuntimeStatus(c *gin.Context) {
	var input struct {
		RunnerID string `json:"runnerId"`
		Provider string `json:"provider"`
		Status   string `json:"status"`
		AuthMode string `json:"authMode"`
	}
	if !decode(c, &input) {
		return
	}
	input.RunnerID = strings.TrimSpace(input.RunnerID)
	input.Provider = strings.TrimSpace(input.Provider)
	input.Status = strings.TrimSpace(input.Status)
	input.AuthMode = strings.TrimSpace(input.AuthMode)
	if input.RunnerID == "" || input.Provider == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "runnerId and provider cannot be empty"})
		return
	}
	if input.Status == "" && input.AuthMode == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "status and authMode provide at least one"})
		return
	}
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(http.StatusUnauthorized, map[string]string{"error": "Please log in first to manage the execution machine"})
		return
	}
	runner, found := h.repo.Runner(input.RunnerID)
	if !found {
		c.JSON(http.StatusNotFound, map[string]string{"error": "The execution machine does not exist"})
		return
	}
	if runner.OwnerUserID != user.ID {
		c.JSON(http.StatusForbidden, map[string]string{"error": "You can only manage the execution machines you are bound to."})
		return
	}
	now := time.Now().UTC()
	if input.Status != "" {
		if err := h.repo.SetRunnerRuntimeStatus(input.RunnerID, input.Provider, input.Status, now); err != nil {
			if err == repo.ErrRunnerNotFound {
				c.JSON(http.StatusNotFound, map[string]string{"error": "The execution machine does not exist"})
				return
			}
			c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	if input.AuthMode != "" {
		if err := h.repo.SetRunnerRuntimeAuthMode(input.RunnerID, input.Provider, input.AuthMode, now); err != nil {
			if err == repo.ErrRunnerNotFound {
				c.JSON(http.StatusNotFound, map[string]string{"error": "The execution machine does not exist"})
				return
			}
			c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	runner, _ = h.repo.Runner(input.RunnerID)
	c.JSON(http.StatusOK, domain.PublicRunner(runner))
}

// runnerDisconnect marks a daemon offline without deleting its identity,
// session, or the user's default-runner selection. A normal service restart
// therefore reconnects with the existing session instead of needing a new
// one-time bind code. Explicit uninstall continues to use deregister.
// Routing: g.POST("/api/runners/disconnect", h.runnerDisconnect)
//
//	g.POST("/runners/disconnect", h.runnerDisconnect)
func (h *runnersHandlers) runnerDisconnect(c *gin.Context) {
	runner, ok := h.runnerSessionAuth(c)
	if !ok {
		return
	}
	if err := h.repo.MarkRunnerOffline(runner.ID, time.Now().UTC()); err != nil {
		if err == repo.ErrRunnerNotFound {
			c.JSON(http.StatusOK, map[string]bool{"ok": true})
			return
		}
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]bool{"ok": true})
}

// ---------- one-time bind codes ----------

// runnerBindCodeTTL keeps the copy-pasted onboarding command valid long
// enough to reach a terminal without leaving a standing credential behind.
const runnerBindCodeTTL = 10 * time.Minute

const runnerBindCodePrefix = "bind-"

type runnerBindCode struct {
	userID    int64
	expiresAt time.Time
}

// consumeRunnerBindCode resolves and burns a one-time bind code generated by
// the executor page. Burning on match keeps codes strictly single-use: a leaked
// command cannot be replayed, and the user simply refreshes the page for a
// new one.
func (h *runnersHandlers) consumeRunnerBindCode(code string) (int64, bool) {
	code = strings.TrimSpace(code)
	if !strings.HasPrefix(code, runnerBindCodePrefix) {
		return 0, false
	}
	h.runnerBindMu.Lock()
	defer h.runnerBindMu.Unlock()
	now := time.Now().UTC()
	entry, exists := h.runnerBindCodes[code]
	if !exists || !entry.expiresAt.After(now) {
		if exists {
			delete(h.runnerBindCodes, code)
		}
		return 0, false
	}
	delete(h.runnerBindCodes, code)
	return entry.userID, true
}

// newRunnerBindCode issues a one-time code that registers the machine under
// the requesting user. Called from the executor page; requires an interactive
// login so the machine's owner is unambiguous.
// Routing: g.POST("/api/runners/bind-codes", h.issueRunnerBindCode)
func (h *runnersHandlers) issueRunnerBindCode(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if !ok || user.ID <= 0 {
		c.JSON(http.StatusUnauthorized, map[string]string{"error": "Please log in first and then generate the access command"})
		return
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": "Failed to generate binding code"})
		return
	}
	code := runnerBindCodePrefix + base64.RawURLEncoding.EncodeToString(raw)
	now := time.Now().UTC()
	h.runnerBindMu.Lock()
	// Opportunistically drop expired codes so the map cannot grow unbounded.
	for key, entry := range h.runnerBindCodes {
		if !entry.expiresAt.After(now) {
			delete(h.runnerBindCodes, key)
		}
	}
	h.runnerBindCodes[code] = runnerBindCode{userID: user.ID, expiresAt: now.Add(runnerBindCodeTTL)}
	h.runnerBindMu.Unlock()
	c.JSON(http.StatusOK, map[string]any{"code": code, "expiresAt": now.Add(runnerBindCodeTTL)})
}

// ---------- registration ----------

// resolveRunnerRegistrant accepts, in order: a one-time bind code from the
// executor page (binds the machine to that user), the shared server bootstrap
// token, or a user personal token (afp_).
func (h *runnersHandlers) resolveRunnerRegistrant(r *http.Request) (ownerUserID int64, ok bool) {
	provided := strings.TrimSpace(r.Header.Get("X-Bootstrap-Token"))
	if provided == "" {
		if raw, bearerOK := bearerToken(r); bearerOK {
			provided = raw
		}
	}
	if provided == "" {
		return 0, false
	}
	if userID, matched := h.consumeRunnerBindCode(provided); matched {
		return userID, true
	}
	if bootstrap := runnerBootstrapToken(); bootstrap != "" && constantTimeEqual(provided, bootstrap) {
		return 0, true
	}
	if user, userOK := h.requestUser(r, true); userOK && user.ID > 0 {
		return user.ID, true
	}
	return 0, false
}

// runnerDeregister permanently removes an uninstalled machine. Ordinary
// daemon shutdown uses runnerDisconnect so service restarts retain identity.
// Routing: g.POST("/api/runners/deregister", h.runnerDeregister)
//
//	g.POST("/runners/deregister", h.runnerDeregister)
func (h *runnersHandlers) runnerDeregister(c *gin.Context) {
	runner, ok := h.runnerSessionAuth(c)
	if !ok {
		return
	}
	if err := h.repo.DeregisterRunner(runner.ID, time.Now().UTC()); err != nil {
		if err == repo.ErrRunnerNotFound {
			c.JSON(http.StatusOK, map[string]bool{"ok": true})
			return
		}
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]bool{"ok": true})
}

// Routing: g.POST("/api/runners/register", h.runnerRegister)
//
//	g.POST("/runners/register", h.runnerRegister)
func (h *runnersHandlers) runnerRegister(c *gin.Context) {
	provided := strings.TrimSpace(c.GetHeader("X-Bootstrap-Token"))
	if provided == "" {
		if raw, bearerOK := bearerToken(c.Request); bearerOK {
			provided = raw
		}
	}
	owner, authorized := h.resolveRunnerRegistrant(c.Request)
	if !authorized {
		// No credential at all and no shared bootstrap token configured:
		// registration is closed. A presented-but-invalid credential (for
		// example an expired or replayed bind code) is always 401 so the
		// machine-side message tells the user what to do next.
		if provided == "" && runnerBootstrapToken() == "" {
			c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "runner registration is disabled: set AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN on the server"})
			return
		}
		c.Header("WWW-Authenticate", `Bearer realm="AgentFlow Runner"`)
		if strings.HasPrefix(provided, runnerBindCodePrefix) {
			c.JSON(http.StatusUnauthorized, map[string]string{"error": "The binding code is invalid, used or expired: Please refresh the \"Personal → Executor\" page and copy the command again."})
			return
		}
		c.JSON(http.StatusUnauthorized, map[string]string{"error": "invalid bind token"})
		return
	}
	var input struct {
		RunnerID               string                 `json:"runnerId"`
		Name                   string                 `json:"name"`
		OS                     string                 `json:"os"`
		Arch                   string                 `json:"arch"`
		Version                string                 `json:"version"`
		Labels                 []string               `json:"labels"`
		MaxConcurrency         int                    `json:"maxConcurrency"`
		Runtimes               []domain.RunnerRuntime `json:"runtimes"`
		NativeSandboxAvailable bool                   `json:"nativeSandboxAvailable"`
		DockerAvailable        *bool                  `json:"dockerAvailable"`
		DockerVersion          string                 `json:"dockerVersion"`
		DockerReason           string                 `json:"dockerReason"`
	}
	if !decode(c, &input) {
		return
	}
	if input.MaxConcurrency < 1 {
		input.MaxConcurrency = 1
	}
	if input.MaxConcurrency > 32 {
		input.MaxConcurrency = 32
	}
	// Only the original binding may reuse an ID. Platform bootstrap
	// credentials can renew platform runners, whose owner is zero.
	now := time.Now().UTC()
	runner := domain.Runner{
		Name:                   strings.TrimSpace(input.Name),
		OS:                     strings.TrimSpace(input.OS),
		Arch:                   strings.TrimSpace(input.Arch),
		RunnerVersion:          strings.TrimSpace(input.Version),
		Labels:                 input.Labels,
		MaxConcurrency:         input.MaxConcurrency,
		Status:                 domain.RunnerStatusOnline,
		Runtimes:               normalizeRunnerRuntimes(input.Runtimes, nil),
		NativeSandboxAvailable: input.NativeSandboxAvailable,
		DockerAvailable:        input.DockerAvailable,
		DockerVersion:          strings.TrimSpace(input.DockerVersion),
		DockerReason:           strings.TrimSpace(input.DockerReason),
		OwnerUserID:            owner,
		LastSeenAt:             &now,
	}
	existing, found := h.repo.Runner(strings.TrimSpace(input.RunnerID))
	renew := found && existing.OwnerUserID == owner
	if renew {
		runner.ID = existing.ID
		runner.CreatedAt = existing.CreatedAt
		runner.Runtimes = normalizeRunnerRuntimes(input.Runtimes, existing.Runtimes)
	} else {
		runner.ID = "runner-" + randomID()
	}
	plain, hash, err := newRunnerSessionToken()
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": "Failed to generate session token"})
		return
	}
	expires := now.Add(runnerSessionTTL)
	runner.SessionTokenHash = hash
	runner.SessionExpiresAt = &expires
	if err := h.repo.RegisterRunner(runner, renew); err != nil {
		if errors.Is(err, repo.ErrRunnerNotFound) {
			c.JSON(http.StatusConflict, gin.H{"error": "runner registration changed; retry"})
			return
		}
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]any{
		"runnerId":          runner.ID,
		"sessionToken":      plain,
		"expiresAt":         expires,
		"heartbeatInterval": 30 * time.Second,
		"leaseTTL":          runnerTaskLeaseTTL,
	})
}

func normalizeRunnerRuntimes(reported, existing []domain.RunnerRuntime) []domain.RunnerRuntime {
	preferences := map[string]domain.RunnerRuntime{}
	for _, rt := range existing {
		preferences[strings.ToLower(strings.TrimSpace(rt.Provider))] = rt
	}
	out := append([]domain.RunnerRuntime(nil), reported...)
	for i := range out {
		previous := preferences[strings.ToLower(strings.TrimSpace(out[i].Provider))]
		if previous.Status == domain.RuntimeStatusDisabled {
			out[i].Status = domain.RuntimeStatusDisabled
		}
		if domain.IsAgentCLIKind(out[i].Provider) && !domain.SupportsRunnerLogin(out[i].Provider) {
			out[i].AuthMode = domain.RuntimeAuthPersonal
		} else if previous.AuthMode == domain.RuntimeAuthLocal || previous.AuthMode == domain.RuntimeAuthPersonal {
			out[i].AuthMode = previous.AuthMode
		} else if strings.EqualFold(out[i].Provider, "codebuddy") {
			out[i].AuthMode = domain.RuntimeAuthPersonal
		} else {
			out[i].AuthMode = domain.RuntimeAuthLocal
		}
	}
	return out
}

// ---------- heartbeat ----------

// Routing: g.POST("/api/runners/heartbeat", h.runnerHeartbeat)
//
//	g.POST("/runners/heartbeat", h.runnerHeartbeat)
func (h *runnersHandlers) runnerHeartbeat(c *gin.Context) {
	runner, ok := h.runnerSessionAuth(c)
	if !ok {
		return
	}
	var input struct {
		Status                 string                 `json:"status"`
		RunningTasks           int                    `json:"runningTasks"`
		Version                string                 `json:"version"`
		Runtimes               []domain.RunnerRuntime `json:"runtimes"`
		NativeSandboxAvailable bool                   `json:"nativeSandboxAvailable"`
		DockerAvailable        *bool                  `json:"dockerAvailable"`
		DockerVersion          string                 `json:"dockerVersion"`
		DockerReason           string                 `json:"dockerReason"`
	}
	if !decode(c, &input) {
		return
	}
	now := time.Now().UTC()
	expires := now.Add(runnerSessionTTL)
	if err := h.repo.RunnerHeartbeat(runner.ID, input.Runtimes, strings.TrimSpace(input.Version), repo.RunnerHeartbeatInventory{
		NativeSandboxAvailable: input.NativeSandboxAvailable,
		DockerAvailable:        input.DockerAvailable,
		DockerVersion:          input.DockerVersion,
		DockerReason:           input.DockerReason,
	}, now, expires); err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]any{"ok": true, "serverTime": now, "expiresAt": expires})
}

// ---------- task collection (management) ----------

// Route: g.GET("/api/runners/tasks", h.runnerTasksCollection)
//
//	g.POST("/api/runners/tasks", h.runnerTasksCollection)
func (h *runnersHandlers) runnerTasksCollection(c *gin.Context) {
	if !h.requireRunnerTaskAdmin(c) {
		return
	}
	switch c.Request.Method {
	case http.MethodGet:
		tasks := h.repo.RunnerTasks()
		for i := range tasks {
			tasks[i] = domain.PublicRunnerTask(tasks[i])
			if len(tasks[i].Prompt) > 512 {
				tasks[i].Prompt = tasks[i].Prompt[:512] + "..."
			}
		}
		c.JSON(http.StatusOK, tasks)
	case http.MethodPost:
		var input struct {
			Provider    string   `json:"provider"`
			Prompt      string   `json:"prompt"`
			Workspace   string   `json:"workspace"`
			RunnerID    string   `json:"runnerId"`
			Args        []string `json:"args"`
			MaxAttempts int      `json:"maxAttempts"`
		}
		if !decode(c, &input) {
			return
		}
		input.Provider = strings.TrimSpace(input.Provider)
		if input.Provider == "" {
			c.JSON(http.StatusBadRequest, map[string]string{"error": "provider cannot be empty"})
			return
		}
		if strings.TrimSpace(input.Prompt) == "" {
			c.JSON(http.StatusBadRequest, map[string]string{"error": "prompt cannot be empty"})
			return
		}
		if input.MaxAttempts < 1 {
			input.MaxAttempts = 1
		}
		if input.MaxAttempts > 5 {
			input.MaxAttempts = 5
		}
		task := domain.RunnerTask{
			ID:          "rt-" + randomID(),
			RunnerID:    strings.TrimSpace(input.RunnerID),
			Provider:    input.Provider,
			Prompt:      input.Prompt,
			Workspace:   strings.TrimSpace(input.Workspace),
			Args:        input.Args,
			Status:      domain.RunnerTaskQueued,
			MaxAttempts: input.MaxAttempts,
		}
		if err := h.repo.PutRunnerTask(task); err != nil {
			c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		// Re-read so the response carries the persisted timestamps.
		created, ok := h.repo.RunnerTask(task.ID)
		if !ok {
			created = task
		}
		// Wake any long-polling runner that can serve this provider.
		h.runnerWaiters.notify([]string{task.Provider})
		c.JSON(http.StatusCreated, created)
	}
}

// ---------- long-poll claim ----------

func runnerLongPollTimeout() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("AGENTFLOW_RUNNER_LONG_POLL_TIMEOUT")); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 && parsed <= 5*time.Minute {
			return parsed
		}
	}
	return runnerLongPollDefault
}

func runnerDBPollInterval() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("AGENTFLOW_RUNNER_DB_POLL_INTERVAL")); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 && parsed <= 30*time.Second {
			return parsed
		}
	}
	return runnerDBPollDefault
}

// Route: g.POST("/api/runners/tasks/claim", h.runnerTaskClaim)
//
//	g.POST("/runners/tasks/claim", h.runnerTaskClaim)
func (h *runnersHandlers) runnerTaskClaim(c *gin.Context) {
	runner, ok := h.runnerSessionAuth(c)
	if !ok {
		return
	}
	var input struct {
		AvailableRuntimes           []string `json:"availableRuntimes"`
		Capacity                    int      `json:"capacity"`
		Preflight                   bool     `json:"preflight"`
		NoWait                      bool     `json:"noWait"`
		SupportsGitSSHKnownHosts    bool     `json:"supportsGitSshKnownHosts"`
		SupportsDockerSandboxLimits bool     `json:"supportsDockerSandboxLimits"`
	}
	if !decode(c, &input) {
		return
	}
	if len(input.AvailableRuntimes) == 0 {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "availableRuntimes cannot be empty"})
		return
	}
	if input.Capacity <= 0 {
		input.Capacity = 1
	}
	claimOrSignal := func() (domain.RunnerTask, bool, error) {
		if input.Preflight {
			available, err := h.repo.RunnerTaskAvailable(runner.ID, input.AvailableRuntimes)
			return domain.RunnerTask{}, available, err
		}
		for {
			task, claimed, err := h.repo.ClaimRunnerTask(runner.ID, input.AvailableRuntimes, time.Now().UTC(), runnerTaskLeaseTTL)
			if err != nil || !claimed || task.Sandbox == nil {
				return task, claimed, err
			}
			profile := task.Sandbox.Profile
			switch {
			case profile.Privileged && c.GetHeader(domain.RunnerPrivilegedSandboxHeader) != "1":
				err = errors.New(domain.RunnerPrivilegedSandboxUpgradeMessage)
			case profile.HasResourceLimits() && !input.SupportsDockerSandboxLimits:
				err = errors.New(domain.RunnerDockerSandboxLimitsUpgradeMessage)
			case task.RunID != "" && task.Action == "":
				err = domain.ValidateFrozenSandbox(profile)
				if err == nil {
					task.ProjectCredentialEnv, err = h.runnerTaskProjectCredentialEnv(c.Request.Context(), task, runner)
				}
			}
			if err != nil {
				// Finish the task before sending an unusable sandbox to the runner.
				if finishErr := h.repo.CompleteRunnerTask(task.ID, runner.ID, domain.RunnerTaskFailed, nil, "", err.Error(), nil, nil, time.Now().UTC()); finishErr != nil {
					return domain.RunnerTask{}, false, finishErr
				}
				if ctxErr := c.Request.Context().Err(); ctxErr != nil {
					return domain.RunnerTask{}, false, ctxErr
				}
				continue
			}
			return task, true, nil
		}
	}
	respond := func(task domain.RunnerTask) {
		if input.Preflight {
			c.JSON(http.StatusOK, map[string]bool{"taskAvailable": true})
			return
		}
		if len(task.ProjectCredentialEnv) > 0 {
			c.Header("Cache-Control", "no-store")
		}
		if task.Invocation != nil && task.Invocation.GitSSHUserID > 0 && runner.SupportsGitSSH() && len(task.Invocation.GitSSHRemotes()) > 0 {
			task.Invocation.GitSSHKeys = h.repo.GitSSHKeysForRemotes(task.Invocation.GitSSHUserID, task.Invocation.GitSSHRemotes())
			if input.SupportsGitSSHKnownHosts {
				ctx := gitwork.WithSSHKnownHostsLookup(c.Request.Context(), h.repo.PlatformSSHKnownHosts)
				task.GitSSHKnownHosts = gitwork.SSHKnownHostsForKeys(ctx, task.Invocation.GitSSHKeys)
			}
			task.Invocation.GitSSHUserID = 0
			c.Header("Cache-Control", "no-store")
		}
		if task.Invocation != nil && task.Invocation.GitHTTPUserID > 0 && runner.SupportsGitHTTP() {
			credentials := h.repo.GitHTTPCredentialSecrets(c.Request.Context(), task.Invocation.GitHTTPUserID)
			task.Invocation.GitHTTPCredentials = runner.FilterGitHTTPCredentials(credentials)
			task.Invocation.GitHTTPUserID = 0
			c.Header("Cache-Control", "no-store")
		}
		c.JSON(http.StatusOK, map[string]any{"task": resolveRunnerTaskSandbox(task, runner.OS)})
	}
	deadline := time.Now().Add(runnerLongPollTimeout())
	for {
		if input.Capacity <= 0 {
			c.JSON(http.StatusNoContent, nil)
			return
		}
		task, claimed, err := claimOrSignal()
		if err != nil {
			c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if claimed {
			respond(task)
			return
		}
		if input.NoWait {
			c.Status(http.StatusNoContent)
			return
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			c.Status(http.StatusNoContent)
			return
		}
		// Register before the second claim. This closes the race where a task
		// is inserted after the first DB check but before the waiter exists.
		// In an all-in-one process the waiter is notified immediately. In the
		// production API/worker split, the worker writes the durable queue from
		// another process, so a bounded DB poll is also required.
		waiter := h.runnerWaiters.register(input.AvailableRuntimes)
		task, claimed, err = claimOrSignal()
		if err != nil {
			h.runnerWaiters.unregister(waiter)
			c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if claimed {
			h.runnerWaiters.unregister(waiter)
			respond(task)
			return
		}
		waitFor := runnerDBPollInterval()
		if remaining < waitFor {
			waitFor = remaining
		}
		wake := time.NewTimer(waitFor)
		select {
		case <-waiter.ch:
		case <-wake.C:
		case <-c.Request.Context().Done():
			h.runnerWaiters.unregister(waiter)
			wake.Stop()
			return
		}
		wake.Stop()
		h.runnerWaiters.unregister(waiter)
	}
}

// ---------- task item endpoints (session-authenticated) ----------
//
// The original runnerTaskItem dispatcher is split into independent handlers according to "{id}" / "{id}/{action}".
// The id is provided by the gin route parameter :id.

// runnerTaskGet returns one task by id.
// Route: g.GET("/api/runners/tasks/:id", h.runnerTaskGet)
func (h *runnersHandlers) runnerTaskGet(c *gin.Context) {
	runner, ok := h.runnerSessionAuth(c)
	if !ok {
		return
	}
	task, exists := h.repo.RunnerTask(c.Param("id"))
	if !exists || !runnerMaySeeTask(runner, task) {
		c.Status(http.StatusNotFound)
		return
	}
	c.JSON(http.StatusOK, domain.PublicRunnerTask(resolveRunnerTaskSandbox(task, runner.OS)))
}

// resolveRunnerTaskSandbox hands the runner a concrete sandbox driver: the
// native option becomes seatbelt or bwrap by the OS the runner reported, so
// runner builds that predate native keep working. A runner on an
// unsupported OS keeps native and reports the error when it opens the
// sandbox.
func resolveRunnerTaskSandbox(task domain.RunnerTask, runnerOS string) domain.RunnerTask {
	if task.Sandbox == nil {
		return task
	}
	driver, err := domain.ResolveSandboxDriver(task.Sandbox.Profile.Driver, runnerOS)
	if err != nil || driver == task.Sandbox.Profile.Driver {
		return task
	}
	spec := *task.Sandbox
	spec.Profile.Driver = driver
	task.Sandbox = &spec
	return task
}

// runnerMaySeeTask limits task reads to the runner it is targeted at or
// leased by. An untargeted, unleased task is visible to every runner because
// any of them may claim it.
func runnerMaySeeTask(runner domain.Runner, task domain.RunnerTask) bool {
	if task.LeaseOwner != "" {
		return task.LeaseOwner == runner.ID
	}
	return task.RunnerID == "" || task.RunnerID == runner.ID
}

// requireRunnerTaskAdmin guards raw task management (list/create/cancel):
// creating a task runs an arbitrary prompt on a user's machine, and the list
// exposes every project's prompts. Only platform admins may use it once
// authentication is enabled; the engine dispatches workflow tasks directly.
func (h *runnersHandlers) requireRunnerTaskAdmin(c *gin.Context) bool {
	if !authRequired() || h.isPlatformAdmin(c.Request) {
		return true
	}
	c.JSON(http.StatusForbidden, map[string]string{"error": "Only platform administrators can directly manage and execute machine tasks"})
	return false
}

// runnerTaskCancel is a management action: it authenticates the interactive
// user (userAccessAuth), not the runner session.
// Routing: g.POST("/api/runners/tasks/:id/cancel", h.runnerTaskCancel)
func (h *runnersHandlers) runnerTaskCancel(c *gin.Context) {
	if !h.requireRunnerTaskAdmin(c) {
		return
	}
	taskID := c.Param("id")
	if err := h.repo.CancelRunnerTask(taskID, time.Now().UTC()); err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	h.engine.NotifyRunnerTaskChanged(taskID)
	c.JSON(http.StatusOK, map[string]bool{"ok": true})
}

// runnerTaskEventsOut serves stored task events to management callers.
// Route: g.GET("/api/runners/tasks/:id/events", h.runnerTaskEventsOut)
func (h *runnersHandlers) runnerTaskEventsOut(c *gin.Context) {
	runner, ok := h.runnerSessionAuth(c)
	if !ok {
		return
	}
	task, exists := h.repo.RunnerTask(c.Param("id"))
	if !exists || !runnerMaySeeTask(runner, task) {
		c.Status(http.StatusNotFound)
		return
	}
	c.JSON(http.StatusOK, h.repo.RunnerTaskEvents(task.ID))
}

// runnerTaskStart acknowledges the runner picked up the leased task.
// Routing: g.POST("/api/runners/tasks/:id/start", h.runnerTaskStart)
//
//	g.POST("/runners/tasks/:id/start", h.runnerTaskStart)
func (h *runnersHandlers) runnerTaskStart(c *gin.Context) {
	runner, ok := h.runnerSessionAuth(c)
	if !ok {
		return
	}
	if err := h.repo.StartRunnerTask(c.Param("id"), runner.ID, time.Now().UTC()); err != nil {
		if err == repo.ErrRunnerTaskLeaseLost {
			c.JSON(http.StatusConflict, map[string]string{"error": "task lease lost"})
			return
		}
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]bool{"ok": true})
}

// runnerTaskLeaseRenew extends the lease and reports the desired state.
// Routing: g.POST("/api/runners/tasks/:id/lease/renew", h.runnerTaskLeaseRenew)
//
//	g.POST("/runners/tasks/:id/lease/renew", h.runnerTaskLeaseRenew)
func (h *runnersHandlers) runnerTaskLeaseRenew(c *gin.Context) {
	runner, ok := h.runnerSessionAuth(c)
	if !ok {
		return
	}
	desired, err := h.repo.RenewRunnerTaskLease(c.Param("id"), runner.ID, runnerTaskLeaseTTL, time.Now().UTC())
	if err != nil {
		if err == repo.ErrRunnerTaskLeaseLost {
			c.JSON(http.StatusConflict, map[string]string{"error": "task lease lost"})
			return
		}
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]any{"leaseUntil": time.Now().UTC().Add(runnerTaskLeaseTTL), "desiredState": desired})
}

// runnerTaskEventsIngest accepts batched task events from the lease owner.
// Routing: g.POST("/api/runners/tasks/:id/events", h.runnerTaskEventsIngest)
//
//	g.POST("/runners/tasks/:id/events", h.runnerTaskEventsIngest)
func (h *runnersHandlers) runnerTaskEventsIngest(c *gin.Context) {
	runner, ok := h.runnerSessionAuth(c)
	if !ok {
		return
	}
	taskID := c.Param("id")
	task, exists := h.repo.RunnerTask(taskID)
	if !exists {
		c.Status(http.StatusNotFound)
		return
	}
	// Events are accepted from the lease owner; retries after a lease loss
	// are idempotent through (task_id, seq) anyway.
	if task.LeaseOwner != runner.ID || (task.Status != domain.RunnerTaskLeased && task.Status != domain.RunnerTaskRunning) {
		c.JSON(http.StatusConflict, map[string]string{"error": "task lease lost"})
		return
	}
	var input struct {
		Events []domain.RunnerTaskEvent `json:"events"`
	}
	if !decode(c, &input) {
		return
	}
	if len(input.Events) == 0 {
		c.JSON(http.StatusOK, map[string]int{"accepted": 0})
		return
	}
	if len(input.Events) > 500 {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "The number of events in a single batch cannot exceed 500"})
		return
	}
	for i := range input.Events {
		if input.Events[i].Type == "" {
			input.Events[i].Type = "stdout"
		}
		if input.Events[i].Ts.IsZero() {
			input.Events[i].Ts = time.Now().UTC()
		}
	}
	accepted, err := h.repo.AppendRunnerTaskEvents(taskID, input.Events)
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]int{"accepted": accepted})
}

// runnerTaskComplete closes out a task with result and artifacts.
// Route: g.POST("/api/runners/tasks/:id/complete", h.runnerTaskComplete)
//
//	g.POST("/runners/tasks/:id/complete", h.runnerTaskComplete)
func (h *runnersHandlers) runnerTaskComplete(c *gin.Context) {
	runner, ok := h.runnerSessionAuth(c)
	if !ok {
		return
	}
	var input struct {
		Status    string                    `json:"status"`
		ExitCode  *int                      `json:"exitCode"`
		Result    string                    `json:"result"`
		Error     string                    `json:"error"`
		Artifacts map[string]string         `json:"artifacts"`
		Outputs   *domain.RunnerTaskOutputs `json:"outputs"`
	}
	// Legacy runners still post several inline files in one completion.
	if !decodeLimit(c, &input, 16<<20) {
		return
	}
	if input.Status == "" {
		input.Status = domain.RunnerTaskSuccess
	}
	if len(input.Artifacts) > 64 {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "Up to 64 product files can be reported at a time"})
		return
	}
	for name, content := range input.Artifacts {
		if len(content) > 1<<20 {
			c.JSON(http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("Product %s exceeds 1MB upload limit", name)})
			return
		}
	}
	if message := validateRunnerTaskOutputs(input.Outputs); message != "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": message})
		return
	}
	if input.Outputs != nil && (len(input.Outputs.FileBlobs) != 0 || len(input.Outputs.FileErrors) != 0) && !h.validateRunnerOutputTransfer(c, runner.ID, input.Outputs) {
		return
	}
	if err := h.repo.CompleteRunnerTask(c.Param("id"), runner.ID, input.Status, input.ExitCode, input.Result, input.Error, input.Artifacts, input.Outputs, time.Now().UTC()); err != nil {
		if err == repo.ErrRunnerTaskLeaseLost {
			c.JSON(http.StatusConflict, map[string]string{"error": "task lease lost"})
			return
		}
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	h.engine.NotifyRunnerTaskChanged(c.Param("id"))
	if task, ok := h.repo.RunnerTask(c.Param("id")); ok {
		h.engine.OnRunnerTaskCompleted(task)
	}
	c.JSON(http.StatusOK, map[string]bool{"ok": true})
}

// runnerTaskControl lets the runner poll the desired state while running.
// Route: g.GET("/api/runners/tasks/:id/control", h.runnerTaskControl)
//
//	g.GET("/runners/tasks/:id/control", h.runnerTaskControl)
func (h *runnersHandlers) runnerTaskControl(c *gin.Context) {
	runner, ok := h.runnerSessionAuth(c)
	if !ok {
		return
	}
	task, exists := h.repo.RunnerTaskControl(c.Param("id"))
	if !exists {
		c.Status(http.StatusNotFound)
		return
	}
	if task.LeaseOwner != runner.ID {
		c.JSON(http.StatusConflict, map[string]string{"error": "task lease lost"})
		return
	}
	c.JSON(http.StatusOK, map[string]any{
		"desiredState": task.DesiredState,
		"status":       task.Status,
		"leaseOwner":   task.LeaseOwner,
	})
}

// isRunnerAgentPath reports whether a path is a runner-agent endpoint that
// authenticates with bootstrap/session credentials instead of a user session.
// Used by userAccessAuth to skip the user-identity requirement. Method checks
// and session validation happen inside each handler, so an exempted path never
// exposes data without its own credential.
// validateRunnerTaskOutputs applies the per-file limits of legacy artifact
// uploads to reported outputs and rejects paths outside the task workspace.
func validateRunnerTaskOutputs(outputs *domain.RunnerTaskOutputs) string {
	if outputs == nil {
		return ""
	}
	if len(outputs.Files) > 64 {
		return "Up to 64 product files can be reported at a time"
	}
	if len(outputs.Patches) > 64 {
		return "Up to 64 repository change lists can be reported at a time"
	}
	for path, content := range outputs.Files {
		if !domain.SafeWorkspaceRelPath(path) {
			return fmt.Sprintf("Product path %q is illegal", path)
		}
		if len(content) > domain.MaxInlineRunnerArtifactBytes {
			return fmt.Sprintf("Old version of industry product %s exceeds 1 MiB upload limit", path)
		}
	}
	for path, message := range outputs.FileErrors {
		if !domain.SafeWorkspaceRelPath(path) || len(message) > 2048 {
			return "Invalid product error report"
		}
	}
	for _, path := range outputs.TooLarge {
		if !domain.SafeWorkspaceRelPath(path) {
			return fmt.Sprintf("Product path %q is illegal", path)
		}
	}
	for dir, patch := range outputs.Patches {
		if dir != "" && !domain.SafeWorkspaceRelPath(dir) {
			return fmt.Sprintf("Repository directory %q is illegal", dir)
		}
		if len(patch) > 1<<20 {
			return fmt.Sprintf("Changelist for repository %s exceeds 1MB", dir)
		}
	}
	if len(outputs.Recovered) > 64 {
		return "A maximum of 64 recovery records can be reported at a time"
	}
	return ""
}

func isRunnerAgentPath(path string) bool {
	if strings.HasPrefix(path, "/runners/") {
		return true
	}
	if !strings.HasPrefix(path, "/api/runners/") {
		return false
	}
	rest := strings.Trim(strings.TrimPrefix(path, "/api/runners/"), "/")
	switch rest {
	case "register", "deregister", "disconnect", "heartbeat", "tasks/claim":
		return true
	}
	// tasks/{id} and tasks/{id}/{action}: only the runner-agent actions are
	// exempt; task creation (POST /api/runners/tasks) and cancel stay behind
	// user auth.
	if after, ok := strings.CutPrefix(rest, "tasks/"); ok && after != "" {
		parts := strings.Split(after, "/")
		if len(parts) == 1 {
			return true
		}
		switch strings.Join(parts[1:], "/") {
		case "start", "lease/renew", "events", "complete", "control", "input-file", "output-file":
			return true
		}
	}
	return false
}

// runnerPreviewContent accepts a runner's compressed preview upload. The
// upload token comes from the task payload; the runner session identifies the
// uploader.
func (h *runnersHandlers) runnerPreviewContent(c *gin.Context) {
	runner, ok := h.runnerSessionAuth(c)
	if !ok {
		return
	}
	svc := h.engine.Preview()
	if svc == nil {
		c.JSON(http.StatusNotFound, map[string]string{"error": "preview is not enabled"})
		return
	}
	token := strings.TrimSpace(c.GetHeader("X-Preview-Upload-Token"))
	if token == "" {
		c.JSON(http.StatusUnauthorized, map[string]string{"error": "preview upload token required"})
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, svc.Config().MaxCompressed+1)
	if err := svc.AcceptUpload(c.Request.Context(), c.Param("previewId"), runner.ID, token, c.Request.Body); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]bool{"ok": true})
}

func (h *runnersHandlers) runnerPreviewComplete(c *gin.Context) {
	if _, ok := h.runnerSessionAuth(c); !ok {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(c.Request.Body, 1<<20))
	c.JSON(http.StatusOK, map[string]bool{"ok": true})
}
