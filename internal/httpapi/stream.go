package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	stdsync "sync"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/gitwork"
	"agentflow/internal/managedcli"
	"agentflow/internal/runtime"

	"github.com/gin-gonic/gin"
)

// streamHandlers holds SSE streaming endpoints with clarify session state (unregistration,
// Serial lock per repository). The issues field is clarified by the injected pointer.
type streamHandlers struct {
	*deps
	clarifyMu       stdsync.Mutex
	clarifyCancels  map[string]context.CancelFunc
	clarifyRepoMu   stdsync.Mutex
	clarifyRepoLock map[string]*stdsync.Mutex
	jobs            *clarifyHub
	clarifyRun      clarifyExecFunc
	// predecessor closes when the process this one took over from exits.
	predecessor <-chan struct{}
}

func (h *streamHandlers) streamRun(c *gin.Context) {
	runID := c.Param("id")
	w := c.Writer
	r := c.Request
	updates, cancel, err := h.engine.Subscribe(runID)
	if err != nil {
		c.JSON(404, map[string]string{"error": err.Error()})
		return
	}
	defer cancel()
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache, no-transform")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	after, _ := strconv.ParseInt(c.Query("after"), 10, 64)
	logsAfter, _ := strconv.ParseInt(c.Query("logsAfter"), 10, 64)
	for {
		select {
		case <-r.Context().Done():
			return
		case run, open := <-updates:
			if !open {
				return
			}
			delta := make([]domain.TelemetryEvent, 0)
			logDelta := make([]domain.LogRecord, 0)
			for _, event := range run.Telemetry {
				if event.Sequence > after {
					delta = append(delta, slimTelemetryEvent(event))
				}
			}
			after = run.TelemetrySequence
			for _, record := range run.Logs {
				if record.Sequence > logsAfter {
					logDelta = append(logDelta, slimLogRecord(record))
				}
			}
			logsAfter = run.LogSequence
			if len(delta) > 80 {
				delta = delta[len(delta)-80:]
			}
			if len(logDelta) > 80 {
				logDelta = logDelta[len(logDelta)-80:]
			}
			run = withExecutionTarget(h.repo, publicLiveRun(run))
			raw, _ := json.Marshal(map[string]any{"run": run, "telemetryDelta": delta, "logDelta": logDelta})
			_, _ = fmt.Fprintf(w, "id: %d\nevent: run\ndata: %s\n\n", run.Revision, raw)
			c.Writer.Flush()
		case <-ping.C:
			_, _ = fmt.Fprint(w, ": heartbeat\n\n")
			c.Writer.Flush()
		}
	}
}

