package engine

import (
	"slices"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

const (
	codeBuddyAPIKeyEnv   = "CODEBUDDY_API_KEY"
	codeBuddyInternetEnv = "CODEBUDDY_INTERNET_ENVIRONMENT"
)

// resolveCodeBuddyCredential returns the responsible user's own key, or the
// platform's shared key when the user has none (see repo.SharedCodeBuddyKey).
func resolveCodeBuddyCredential(s *repo.Store, userID int64) runtime.CodeBuddyCredential {
	if s == nil || userID <= 0 {
		return runtime.CodeBuddyCredential{}
	}
	user, ok := s.User(userID)
	if !ok {
		return runtime.CodeBuddyCredential{}
	}
	if strings.TrimSpace(user.CodeBuddyAPIKey) != "" {
		return runtime.CodeBuddyUserCredential(user)
	}
	shared, ok := s.SharedCodeBuddyKey()
	if !ok || (shared.SponsorID != 0 && shared.SponsorID == user.ID) {
		return runtime.CodeBuddyCredential{InternetEnvironment: user.CodeBuddyInternetEnvironment}
	}
	return runtime.CodeBuddyCredential{APIKey: shared.APIKey, InternetEnvironment: shared.InternetEnvironment, Sponsored: true, SponsoredModels: shared.Models}
}

const sponsoredRunEvent = "model.sponsored"

// sponsoredExecutor limits a CodeBuddy node running on the shared key to the
// models the administrator allowed: the role's model when it is one of them,
// the default otherwise, and tells the user why the role's model is not used.
func (e *Engine) sponsoredExecutor(runID string, ex domain.ExecutorDefinition, models []string, sink func(domain.TelemetryEvent)) domain.ExecutorDefinition {
	configured := strings.TrimSpace(ex.Model)
	key := repo.SharedCodeBuddyKey{Models: models}
	model, allowed := key.Model(configured)
	if !allowed {
		model, _ = key.Model("")
	}
	if model == "" {
		model = repo.SponsoredCodeBuddyModel
	}
	ex.Model = model
	message := "Owner has no personal CodeBuddy API Key; this node uses the platform shared key, model " + model
	if configured != "" && configured != model {
		message += " (role-configured " + configured + " is not among the platform-allowed models, so it is ignored for this run)"
	}
	sink(domain.TelemetryEvent{Category: "model", Name: sponsoredRunEvent, Phase: "start", Message: message, Provider: ex.Kind, Model: ex.Model, Attributes: map[string]any{"configuredModel": configured}})
	if current, ok := e.repo.RunState(runID); ok && !hasRunEvent(current, sponsoredRunEvent) {
		e.updateRun(runID, func(r *domain.Run) {
			if !hasRunEvent(*r, sponsoredRunEvent) {
				e.event(r, "", sponsoredRunEvent, "Owner has no personal CodeBuddy API Key; this run uses the platform shared key and may only use models allowed by the platform admin ("+strings.Join(models, ", ")+"). After configuring your own key in personal settings, you can use any model configured on the role")
			}
		})
	}
	return ex
}

func hasRunEvent(run domain.Run, typ string) bool {
	return slices.ContainsFunc(run.Events, func(event domain.RunEvent) bool { return event.Type == typ })
}
