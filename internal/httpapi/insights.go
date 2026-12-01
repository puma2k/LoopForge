package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type insightsHandlers struct{ *deps }

const insightIngestPath = "/api/insights/v1/ingest"

func (h *insightsHandlers) manageProject(c *gin.Context, projectID string) bool {
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(401, gin.H{"error": "Please log in first"})
		return false
	}
	project, ok := h.repo.Project(projectID)
	if !ok {
		c.JSON(404, gin.H{"error": "Project does not exist"})
		return false
	}
	if h.isPlatformAdmin(c.Request) || (user.ID > 0 && project.OwnerID == user.ID) {
		return true
	}
	for _, member := range project.Members {
		if member.UserID == user.ID && member.Role == "maintainer" {
			return true
		}
	}
	c.JSON(403, gin.H{"error": "Only the project leader, maintainer or platform administrator can manage the reported data source"})
	return false
}
func (h *insightsHandlers) sources(c *gin.Context) {
	if c.Request.Method == http.MethodGet {
		if !h.manageProject(c, c.Query("projectId")) {
			return
		}
		sources, err := h.repo.InsightSources(c.Query("projectId"))
		if err != nil {
			respond(c, err)
			return
		}
		c.JSON(200, sources)
		return
	}
	var input struct {
		ProjectID     string           `json:"projectId"`
		Name          string           `json:"name"`
		UserMappings  map[string]int64 `json:"userMappings"`
		ExpiresInDays int              `json:"expiresInDays"`
	}
	if !decodeInsightJSON(c, &input) {
		return
	}
	if !h.manageProject(c, input.ProjectID) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > 256 || len(input.UserMappings) > 500 {
		c.JSON(400, gin.H{"error": "Name must be 1–256 bytes, user mapping is limited to 500 items"})
		return
	}
	project, _ := h.repo.Project(input.ProjectID)
	for externalID, uid := range input.UserMappings {
		member := uid > 0 && project.OwnerID == uid
		for _, m := range project.Members {
			if m.UserID == uid {
				member = true
			}
		}
		_, exists := h.repo.User(uid)
		if strings.TrimSpace(externalID) == "" || len(externalID) > 128 || !exists || !member {
			c.JSON(400, gin.H{"error": "External users must be mapped to existing members or leaders of this project"})
			return
		}
	}
	days := input.ExpiresInDays
	if days == 0 {
		days = 90
	}
	if days < 1 || days > 365 {
		c.JSON(400, gin.H{"error": "Must be valid for 1–365 days"})
		return
	}
	token, err := newAPIToken()
	if err != nil {
		respond(c, err)
		return
	}
	token = "afi_" + strings.TrimPrefix(token, "afp_")
	now := time.Now().UTC()
	source := domain.InsightSource{ID: "src-" + randomID(), ProjectID: input.ProjectID, Name: input.Name, UserMappings: input.UserMappings, TokenPrefix: tokenPrefix(token), CreatedAt: now, ExpiresAt: now.Add(time.Duration(days) * 24 * time.Hour)}
	if err := h.repo.CreateInsightSource(source, insightTokenHash(token)); err != nil {
		respond(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(201, gin.H{"source": source, "token": token})
}
func (h *insightsHandlers) revokeSource(c *gin.Context) {
	source, err := h.repo.InsightSource(c.Param("id"))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(404, gin.H{"error": "Data source does not exist"})
		return
	}
	if err != nil {
		respond(c, err)
		return
	}
	if !h.manageProject(c, source.ProjectID) {
		return
	}
	if err := h.repo.RevokeInsightSource(source.ID, time.Now().UTC()); err != nil {
		respond(c, err)
		return
	}
	c.JSON(200, gin.H{"ok": true})
}
func insightTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
func decodeInsightJSON(c *gin.Context, dst any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	err := decoder.Decode(dst)
	if err == nil {
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			err = errors.New("Only one JSON object allowed")
		}
	}
	if err != nil {
		var sizeErr *http.MaxBytesError
		if errors.As(err, &sizeErr) {
			c.JSON(413, gin.H{"error": "Requests cannot exceed 1 MiB"})
		} else {
			c.JSON(400, gin.H{"error": "Invalid reporting JSON:" + err.Error()})
		}
		return false
	}
	return true
}
func (h *insightsHandlers) ingest(c *gin.Context) {
	token, ok := bearerToken(c.Request)
	if !ok {
		c.JSON(401, gin.H{"error": "Requires data source Bearer Token"})
		return
	}
	source, err := h.repo.ActiveInsightSource(insightTokenHash(token), time.Now().UTC())
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(401, gin.H{"error": "Data source credentials are invalid, expired, or revoked"})
		return
	}
	if err != nil {
		respond(c, err)
		return
	}
	if _, ok := h.repo.Project(source.ProjectID); !ok {
		c.JSON(403, gin.H{"error": "The data source project does not exist"})
		return
	}
	var input domain.InsightExecution
	if !decodeInsightJSON(c, &input) {
		return
	}
	if reason := validateInsightExecution(&input, time.Now().UTC()); reason != "" {
		c.JSON(400, gin.H{"error": reason})
		return
	}
	if input.ExternalUserID != "" && source.UserMappings[input.ExternalUserID] <= 0 {
		c.JSON(400, gin.H{"error": "externalUserId User mapping is not configured; please omit it if there is no responsible person."})
		return
	}
	duplicate, err := h.repo.IngestInsightExecution(source, input)
	if errors.Is(err, repo.ErrInsightConflict) {
		c.JSON(409, gin.H{"error": err.Error()})
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(401, gin.H{"error": "Data source credentials have expired"})
		return
	}
	if err != nil {
		respond(c, err)
		return
	}
	status := "accepted"
	code := 201
	if duplicate {
		status = "duplicate"
		code = 200
	}
	c.JSON(code, gin.H{"id": input.ID, "sourceId": source.ID, "status": status})
}
func validateInsightExecution(v *domain.InsightExecution, now time.Time) string {
	if v.Type != "workflow_execution" {
		return "type must be workflow_execution"
	}
	for _, value := range []string{v.ID, v.ExternalExecutionID, v.Workflow.ID, v.Workflow.Name} {
		if strings.TrimSpace(value) == "" || len(value) > 256 {
			return "Record ID, execution ID, workflow ID and name are required and cannot exceed 256 bytes"
		}
	}
	if len(v.ExternalUserID) > 128 {
		return "externalUserId cannot exceed 128 bytes"
	}
	if v.Status != "succeeded" && v.Status != "failed" && v.Status != "cancelled" {
		return "Only accepted final execution summary of succeeded, failed, canceled"
	}
	if v.StartedAt.Year() < 2000 || v.FinishedAt.Before(v.StartedAt) || v.FinishedAt.After(now.Add(5*time.Minute)) {
		return "Invalid start/end time, end time cannot be earlier than start or 5 minutes later than current time"
	}
	v.StartedAt = v.StartedAt.UTC().Truncate(time.Millisecond)
	v.FinishedAt = v.FinishedAt.UTC().Truncate(time.Millisecond)
	if v.ExecutionDurationMs != nil && (*v.ExecutionDurationMs < 0 || *v.ExecutionDurationMs > 315360000000) {
		return "executionDurationMs is out of range"
	}
	if v.URL != "" {
		u, err := url.Parse(v.URL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || len(v.URL) > 2048 {
			return "url must be a credential-free HTTP(S) address"
		}
	}
	if len(v.Usage) == 0 || len(v.Usage) > 64 {
		return "usage must contain 1–64 model usage items"
	}
	seen := map[string]bool{}
	for _, u := range v.Usage {
		if strings.TrimSpace(u.Provider) == "" || strings.TrimSpace(u.Model) == "" || len(u.Provider) > 128 || len(u.Model) > 128 {
			return "Provider and model must be provided for each usage (no more than 128 bytes)"
		}
		key := u.Provider + "\x00" + u.Model
		if seen[key] {
			return "Please merge the same provider/model into one"
		}
		seen[key] = true
		if reason := validateInsightUsageAmounts(u); reason != "" {
			return reason
		}
	}
	return ""
}

// validateInsightUsageAmounts checks the token counts and cost of one usage
// entry: every count within 0–10^12, cache tokens included in input,
// reasoning tokens included in output, and a cost consistent with its status.
func validateInsightUsageAmounts(u domain.InsightUsage) string {
	for _, n := range []int64{u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.ReasoningTokens} {
		if n < 0 || n > 1e12 {
			return "The number of Token must be between 0–10^12"
		}
	}
	if u.CacheReadTokens+u.CacheWriteTokens > u.InputTokens || u.ReasoningTokens > u.OutputTokens {
		return "The cache token must be included in the input and the inference token must be included in the output"
	}
	switch u.CostStatus {
	case "unknown":
		if u.CostUSD != nil {
			return "Unknown cost must be null"
		}
	case "reported", "estimated":
		if u.CostUSD == nil || math.IsNaN(*u.CostUSD) || math.IsInf(*u.CostUSD, 0) || *u.CostUSD < 0 || *u.CostUSD > 1e9 {
			return "Known cost must be 0–10^9 USD"
		}
	default:
		return "costStatus must be reported, estimated, or unknown"
	}
	return ""
}