type chatClarifyRequest struct {
	ProjectID    string `json:"projectId"`
	RepositoryID string `json:"repositoryId"`
	// RepositoryIDs lists every repository the requirement touches
	// (multi-repository aware); the legacy single repositoryId stays as
	// fallback and mirrors the first entry.
	RepositoryIDs      []string          `json:"repositoryIds,omitempty"`
	BaseBranch         string            `json:"baseBranch,omitempty"`
	RepositoryBranches map[string]string `json:"repositoryBranches,omitempty"`
	Title              string            `json:"title"`
	Description        string            `json:"description"`
	Message            string            `json:"message"`
	Model              string            `json:"model,omitempty"`
	SessionID          string            `json:"sessionId,omitempty"`
	JobID              string            `json:"jobId,omitempty"`
	// ActorUserID runs the analysis as this account (model, Git and MCP
	// access) instead of the requirement's responsible person. Set only by
	// the server, for chat clarification.
	ActorUserID int64 `json:"-"`
	History     []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"history"`
}

func (h *streamHandlers) chatClarify(c *gin.Context) {
	var request chatClarifyRequest
	if !decode(c, &request) {
		return
	}
	if request.ProjectID == "" {
		c.JSON(400, map[string]string{"error": "projectId is required"})
		return
	}
	if _, ok := h.repo.Project(request.ProjectID); !ok {
		c.JSON(400, map[string]string{"error": "project not found"})
		return
	}
	seenRepos := map[string]bool{}
	var repoIDs []string
	for _, id := range append(append([]string(nil), request.RepositoryIDs...), request.RepositoryID) {
		id = strings.TrimSpace(id)
		if id == "" || seenRepos[id] {
			continue
		}
		seenRepos[id] = true
		repoIDs = append(repoIDs, id)
	}
	issue := domain.Issue{
		ProjectID:          request.ProjectID,
		RepositoryIDs:      repoIDs,
		BaseBranch:         request.BaseBranch,
		RepositoryBranches: request.RepositoryBranches,
		Title:              request.Title,
		Description:        request.Description,
	}
	if len(repoIDs) > 0 {
		// Keep the legacy primary alias while analyzing every selected repository.
		issue.RepositoryID = repoIDs[0]
	}
	if issue.BaseBranch != "" || issue.RepositoryBranches != nil {
		ids := issue.EffectiveRepositoryIDs()
		if len(ids) == 0 {
			if project, ok := h.repo.Project(issue.ProjectID); ok && project.DefaultRepositoryID != "" {
				ids = []string{project.DefaultRepositoryID}
			}
		}
		var repositories []domain.Repository
		for _, id := range ids {
			repository, ok := h.repo.Repository(id)
			if !ok || repository.ProjectID != issue.ProjectID {
				c.JSON(400, map[string]string{"error": "repository must belong to issue project"})
				return
			}
			repositories = append(repositories, repository)
		}
		if err := normalizeIssueRepositoryBranches(&issue, repositories); err != nil {
			c.JSON(400, map[string]string{"error": err.Error()})
			return
		}
	}
	if issue.Title == "" {
		issue.Title = request.Message
	}
	if issue.Description == "" {
		issue.Description = request.Message
	}
	hydrateClarifyIssueFromText(&issue, clarifyRequestTexts(request)...)
	h.runChatClarify(c, issue, request)
}

// statDir reports whether path exists and is a directory.
func statDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// resolveCodeBuddyBin locates the codebuddy executable. It first honors an
// explicit override (AGENTFLOW_CODEBUDDY_BIN), then the managed inventory.
// When CodeBuddy is not managed, it checks PATH and well-known install
// locations because the service PATH may omit the user's ~/.local/bin.
func resolveCodeBuddyBin() (string, error) {
	if override := strings.TrimSpace(os.Getenv("AGENTFLOW_CODEBUDDY_BIN")); override != "" {
		if fileExecutable(override) {
			return override, nil
		}
	}
	if root := strings.TrimSpace(os.Getenv("AGENTFLOW_MANAGED_CLI_ROOT")); root != "" {
		inventory, err := managedcli.ReadInventory(root)
		if err != nil {
			return "", fmt.Errorf("Failed to read hosted CodeBuddy manifest: %w", err)
		}
		if binary, ok := inventory.BinaryFor("codebuddy"); ok {
			return binary, nil
		}
		providers, err := managedcli.EnabledProviders()
		if err != nil {
			return "", fmt.Errorf("Failed to read managed CLI configuration: %w", err)
		}
		if slices.Contains(providers, "codebuddy") {
			return "", fmt.Errorf("Hosting CodeBuddy is not installed yet, please check the worker's CLI installation status")
		}
	}
	if p, err := exec.LookPath("codebuddy"); err == nil {
		return p, nil
	}
	home, _ := os.UserHomeDir()
	if strings.TrimSpace(home) == "" {
		home = "/root"
	}
	candidates := []string{filepath.Join(home, ".local", "bin", "codebuddy")}
	for _, dir := range assistantCLIGlobalDirs {
		candidates = append(candidates, filepath.Join(dir, "codebuddy"))
	}
	for _, c := range candidates {
		if fileExecutable(c) {
			return c, nil
		}
	}
	if path, ok := runtime.OnDemandCLIPath("codebuddy"); ok {
		return path, nil
	}
	return "", assistantCLIMissingError{engine: assistantEngineCodeBuddy, binary: "codebuddy"}
}

// fileExecutable reports whether path is a regular file with an executable bit.
func fileExecutable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode()&0o111 != 0
}

// clarifyRepoCacheRoot is the base directory holding per-repository checkouts
// used during requirement clarification.
func clarifyRepoCacheRoot() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		home = "/root"
	}
	return filepath.Join(home, ".agentflow", "clarify-cache")
}

// sanitizeDirName turns an arbitrary repository name into a safe single-path
// segment (letters, digits, dot, dash, underscore), falling back to the id.
func sanitizeDirName(name, fallback string) string {
	name = strings.TrimSpace(name)
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	if out == "" {
		return fallback
	}
	return out
}

// repoLock returns a per-repository mutex so concurrent clarifications of the
// same repository don't clone/fetch into the same directory simultaneously.
func (h *streamHandlers) repoLock(repoID string) *stdsync.Mutex {
	h.clarifyRepoMu.Lock()
	defer h.clarifyRepoMu.Unlock()
	if h.clarifyRepoLock == nil {
		h.clarifyRepoLock = map[string]*stdsync.Mutex{}
	}
	mu, ok := h.clarifyRepoLock[repoID]
	if !ok {
		mu = &stdsync.Mutex{}
		h.clarifyRepoLock[repoID] = mu
	}
	return mu
}

// prepareClarifyRepo ensures a local checkout of repo exists under the clarify
// cache directory (named after the repository) and, when refresh is true,
// pulls it to the tip of the base branch. It degrades gracefully: on failure
// it reuses an existing (stale) checkout if present, otherwise reports the
// reason so the caller can fall back to /tmp.
var gitCLIColor = regexp.MustCompile(`\x1b\[[0-9;]*m|\[[0-9]{1,3}(?:;[0-9]{1,3})*m`)

func stripGitCLINoise(s string) string {
	return strings.Join(strings.Fields(gitCLIColor.ReplaceAllString(s, "")), " ")
}

// Returns (dir, analyzed, reason).
func (h *streamHandlers) prepareClarifyRepo(ctx context.Context, repo domain.Repository, baseBranch string, responsibleUserID int64, refresh bool) (string, bool, string) {
	dirName := sanitizeDirName(repo.Name, repo.ID)
	resolvedBranch := strings.TrimSpace(baseBranch)
	if resolvedBranch == "" {
		resolvedBranch = strings.TrimSpace(repo.DefaultBranch)
	}
	if resolvedBranch == "" {
		resolvedBranch = "master"
	}
	// Resolve the configured default before choosing a cache. Changing a
	// repository's main branch must not reuse its previous branch's checkout.
	cacheKey := repo.ID + "\x00" + resolvedBranch
	ssh := repo.Provider == domain.RepositoryProviderSSH
	if ssh {
		keys := h.repo.GitSSHKeysForRemotes(responsibleUserID, []string{repo.CloneURL})
		key := keys[repo.CloneURL]
		if key == "" {
			return "", false, gitwork.ErrSSHKeyRequired.Error()
		}
		ctx = gitwork.WithSSHKnownHostsLookup(ctx, h.repo.PlatformSSHKnownHosts)
		ctx = gitwork.WithSSHKeys(ctx, keys)
		// A private SSH checkout is never shared across users, changed
		// repository bindings, or a removed or replaced key.
		cacheKey += fmt.Sprintf("\x00%d\x00%s\x00%x", responsibleUserID, repo.CloneURL, sha256.Sum256([]byte(key)))
	}
	identity := sha256.Sum256([]byte(cacheKey))
	dirName += fmt.Sprintf("-%x", identity[:8])
	cacheDir := filepath.Join(clarifyRepoCacheRoot(), dirName)

	mu := h.repoLock(repo.ID)
	mu.Lock()
	defer mu.Unlock()

	hadCheckout := statDir(filepath.Join(cacheDir, ".git"))

	// Reuse an existing checkout without refreshing on later turns.
	if hadCheckout && !refresh && !ssh {
		return cacheDir, true, ""
	}

	credentials := engine.ResolveClarifyGitCredentials(h.repo, responsibleUserID)
	prepCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	if _, err := engine.PrepareClarifyWorkspaceAtBranch(prepCtx, cacheDir, repo, baseBranch, credentials); err != nil {
		if hadCheckout && baseBranch == "" && !ssh {
			// Degrade to the previous (possibly stale) checkout.
			return cacheDir, true, ""
		}
		return "", false, "Failed to pull the repository code:" + stripGitCLINoise(err.Error())
	}
	return cacheDir, true, ""
}

// clarifyRepositorySource keeps local source analysis credential-free while
// Git checkouts are cloned before selecting a branch. Never switch the user's
// original checkout to the configured main branch.
func clarifyRepositorySource(repository domain.Repository, selectedBaseBranch string) (domain.Repository, bool) {
	if repository.Provider == domain.RepositoryProviderSSH {
		return repository, false
	}
	localPath := strings.TrimSpace(repository.LocalPath)
	if localPath != "" && statDir(localPath) {
		if _, err := os.Stat(filepath.Join(localPath, ".git")); err == nil {
			repository.CloneURL = localPath
			return repository, false
		}
		if strings.TrimSpace(repository.CloneURL) == "" && strings.TrimSpace(selectedBaseBranch) == "" {
			// A plain source directory has no branches; preserve the local
			// snapshot mode only when there is no configured Git source.
			return repository, true
		}
	}
	return repository, false
}

func (h *streamHandlers) runChatClarify(c *gin.Context, issue domain.Issue, request chatClarifyRequest) {
	if _, err := normalizeFeatureModel(request.Model); err != nil {
		c.JSON(400, map[string]string{"error": err.Error()})
		return
	}
	if strings.TrimSpace(issue.ID) != "" {
		h.handleIssueClarify(c, issue, request)
		return
	}
	h.handleComposerClarify(c, issue, request)
}

// isBugStyleWorkItem reports whether the work item is a bug (Gongfeng issue)
// rather than a requirement; the clarification focus differs.
func isBugStyleWorkItem(issue domain.Issue) bool {
	return strings.EqualFold(issue.Source, "gongfeng") || strings.EqualFold(issue.Kind, "issue")
}

func clarifyAssistantRounds(history []struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}) int {
	n := 0
	for _, item := range history {
		if strings.EqualFold(strings.TrimSpace(item.Role), "assistant") {
			n++
		}
	}
	return n
}

// clarifyUser is the account a clarification analysis runs as.
func (h *streamHandlers) clarifyUser(issue domain.Issue, request chatClarifyRequest) (domain.User, error) {
	if request.ActorUserID == 0 {
		return h.repo.ResponsibleUser(issue)
	}
	user, ok := h.repo.User(request.ActorUserID)
	if !ok || user.ID == 0 {
		return domain.User{}, errors.New("The platform account that initiated the clarification is unavailable")
	}
	return user, nil
}

func (h *streamHandlers) executeClarify(ctx context.Context, issue domain.Issue, request chatClarifyRequest, emit func(event string, payload any)) (any, string, map[string]any, error) {
	if emit == nil {
		emit = func(string, any) {}
	}
	emit("thought", map[string]string{"kind": "status", "text": "Preparing for analysis…"})
	responsible, responsibleErr := h.clarifyUser(issue, request)
	if responsibleErr != nil {
		return nil, "", nil, responsibleErr
	}
	modelID, err := resolveFeatureModel(responsible, request.Model)
	if err != nil {
		return nil, "", nil, err
	}
	cli, model := assistantModelEngine(modelID)
	useCodeBuddy := cli == assistantEngineCodeBuddy
	var bin, invocationRoot string
	if useCodeBuddy {
		bin, err = resolveCodeBuddyBin()
	} else {
		invocationRoot, err = os.MkdirTemp("", "agentflow-clarify-")
	}
	if err != nil {
		return nil, "", nil, err
	}
	if invocationRoot != "" {
		defer os.RemoveAll(invocationRoot)
	}
	extras := clarifyRequestTexts(request)
	hydrateClarifyIssueFromText(&issue, extras...)
	workItemType := "requirement"
	focus := "What specifically needs to be changed for this requirement, to what extent, and how to check for acceptance"
	if isBugStyleWorkItem(issue) {
		workItemType = "Issue"
		focus = "Actual phenomenon, reproduction conditions, expected behavior and how to verify that it has been fixed"
	}
	modelCtx, cancelModel := context.WithCancel(ctx)
	defer cancelModel()
	if err := ensureClarifySessionDirs(responsible.ID); err != nil {
		return nil, "", nil, err
	}
	toolSession, toolFiles, err := h.openClarifyToolSession(modelCtx, responsible, issue, cancelModel)
	if err != nil {
		logAgentToolEvent("session-fallback", "mode=clarify", "err="+truncateRunes(err.Error(), 160))
		return nil, "", nil, err
	}
	defer toolSession.Close()
	defer toolFiles.Cleanup()
	intro := fmt.Sprintf("You are an R&D work item analyst clarifying an existing %s. This is multiple rounds of clarification: continue based on what has been asked and answered in the \"conversation\", and do not repeat questions that have already been asked.", workItemType)
	mcpStep := "2. If the available MCP tools are listed below: these tools must be used to read the external original order and its comments first; the document links in the text or comments must also be read simultaneously when the corresponding tools are available. Don't claim you can't see comments or documentation."
	if strings.TrimSpace(issue.ID) == "" {
		intro = "You are an R&D work item analyst clarifying a draft requirement that has not yet been ordered. This is multiple rounds of clarification: continue based on what has been asked and answered in the \"conversation\", and do not repeat questions that have already been asked."
		if issue.ExternalRef == nil {
			mcpStep = "2. If the available MCP tools are listed below: When external requirements, Issues or document links appear in the description or dialogue, the corresponding tool must be called first to read them, and the comments must be read simultaneously. If there is no link, don’t go to the list to find the original order. Don't claim you can't see comments or documentation."
		}
	}
	systemPrompt := clarifySystemPrompt(intro, mcpStep, focus)
	if !useCodeBuddy {
		systemPrompt = strings.Replace(systemPrompt, "Use Read/Grep/Glob to read the current working directory code", "Use clarify_list_files and clarify_read_file to read the available repository code for this round", 1)
	}
	var prompt strings.Builder
	prompt.WriteString(systemPrompt)
	prompt.WriteString("## Requirements\nTitle:")
	prompt.WriteString(issue.Title)
	prompt.WriteString("describe:")
	prompt.WriteString(issue.Description)
	if len(request.History) > 0 {
		prompt.WriteString("## Conversations (by time)")
		for _, h := range request.History {
			role := "user"
			if strings.EqualFold(h.Role, "assistant") {
				role = "analyst"
			}
			content := strings.TrimSpace(h.Content)
			if len(content) > 4000 {
				content = content[:4000] + "…"
			}
			prompt.WriteString(role)
			prompt.WriteString("：")
			prompt.WriteString(content)
			prompt.WriteString("\n")
		}
	} else if strings.TrimSpace(request.Message) != "" {
		prompt.WriteString("## Dialogue\nUser:")
		prompt.WriteString(request.Message)
		prompt.WriteString("\n")
	}
	prompt.WriteString(clarifyRoundBudgetHint(clarifyAssistantRounds(request.History)))
	prompt.WriteString("Please continue to clarify based on the above dialogue, only focusing on the \"## requirement\" itself, and call submit_clarification after completion.")
	workDir := ""
	repoInfo := map[string]any{"analyzed": false, "reason": "This Issue is not bound to the code repository"}
	// Resolve the analysis repository list: repositoryIds (multi-repository
	// aware) with the legacy single repositoryId / project default fallback.
	repoIDs := issue.RepositoryIDs
	if len(repoIDs) == 0 && issue.RepositoryID != "" {
		repoIDs = []string{issue.RepositoryID}
	}
	if len(repoIDs) == 0 {
		if project, ok := h.repo.Project(issue.ProjectID); ok && strings.TrimSpace(project.DefaultRepositoryID) != "" {
			repoIDs = []string{project.DefaultRepositoryID}
		}
	}
	if len(repoIDs) > 0 {
		emit("thought", map[string]string{"kind": "status", "text": "Checking out the code repository..."})
	}
	type repoAnalysis struct {
		id, name, dirName, dir, reason string
		analyzed                       bool
	}
	var analyses []repoAnalysis
	var codeBaselines []string
	for _, id := range repoIDs {
		repo, ok := h.repo.Repository(id)
		if !ok {
			analyses = append(analyses, repoAnalysis{id: id, reason: "Repository does not exist"})
			continue
		}
		baseBranch := issue.WorkBranchForRepository(id)
		repo, useLocalSnapshot := clarifyRepositorySource(repo, baseBranch)
		resolvedBranch := baseBranch
		if resolvedBranch == "" {
			resolvedBranch = strings.TrimSpace(repo.DefaultBranch)
		}
		if resolvedBranch != "" && !useLocalSnapshot {
			codeBaselines = append(codeBaselines, repo.Name+": "+resolvedBranch)
			fmt.Fprintf(&prompt, "## Code Baseline\nThis requirement is based on the %s branch of the repository %s to continue development. Please analyze the code based on this branch.", repo.Name, resolvedBranch)
		}
		switch {
		case useLocalSnapshot:
			analyses = append(analyses, repoAnalysis{id: repo.ID, name: repo.Name, dir: repo.LocalPath, analyzed: true})
		case strings.TrimSpace(repo.CloneURL) != "":
			emit("thought", map[string]string{"kind": "status", "text": "Checking out" + repo.Name + "…"})
			dir, analyzed, reason := h.prepareClarifyRepo(ctx, repo, baseBranch, responsible.ID, len(request.History) == 0)
			analyses = append(analyses, repoAnalysis{id: repo.ID, name: repo.Name, dir: dir, analyzed: analyzed, reason: reason})
		case repo.LocalPath != "":
			analyses = append(analyses, repoAnalysis{id: repo.ID, name: repo.Name, reason: "The local copy of the repository is inaccessible"})
		default:
			analyses = append(analyses, repoAnalysis{id: repo.ID, name: repo.Name, reason: "The repository does not have a local path or clone address configured"})
		}
	}
	var analyzedRepos []*repoAnalysis
	for i := range analyses {
		if analyses[i].analyzed && analyses[i].dir != "" {
			analyzedRepos = append(analyzedRepos, &analyses[i])
		}
	}
	if len(analyses) > 0 {
		first := analyses[0]
		if first.analyzed {
			repoInfo = map[string]any{"id": first.id, "name": first.name, "analyzed": true}
		} else {
			repoInfo = map[string]any{"id": first.id, "name": first.name, "analyzed": false, "reason": first.reason}
		}
	}
	homeDir := clarifyCLIHome(responsible.ID)
	sessionID := strings.TrimSpace(request.SessionID)
	if sessionID == "" {
		sessionID = strings.TrimSpace(issue.Clarification.SessionID)
	}
	// Other CLIs reconstruct each user turn from the supplied transcript.
	// Only retries within this request reuse their temporary native session.
	if !useCodeBuddy {
		sessionID = ""
	}
	resume := sessionID != ""
	if resume && !canResumeClarifySession(homeDir, sessionID, issue.Clarification.SessionUserID, responsible.ID) {
		emit("thought", map[string]string{"kind": "status", "text": "The analysis environment has changed, and we are reanalyzing it based on the existing answers..."})
		sessionID = ""
	}
	if sessionID == "" {
		sessionID = newAssistantSessionID()
		resume = false
	}
	wsKey := strings.TrimSpace(issue.ID)
	if wsKey == "" {
		wsKey = "draft-" + sessionID
	}
	if !useCodeBuddy {
		paths := make(map[string]string, len(analyzedRepos))
		for _, analysis := range analyzedRepos {
			analysis.dirName = domain.NormalizeRepositoryDirName(domain.RepositoryContext{Name: analysis.name, RepositoryID: analysis.id})
			name := analysis.dirName
			for i := 2; paths[name] != ""; i++ {
				name = fmt.Sprintf("%s-%d", analysis.dirName, i)
			}
			paths[name] = analysis.dir
			analysis.dirName = name
		}
		toolSession.mu.Lock()
		toolSession.clarifyRepos = paths
		toolSession.mu.Unlock()
	} else if len(analyzedRepos) == 1 {
		workDir = analyzedRepos[0].dir
	} else if len(analyzedRepos) > 1 {
		// Multi-repository clarify: copy every analyzed repository into a
		// durable workspace as a real directory. CodeBuddy Read/Grep/Glob do
		// not follow out-of-tree symlinks, so linking the cache is not enough.
		// Resetting leftover links never deletes the caches.
		ws, err := ensureClarifyWorkspace(responsible.ID, wsKey)
		if err != nil {
			workDir = homeDir
		} else {
			resetClarifyWorkspaceLinks(ws)
			usedNames := map[string]bool{}
			refreshMirrors := len(request.History) == 0
			for i := range analyzedRepos {
				a := analyzedRepos[i]
				a.dirName = domain.NormalizeRepositoryDirName(domain.RepositoryContext{Name: a.name, RepositoryID: a.id})
				for n := 2; usedNames[a.dirName]; n++ {
					a.dirName = fmt.Sprintf("%s-%d", a.dirName, n)
				}
				usedNames[a.dirName] = true
				dest := filepath.Join(ws, a.dirName)
				if err := materializeClarifyRepo(a.dir, dest, refreshMirrors); err != nil {
					a.analyzed = false
					a.reason = "Repository directory preparation failed"
					a.dirName = ""
				}
			}
			workDir = ws
		}
	}
	// If code cannot be fetched, never let the AI land in /tmp, read unrelated leftover files,
	// and pretend it analyzed the code:
	// 1) Switch to an isolated empty working directory so garbage cannot be read;
	// 2) Tell the prompt no code is available, forbid claiming code was read, and require the
	//    summary to note it was not based on code analysis.
	if len(analyzedRepos) == 0 {
		if useCodeBuddy {
			if dir, mkErr := ensureClarifyWorkspace(responsible.ID, wsKey+"-empty"); mkErr == nil {
				workDir = dir
			} else {
				workDir = homeDir
			}
		}
		reason, _ := repoInfo["reason"].(string)
		prompt.WriteString("## Important restrictions\nThe code repository could not be read this time (reason:" + reason + "). Do not call code reading tools, and do not assume or claim to have read any code; please only provide clarification based on the requirement description and conversation history, and indicate \"Not based on code analysis\" at the beginning of the summary.")
	}
	// Multi-repository analysis: every selected repository is checked out as a
	// real sibling directory in the analysis workspace; the prompt lists each
	// directory plus the repos that could not be prepared.
	if len(analyzedRepos) > 1 {
		var b strings.Builder
		b.WriteString("## Multi-repository analysis\nThe following repositories have been checked out for analysis:")
		for _, a := range analyzedRepos {
			if a.dirName != "" {
				if useCodeBuddy {
					fmt.Fprintf(&b, "- %s: Directory ./%s", a.name, a.dirName)
				} else {
					fmt.Fprintf(&b, "\n- %s: repository=%s", a.name, a.dirName)
				}
			}
		}
		b.WriteString("Only clarify the repositories that are actually to be modified by this requirement; the summary separately explains what each repository involved needs, and repositories that are not involved do not need to be expanded.")
		for _, a := range analyses {
			if a.analyzed && a.dirName != "" {
				continue
			}
			name := a.name
			if name == "" {
				name = a.id
			}
			fmt.Fprintf(&b, "- %s failed to be detected (reason: %s), please do not claim to have analyzed the repository code", name, a.reason)
		}
		prompt.WriteString(b.String())
	} else if len(analyzedRepos) == 1 && len(analyses) > 1 {
		a := analyzedRepos[0]
		prompt.WriteString(fmt.Sprintf("##Multiple repository scope\nThis requirement also involves other repositories, but only %s was successfully checked out (current working directory), and the rest failed to be analyzed. Please do not claim to have read their code. summary needs to explain what other repositories involved in this requirement need.", a.name))
	}
	if !useCodeBuddy && len(analyzedRepos) > 0 {
		prompt.WriteString("Use clarify_list_files to obtain the analyzable repository name and file, and then use clarify_read_file to read the relevant code.")
	}
	if mcpHint := h.clarifyMCPInstructionsFor(issue, responsible, len(request.History) > 0, extras...); mcpHint != "" {
		prompt.WriteString(mcpHint)
	}
	userMsg := prompt.String()
	clarifyID := fmt.Sprintf("clarify-%d", time.Now().UnixNano())
	var credentials runtime.RunCredentials
	if useCodeBuddy {
		credentials = runtime.RunCredentials{
			CodeBuddy:          runtime.CodeBuddyUserCredential(responsible),
			GitHTTPCredentials: h.repo.GitHTTPCredentialSecrets(ctx, responsible.ID),
		}
	}
	turnPrompt := userMsg
	if resume {
		turnPrompt = clarifyResumeTurnPrompt(issue.Title, request.Message, clarifyAssistantRounds(request.History))
		if len(codeBaselines) > 0 {
			turnPrompt += "The code benchmark for each repository this time is" + strings.Join(codeBaselines, "；") + ". Please reconfirm the code in the current working directory and do not follow the code conclusions of other branches."
		}
		if len(analyzedRepos) == 0 {
			reason, _ := repoInfo["reason"].(string)
			turnPrompt += "Failed to read the code repository this round (reason:" + reason + "). Do not use Read/Grep/Glob or claim to have analyzed the current code; please continue based only on requirements and existing answers, and indicate \"not based on code analysis\" at the beginning of the summary."
		}
	}
	sessionContext := userMsg
	h.rememberClarifySession(issue.ID, sessionID, responsible.ID)
	if repoInfo == nil {
		repoInfo = map[string]any{}
	}
	repoInfo["sessionId"] = sessionID
	emit("open", map[string]any{"repository": repoInfo, "model": modelID, "sessionId": sessionID})
	emit("thought", map[string]string{"kind": "status", "text": "Analyzing requirements…"})
	turnOpts := clarifyTurnOpts{Native: true, MCPConfig: toolFiles.MCPConfig, Settings: toolFiles.Settings}
	runTurn := func(prompt string, resume bool) (string, string, error) {
		if useCodeBuddy {
			_, raw, captured, err := h.runClarifyTurn(modelCtx, workDir, bin, model, prompt, clarifyID, sessionID, homeDir, resume, credentials, emit, turnOpts)
			return raw, captured, err
		}
		return runAssistantCLI(modelCtx, assistantCLIRequest{
			Prompt: prompt, SystemPrompt: systemPrompt, Model: modelID, UserID: responsible.ID,
			SessionRoot: invocationRoot, SessionID: sessionID, Resume: resume, Native: true, MCPConfig: toolFiles.MCPConfig,
		}, responsible, func(event assistantStreamEvent) {
			if event.Kind == "tool" && event.Tool != "" {
				emit("thought", map[string]string{"kind": "tool", "tool": event.Tool, "text": "Calling" + event.Tool})
			} else if event.Kind == "thinking" && event.Text != "" {
				emit("thought", map[string]string{"kind": "thinking", "text": redactAssistantSecrets(event.Text, responsible)})
			}
		})
	}
	jsonRetries := 0
	var recoveredParsed any
	var recoveredRaw string
	for {
		turnRaw, captured, err := runTurn(turnPrompt, resume)
		if captured != "" {
			sessionID = captured
			repoInfo["sessionId"] = sessionID
			h.rememberClarifySession(issue.ID, sessionID, responsible.ID)
		}
		if err != nil && resume {
			// Never reuse the missing/incompatible session ID when starting over.
			sessionID = newAssistantSessionID()
			fallbackPrompt := sessionContext
			if turnPrompt != userMsg && !strings.Contains(sessionContext, turnPrompt) {
				fallbackPrompt = sessionContext + "\n" + turnPrompt
			}
			turnRaw, captured, err = runTurn(fallbackPrompt, false)
			resume = false
			if captured != "" {
				sessionID = captured
				repoInfo["sessionId"] = sessionID
				h.rememberClarifySession(issue.ID, sessionID, responsible.ID)
			}
		}
		if parsed, raw, ok := takeNativeClarification(toolSession, turnRaw); ok {
			return parsed, raw, repoInfo, nil
		}
		if cand, candRaw, ok := recoverNativeClarification(turnRaw); ok && recoveredParsed == nil {
			recoveredParsed, recoveredRaw = cand, candRaw
		}
		if nativeShouldRetryTerminal(modelCtx, err) && jsonRetries < nativeTerminalMaxRetries {
			jsonRetries++
			if toolSession != nil {
				toolSession.SetTerminalOnly()
			}
			turnOpts.SubmitOnly = true
			emit("thought", map[string]string{"kind": "status", "text": "Submitting clarification conclusion..."})
			turnPrompt = clarifyNativeRetryPrompt()
			resume = true
			continue
		}
		if recoveredParsed != nil {
			emit("thought", map[string]string{"kind": "status", "text": "Conclusions for this round have been generated…"})
			return recoveredParsed, recoveredRaw, repoInfo, nil
		}
		if err != nil {
			return nil, "", repoInfo, err
		}
		logAgentProtocolFailure(AgentToolClarify, modelID, "missing_terminal", fmt.Errorf("submit_clarification not called"))
		return nil, "", repoInfo, fmt.Errorf("No answerable clarification questions were generated in this round. Please reanalyze or add explanations before trying again.")
	}
}

func (h *streamHandlers) rememberClarifySession(issueID, sessionID string, userID int64) {
	if h == nil || h.repo == nil {
		return
	}
	issueID = strings.TrimSpace(issueID)
	sessionID = strings.TrimSpace(sessionID)
	if issueID == "" || sessionID == "" {
		return
	}
	_, _ = h.repo.PatchIssue(issueID, func(issue *domain.Issue) error {
		issue.Clarification.SessionID = sessionID
		issue.Clarification.SessionUserID = userID
		return nil
	})
}

func (h *streamHandlers) runClarifyTurn(ctx context.Context, workDir, cbPath, model, prompt, runID, sessionID, homeDir string, resume bool, credentials runtime.RunCredentials, emit func(event string, payload any), opts clarifyTurnOpts) (any, string, string, error) {
	command, err := prepareClarifyCommandWith(clarifyCommandOpts{
		Bin: cbPath, Model: model, Prompt: prompt, RunID: runID, SessionID: sessionID, Resume: resume,
		Native: opts.Native, MCPConfig: opts.MCPConfig, Settings: opts.Settings, SubmitOnly: opts.SubmitOnly,
	})
	if err != nil {
		return nil, "", sessionID, err
	}
	if strings.TrimSpace(homeDir) != "" {
		command = command.WithPrivateHomeDir(homeDir)
	}
	captured := sessionID
	sink := func(ev domain.TelemetryEvent) {
		if ev.Name != "process.stdout" {
			return
		}
		line := strings.TrimSpace(ev.Message)
		if line == "" || line[0] != '{' {
			return
		}
		if sid := captureClarifySessionID(line); sid != "" {
			captured = sid
		}
		for _, ui := range clarifyStreamEvents(line) {
			emit("thought", ui)
		}
	}
	output, err := runtime.ExecuteLocalCommand(ctx, workDir, command, credentials, sink)
	if err != nil {
		return nil, "", captured, err
	}
	if err := clarifySessionOutputError(output); err != nil {
		return nil, output, captured, err
	}
	return nil, strings.TrimSpace(output), captured, nil
}

func takeNativeClarification(session *AgentToolSession, turnRaw string) (any, string, bool) {
	if session == nil {
		return nil, turnRaw, false
	}
	term, ok := session.takeFinal()
	if !ok || term.Clarification == nil || term.Clarification.raw == nil {
		return nil, turnRaw, false
	}
	return term.Clarification.raw, turnRaw, true
}

func recoverNativeClarification(raw string) (any, string, bool) {
	parsed, extracted := extractClarifyResultJSON(strings.TrimSpace(raw))
	model := parseClarifyModel(parsed, extracted)
	if err := model.userFacingOK(); err != nil || model.raw == nil {
		return nil, raw, false
	}
	return model.raw, extracted, true
}

type clarifyTurnOpts struct {
	Native              bool
	MCPConfig, Settings string
	SubmitOnly          bool
}

// clarifyStreamEvents decodes a single stream-json line into zero or more
// UI-friendly thought events. It surfaces the agent's natural-language
// "thinking" and its tool invocations (Read / Grep / Glob) so the user can see
// what the analyst is doing. Anything else (raw tool results, final result,
// system bookkeeping) is ignored here.
func clarifyStreamEvents(line string) []map[string]string {
	var evt struct {
		Type    string `json:"type"`
		Message struct {
			Content []struct {
				Type     string          `json:"type"`
				Thinking string          `json:"thinking"`
				Text     string          `json:"text"`
				Name     string          `json:"name"`
				Input    json.RawMessage `json:"input"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &evt) != nil {
		return nil
	}
	if evt.Type != "assistant" {
		return nil
	}
	var out []map[string]string
	for _, c := range evt.Message.Content {
		switch c.Type {
		case "thinking":
			if t := strings.TrimSpace(c.Thinking); t != "" && !clarifyThoughtShouldHide(t) {
				out = append(out, map[string]string{"kind": "thinking", "text": t})
			}
		case "text":
			if t := strings.TrimSpace(c.Text); t != "" && !clarifyThoughtShouldHide(t) {
				out = append(out, map[string]string{"kind": "thinking", "text": t})
			}
		case "tool_use":
			out = append(out, map[string]string{"kind": "tool", "tool": c.Name, "detail": clarifyToolDetail(c.Name, c.Input)})
		}
	}
	return out
}

func clarifyThoughtShouldHide(s string) bool {
	s = stripJSONFence(s)
	if s == "" {
		return false
	}
	if s[0] == '{' || s[0] == '[' {
		return true
	}
	if strings.Contains(s, `"questions"`) && (strings.Contains(s, `"summary"`) || strings.Contains(s, `"mcpCalls"`)) {
		return true
	}
	start, end := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if start < 0 || end <= start {
		return false
	}
	var m map[string]any
	if json.Unmarshal([]byte(s[start:end+1]), &m) != nil {
		return false
	}
	_, hasSummary := m["summary"]
	_, hasQuestions := m["questions"]
	_, hasCalls := m["mcpCalls"]
	_, hasTitle := m["suggestedTitle"]
	return hasCalls || hasTitle || (hasSummary && hasQuestions)
}

func extractClarifyProtocolObject(s string) map[string]any {
	s = stripJSONFence(s)
	start, end := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if start < 0 || end <= start {
		return nil
	}
	var m map[string]any
	if json.Unmarshal([]byte(s[start:end+1]), &m) != nil || m == nil {
		return nil
	}
	_, hasSummary := m["summary"]
	_, hasQuestions := m["questions"]
	_, hasCalls := m["mcpCalls"]
	if hasCalls || (hasSummary && hasQuestions) {
		return m
	}
	return nil
}

// clarifyToolDetail renders a short, human-readable description of a tool call
// (e.g. which file is read, which pattern is searched) for display.
func clarifyToolDetail(name string, input json.RawMessage) string {
	var m map[string]any
	if len(input) == 0 || json.Unmarshal(input, &m) != nil {
		return ""
	}
	str := func(k string) string {
		if v, ok := m[k].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	if p := str("file_path"); p != "" {
		return filepath.Base(p)
	}
	if p := str("pattern"); p != "" {
		if path := str("path"); path != "" {
			return p + " @ " + filepath.Base(path)
		}
		return p
	}
	if q := str("query"); q != "" {
		return q
	}
	if strings.HasPrefix(name, mainBotBrowserPrefix) {
		for _, key := range []string{"url", "action", "key"} {
			if v := str(key); v != "" {
				return v
			}
		}
		if ref := str("ref"); ref != "" {
			if text := str("text"); text != "" {
				return ref + " ← " + truncateRunes(text, 40)
			}
			return ref
		}
	}
	return ""
}

func (h *streamHandlers) chatClarifyCancel(c *gin.Context) {
	var body struct {
		JobID string `json:"jobId"`
	}
	_ = decodeOptional(c, &body)
	jobID := strings.TrimSpace(body.JobID)
	if jobID == "" {
		jobID = strings.TrimSpace(c.Query("jobId"))
	}
	if jobID != "" {
		cancelled := h.cancelClarifyJob(composerJobKey(jobID))
		c.JSON(200, map[string]bool{"cancelled": cancelled})
		return
	}
	if authRequired() && !h.isPlatformAdmin(c.Request) {
		c.JSON(200, map[string]bool{"cancelled": false})
		return
	}
	h.clarifyMu.Lock()
	for id, cancel := range h.clarifyCancels {
		cancel()
		delete(h.clarifyCancels, id)
	}
	h.clarifyMu.Unlock()
	if h.jobs != nil {
		h.jobs.mu.Lock()
		ids := make([]string, 0)
		for id := range h.jobs.jobs {
			if strings.HasPrefix(id, composerJobPrefix) {
				ids = append(ids, id)
			}
		}
		h.jobs.mu.Unlock()
		for _, id := range ids {
			h.cancelClarifyJob(id)
		}
	}
	c.JSON(200, map[string]bool{"cancelled": true})
}

// stripJSONFence trims surrounding whitespace and a Markdown code fence
// (```json or ```) that agents often wrap around JSON replies.
func stripJSONFence(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	return strings.TrimSpace(s)
}

// parseStreamJSONObject decodes the outermost {...} span of s (after removing
// any code fence) and unwraps a stream-json envelope when present.
func parseStreamJSONObject(s string) (any, bool) {
	s = stripJSONFence(s)
	start, end := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if start < 0 || end <= start {
		return nil, false
	}
	var v any
	if json.Unmarshal([]byte(s[start:end+1]), &v) != nil {
		return nil, false
	}
	return unwrapStreamJSONEnvelope(v)
}

func extractClarifyResultJSON(raw string) (any, string) {
	raw = strings.TrimSpace(raw)
	protocol := func(s string) (any, bool) {
		v, ok := parseStreamJSONObject(s)
		if !ok || !isClarifyProtocolObject(v) {
			return nil, false
		}
		return v, true
	}

	var resultVal any
	var resultRaw string
	var fallback any
	var fallbackRaw string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var event map[string]any
		if json.Unmarshal([]byte(line), &event) != nil {
			continue
		}
		switch fmt.Sprint(event["type"]) {
		case "assistant", "user":
			if msg, ok := event["message"].(map[string]any); ok {
				if v, src, ok := extractClarifyJSONFromEvent(msg, protocol); ok {
					fallback, fallbackRaw = v, src
				}
			}
		case "result":
			if msg, ok := event["result"].(string); ok {
				if v, ok := protocol(msg); ok {
					resultVal, resultRaw = v, msg
				}
			} else if obj, ok := event["result"].(map[string]any); ok {
				if v, ok := unwrapStreamJSONEnvelope(obj); ok && isClarifyProtocolObject(v) {
					resultVal, resultRaw = v, line
				}
			}
			if resultVal == nil {
				if v, src, ok := extractClarifyJSONFromEvent(event, protocol); ok {
					resultVal, resultRaw = v, src
				}
			}
		}
	}
	if resultVal != nil {
		return resultVal, resultRaw
	}
	if fallback != nil {
		return fallback, fallbackRaw
	}
	if v, ok := protocol(raw); ok {
		return v, raw
	}
	return nil, ""
}

func extractJSONObject(raw string) (any, string) {
	raw = strings.TrimSpace(raw)

	var resultVal any
	var resultRaw string
	var fallback any
	var fallbackRaw string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var event map[string]any
		if json.Unmarshal([]byte(line), &event) != nil {
			continue
		}
		if fmt.Sprint(event["type"]) == "result" {
			if v, src, ok := streamResultEventValue(event, line); ok {
				resultVal, resultRaw = v, src
			}
			continue
		}
		if msg, ok := event["message"].(map[string]any); ok {
			if v, src, ok := extractClarifyJSONFromEvent(msg, parseStreamJSONObject); ok {
				fallback, fallbackRaw = v, src
			}
		}
		if v, src, ok := extractClarifyJSONFromEvent(event, parseStreamJSONObject); ok {
			fallback, fallbackRaw = v, src
		}
	}
	if resultVal != nil {
		return resultVal, resultRaw
	}
	if v, ok := parseStreamJSONObject(raw); ok {
		return v, raw
	}
	if fallback != nil {
		return fallback, fallbackRaw
	}
	return clarifySummaryFallback(raw), raw
}

