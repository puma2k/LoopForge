package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

// preferences handles GET/PUT /api/assistant/preferences: the signed-in
// user's Main Bot settings.
func (h *assistantHandlers) preferences(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if !ok || user.ID <= 0 {
		c.JSON(401, gin.H{"error": "Please sign in first"})
		return
	}
	if c.Request.Method == "GET" {
		c.JSON(200, h.repo.AssistantPreferences(user.ID).Sanitized())
		return
	}
	var request struct {
		domain.AssistantPreferences
		WorkspaceDriver *string `json:"workspaceDriver"`
	}
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(400, gin.H{"error": "Invalid settings format"})
		return
	}
	body := request.AssistantPreferences
	if utf8.RuneCountInString(body.Instructions) > domain.AssistantPreferencesInstructionsMax {
		c.JSON(400, gin.H{"error": fmt.Sprintf("Custom rules are limited to %d characters", domain.AssistantPreferencesInstructionsMax)})
		return
	}
	existing := h.repo.AssistantPreferences(user.ID)
	body.WorkspaceDriver = existing.WorkspaceDriver
	if request.WorkspaceDriver != nil {
		body.WorkspaceDriver = strings.TrimSpace(*request.WorkspaceDriver)
		if !domain.ValidAssistantWorkspaceDriver(body.WorkspaceDriver) {
			c.JSON(400, gin.H{"error": "Conversation workspace preference must be docker, native, or empty"})
			return
		}
	}
	normalized, err := normalizeAndValidateAssistantPreferences(body, existing)
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	saved, err := h.repo.PutAssistantPreferences(user.ID, normalized)
	if err != nil {
		c.JSON(500, gin.H{"error": "Failed to save settings; please retry"})
		return
	}
	c.JSON(200, saved.Sanitized())
}