// streamResultEventValue decodes the payload of one stream-json "result"
// event. A string result is parsed as JSON, or wrapped as a not-ready summary
// when it is non-blank prose; an object result is unwrapped from its envelope
// and reported with the whole event line as its raw source.
func streamResultEventValue(event map[string]any, line string) (any, string, bool) {
	switch result := event["result"].(type) {
	case string:
		if v, ok := parseStreamJSONObject(result); ok {
			return v, result, true
		}
		if strings.TrimSpace(result) != "" {
			return clarifySummaryFallback(result), result, true
		}
	case map[string]any:
		if v, ok := unwrapStreamJSONEnvelope(result); ok {
			return v, line, true
		}
	}
	return nil, "", false
}

// clarifySummaryFallback wraps free text as a not-ready clarify payload with
// no questions.
func clarifySummaryFallback(text string) map[string]any {
	return map[string]any{"summary": text, "questions": []any{}, "ready": false}
}

func unwrapStreamJSONEnvelope(v any) (any, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return v, true
	}
	switch fmt.Sprint(m["type"]) {
	case "result":
		switch result := m["result"].(type) {
		case string:
			start, end := strings.Index(result, "{"), strings.LastIndex(result, "}")
			if start >= 0 && end > start {
				var inner any
				if json.Unmarshal([]byte(result[start:end+1]), &inner) == nil {
					return unwrapStreamJSONEnvelope(inner)
				}
			}
		case map[string]any:
			return unwrapStreamJSONEnvelope(result)
		}
	case "assistant", "user":
		if msg, ok := m["message"].(map[string]any); ok {
			if v, _, ok := extractClarifyJSONFromEvent(msg, func(s string) (any, bool) {
				start, end := strings.Index(s, "{"), strings.LastIndex(s, "}")
				if start < 0 || end <= start {
					return nil, false
				}
				var inner any
				if json.Unmarshal([]byte(s[start:end+1]), &inner) != nil {
					return nil, false
				}
				return inner, true
			}); ok {
				return v, true
			}
		}
	}
	return m, true
}

func extractClarifyJSONFromEvent(event map[string]any, try func(string) (any, bool)) (any, string, bool) {
	if contents, ok := event["content"].([]any); ok {
		for i := len(contents) - 1; i >= 0; i-- {
			block, _ := contents[i].(map[string]any)
			if block == nil {
				continue
			}
			if text, ok := block["text"].(string); ok {
				if v, ok := try(text); ok {
					return v, text, true
				}
			}
			if text, ok := block["content"].(string); ok {
				if v, ok := try(text); ok {
					return v, text, true
				}
			}
		}
	}
	for _, key := range []string{"result", "text", "content"} {
		if msg, ok := event[key].(string); ok {
			if v, ok := try(msg); ok {
				return v, msg, true
			}
		}
	}
	return nil, "", false
}