// probeApprovalReviewModels backs "Fetch available models" in the "Approve for me review model →
// Custom API and model" settings panel. Unsaved form fields override stored ones
// so the user can fetch models before saving; nothing is persisted.
func (h *assistantHandlers) probeApprovalReviewModels(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if !ok || user.ID <= 0 {
		c.JSON(http.StatusUnauthorized, cliModelProbeResult{Error: "Please sign in first"})
		return
	}
	var req struct {
		Protocol    string  `json:"protocol"`
		BaseURL     *string `json:"baseUrl"`
		APIKey      string  `json:"apiKey"`
		APIKeyClear bool    `json:"apiKeyClear"`
	}
	if !decode(c, &req) {
		return
	}
	protocol := strings.TrimSpace(req.Protocol)
	switch protocol {
	case runtime.AgentCLIProtocolChat, runtime.AgentCLIProtocolResponses, runtime.AgentCLIProtocolMessages, runtime.AgentCLIProtocolGemini:
	default:
		c.JSON(http.StatusOK, cliModelProbeResult{Error: "Choose a supported API protocol (Chat Completions / Responses / Messages / Gemini)"})
		return
	}
	var existingAPI *domain.ApprovalReviewAPIConfig
	if h.repo != nil {
		existingAPI = h.repo.AssistantPreferences(user.ID).ApprovalReviewAPI
	}
	baseURL := ""
	if existingAPI != nil {
		baseURL = strings.TrimSpace(existingAPI.BaseURL)
	}
	if req.BaseURL != nil {
		baseURL = strings.TrimSpace(*req.BaseURL)
	}
	if baseURL != "" {
		if err := validateApprovalReviewBaseURL(baseURL); err != nil {
			c.JSON(http.StatusOK, cliModelProbeResult{Error: err.Error()})
			return
		}
	}
	apiKey := strings.TrimSpace(req.APIKey)
	if apiKey == "" && !req.APIKeyClear && existingAPI != nil && strings.TrimSpace(existingAPI.APIKey) != "" {
		if approvalReviewSameOrigin(existingAPI.Protocol, existingAPI.BaseURL, protocol, baseURL) {
			apiKey = strings.TrimSpace(existingAPI.APIKey)
		} else {
			c.JSON(http.StatusOK, cliModelProbeResult{Error: "API address origin changed; re-enter the custom review API Key"})
			return
		}
	}
	if apiKey == "" {
		c.JSON(http.StatusOK, cliModelProbeResult{Error: "Enter a custom review API Key first"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	models, err := discoverApprovalReviewAPIModels(ctx, protocol, apiKey, baseURL)
	if err != nil {
		c.JSON(http.StatusOK, cliModelProbeResult{Error: "Failed to list models: " + err.Error()})
		return
	}
	if len(models) == 0 {
		c.JSON(http.StatusOK, cliModelProbeResult{Error: "The service returned no available models; you can enter a model ID manually"})
		return
	}
	c.JSON(http.StatusOK, cliModelProbeResult{Models: cliModelsOf(models), Source: "remote"})
}

// approvalReviewEffectiveOrigin returns the canonical scheme://host:port that a
// custom review API config connects to (mapping empty BaseURL to the protocol's
// official endpoint). It is used to prevent reusing a stored key across origins.
func approvalReviewEffectiveOrigin(protocol, rawBaseURL string) string {
	baseURL := strings.TrimSpace(rawBaseURL)
	if baseURL == "" {
		switch strings.TrimSpace(protocol) {
		case runtime.AgentCLIProtocolMessages:
			baseURL = assistantAnthropicAPIBase
		case runtime.AgentCLIProtocolChat, runtime.AgentCLIProtocolResponses:
			baseURL = "https://api.openai.com/v1"
		case runtime.AgentCLIProtocolGemini:
			baseURL = "https://generativelanguage.googleapis.com"
		default:
			return ""
		}
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return fmt.Sprintf("%s://%s:%s", scheme, host, port)
}

func approvalReviewSameOrigin(protoA, baseA, protoB, baseB string) bool {
	originA := approvalReviewEffectiveOrigin(protoA, baseA)
	originB := approvalReviewEffectiveOrigin(protoB, baseB)
	return originA != "" && originA == originB
}

func normalizeAndValidateAssistantPreferences(body, existing domain.AssistantPreferences) (domain.AssistantPreferences, error) {
	out := body
	rawMode := strings.TrimSpace(body.ApprovalReviewMode)
	modeExplicit := rawMode != ""
	mode := rawMode
	if mode == "" {
		switch {
		case body.ApprovalReviewAPI != nil && (strings.TrimSpace(body.ApprovalReviewAPI.Model) != "" || strings.TrimSpace(body.ApprovalReviewAPI.APIKey) != "" || strings.TrimSpace(body.ApprovalReviewAPI.BaseURL) != ""):
			mode = domain.ApprovalReviewModeAPI
		case strings.TrimSpace(body.ApprovalReviewModel) != "":
			mode = domain.ApprovalReviewModeCLI
		default:
			// Legacy clients omit the approvalReview* fields when saving other
			// settings; preserve the existing review mode instead of resetting.
			mode = existing.EffectiveApprovalReviewMode()
		}
	}
	switch mode {
	case domain.ApprovalReviewModeFollow, domain.ApprovalReviewModeCLI, domain.ApprovalReviewModeAPI:
	default:
		return out, fmt.Errorf("Review mode is not supported")
	}
	out.ApprovalReviewMode = mode

	if strings.TrimSpace(body.ApprovalReviewModel) != "" {
		reviewModel, err := validateApprovalReviewModel(body.ApprovalReviewModel)
		if err != nil {
			return out, err
		}
		out.ApprovalReviewModel = reviewModel
	} else if modeExplicit && mode == domain.ApprovalReviewModeCLI {
		return out, fmt.Errorf("Select or enter a custom review model ID")
	} else {
		out.ApprovalReviewModel = existing.ApprovalReviewModel
	}

	originChangedWithoutKey := false
	if body.ApprovalReviewAPI != nil {
		cfg := domain.ApprovalReviewAPIConfig{
			Protocol: strings.TrimSpace(body.ApprovalReviewAPI.Protocol),
			BaseURL:  strings.TrimSpace(body.ApprovalReviewAPI.BaseURL),
			Model:    strings.TrimSpace(body.ApprovalReviewAPI.Model),
		}
		switch {
		case body.ApprovalReviewAPI.APIKeyClear:
			cfg.APIKey = ""
		case strings.TrimSpace(body.ApprovalReviewAPI.APIKey) != "":
			cfg.APIKey = strings.TrimSpace(body.ApprovalReviewAPI.APIKey)
		case existing.ApprovalReviewAPI != nil && strings.TrimSpace(existing.ApprovalReviewAPI.APIKey) != "":
			if approvalReviewSameOrigin(existing.ApprovalReviewAPI.Protocol, existing.ApprovalReviewAPI.BaseURL, cfg.Protocol, cfg.BaseURL) {
				cfg.APIKey = strings.TrimSpace(existing.ApprovalReviewAPI.APIKey)
			} else {
				originChangedWithoutKey = true
			}
		}
		if cfg.Protocol == "" && cfg.BaseURL == "" && cfg.Model == "" && cfg.APIKey == "" {
			out.ApprovalReviewAPI = nil
		} else {
			out.ApprovalReviewAPI = &cfg
		}
	} else {
		out.ApprovalReviewAPI = existing.ApprovalReviewAPI
	}

	if mode == domain.ApprovalReviewModeAPI {
		if err := validateApprovalReviewAPIShape(out.ApprovalReviewAPI); err != nil {
			return out, err
		}
		if originChangedWithoutKey {
			return out, fmt.Errorf("API address origin changed; re-enter the custom review API Key")
		}
		if err := validateApprovalReviewAPIKey(out.ApprovalReviewAPI); err != nil {
			return out, err
		}
	} else if out.ApprovalReviewAPI != nil && out.ApprovalReviewAPI.BaseURL != "" {
		if err := validateApprovalReviewBaseURL(out.ApprovalReviewAPI.BaseURL); err != nil {
			return out, err
		}
	}
	return out, nil
}

func validateApprovalReviewAPIShape(cfg *domain.ApprovalReviewAPIConfig) error {
	if cfg == nil {
		return fmt.Errorf("Enter custom review API settings")
	}
	switch cfg.Protocol {
	case runtime.AgentCLIProtocolChat, runtime.AgentCLIProtocolResponses, runtime.AgentCLIProtocolMessages, runtime.AgentCLIProtocolGemini:
	default:
		return fmt.Errorf("Choose a supported API protocol (Chat Completions / Responses / Messages / Gemini)")
	}
	if cfg.BaseURL != "" {
		if err := validateApprovalReviewBaseURL(cfg.BaseURL); err != nil {
			return err
		}
	}
	if cfg.Model == "" {
		return fmt.Errorf("Enter a custom review model ID")
	}
	if len(cfg.Model) > 160 || !assistantValidEngineModel(cfg.Model) {
		return fmt.Errorf("Custom review model ID format is invalid")
	}
	return nil
}

func validateApprovalReviewAPIKey(cfg *domain.ApprovalReviewAPIConfig) error {
	if cfg == nil || cfg.APIKey == "" {
		return fmt.Errorf("Enter a custom review API Key")
	}
	if len(cfg.APIKey) > 512 || strings.ContainsAny(cfg.APIKey, "\r\n") {
		return fmt.Errorf("Custom review API Key format is invalid")
	}
	return nil
}

func validateApprovalReviewBaseURL(raw string) error {
	if len(raw) > 512 || strings.ContainsAny(raw, " \t\r\n") {
		return fmt.Errorf("Invalid Base URL format")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return fmt.Errorf("Base URL must start with https://")
	}
	if u.Scheme == "http" && len(approvalAllowedEgressPrefixes()) == 0 {
		return fmt.Errorf("Custom review Base URL only supports https:// (to reach an internal gateway over http://, configure %s)", approvalEgressAllowCIDRsEnv)
	}
	return nil
}

func validateApprovalReviewModel(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", nil
	}
	if rest, ok := strings.CutPrefix(value, assistantEngineCodeBuddy+":"); ok {
		value = strings.TrimSpace(rest)
		if value == "" {
			return "", fmt.Errorf("Review model ID cannot be empty")
		}
	}
	if len(value) > 160 {
		return "", fmt.Errorf("Review model ID too long")
	}
	if strings.Contains(value, ":") && !assistantModelHasEnginePrefix(value) {
		return "", fmt.Errorf("Review-model CLI prefix is not supported; pick a configured model or use <CLI>:<modelID>")
	}
	_, modelID := assistantModelEngine(value)
	if !assistantValidEngineModel(modelID) {
		return "", fmt.Errorf("Invalid review model ID format")
	}
	return value, nil
}
