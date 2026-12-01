package httpapi

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"agentflow/internal/domain"
	"github.com/gin-gonic/gin"
)

func sessionSupportsProjectCredentials(session domain.AssistantSession) bool {
	return !session.Shared && session.RunID == "" && session.Source != domain.AssistantSourceSOPDesigner
}

func (h *assistantHandlers) validateSessionProjectCredentials(c *gin.Context, session domain.AssistantSession, userID int64) bool {
	use, _ := h.projectCredentialAccess(c.Request, session.ProjectID, userID)
	if !sessionSupportsProjectCredentials(session) || (len(session.ProjectCredentialIDs) > 0 && !use) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Only permitted ordinary project sessions can bind project credentials"})
		return false
	}
	if _, err := h.repo.ProjectCredentialVariableNames(c.Request.Context(), session.ProjectID, session.ProjectCredentialIDs); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return false
	}
	return true
}

type assistantProjectCredentialNotes struct {
	initial string
	changes string
}

func (h *assistantHandlers) sessionProjectCredentialContext(c *gin.Context, session domain.AssistantSession, userID int64) (assistantProjectCredentialNotes, map[string]domain.AssistantProjectCredentialObservation, bool) {
	if !sessionSupportsProjectCredentials(session) {
		c.JSON(http.StatusForbidden, gin.H{"error": "This session cannot use project credentials"})
		return assistantProjectCredentialNotes{}, nil, false
	}
	observedAt := time.Now().UTC()
	if use, _ := h.projectCredentialAccess(c.Request, session.ProjectID, userID); !use {
		observations := make(map[string]domain.AssistantProjectCredentialObservation, len(session.ProjectCredentialIDs))
		changed := false
		for _, id := range session.ProjectCredentialIDs {
			previous := session.ProjectCredentialObservations[id]
			changed = changed || previous.Status != domain.AssistantProjectCredentialAccessDenied
			previous.Status = domain.AssistantProjectCredentialAccessDenied
			previous.ObservedAt = observedAt
			observations[id] = previous
		}
		if !changed {
			return assistantProjectCredentialNotes{}, observations, true
		}
		return assistantProjectCredentialNotes{changes: "\nThis turn cannot use the bound project credentials. Continue the user request; mention credentials only when the task truly needs them.\n"}, observations, true
	}
	items, err := h.repo.AvailableProjectCredentialMetadata(c.Request.Context(), session.ProjectID, session.ProjectCredentialIDs)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return assistantProjectCredentialNotes{}, nil, false
	}
	notes, observations := conversationProjectCredentialContext(session, items, observedAt)
	return notes, observations, true
}

func conversationProjectCredentialContext(session domain.AssistantSession, items []domain.ProjectCredential, observedAt time.Time) (assistantProjectCredentialNotes, map[string]domain.AssistantProjectCredentialObservation) {
	observations := make(map[string]domain.AssistantProjectCredentialObservation, len(session.ProjectCredentialIDs))
	var available, updated, unavailable []string
	changed := false
	for _, item := range items {
		previous, seen := session.ProjectCredentialObservations[item.ID]
		observations[item.ID] = domain.AssistantProjectCredentialObservation{
			Variables: item.Variables, UpdatedAt: item.UpdatedAt, ObservedAt: observedAt,
		}
		available = append(available, item.Variables...)
		changed = changed || !seen || previous.Status != domain.AssistantProjectCredentialAvailable
		if !previous.UpdatedAt.IsZero() && (!previous.UpdatedAt.Equal(item.UpdatedAt) || !slices.Equal(previous.Variables, item.Variables)) {
			changed = true
			updated = append(updated, item.Variables...)
			// Renamed variables from this binding may still be in the model's history.
			unavailable = append(unavailable, previous.Variables...)
		}
	}
	unknownBinding := false
	for _, id := range session.ProjectCredentialIDs {
		if _, ok := observations[id]; ok {
			continue
		}
		previous := session.ProjectCredentialObservations[id]
		if previous.Status != domain.AssistantProjectCredentialUnavailable {
			changed = true
			unavailable = append(unavailable, previous.Variables...)
			unknownBinding = unknownBinding || len(previous.Variables) == 0
		}
		previous.Status = domain.AssistantProjectCredentialUnavailable
		previous.ObservedAt = observedAt
		observations[id] = previous
	}
	var prompts assistantProjectCredentialNotes
	var notes []string
	if len(available) > 0 {
		slices.Sort(available)
		line := "Project credential env var is " + strings.Join(available, ", ") + ". When needed, use them via the process environment in the project workspace; trust the live process env and avoid printing values."
		prompts.initial = "\n" + line + "\n"
		notes = append(notes, line)
	}
	if !changed {
		return prompts, observations
	}
	unavailable = slices.DeleteFunc(unavailable, func(name string) bool { return slices.Contains(available, name) })
	slices.Sort(updated)
	slices.Sort(unavailable)
	unavailable = slices.Compact(unavailable)
	if len(updated) > 0 {
		notes = append(notes, "Project credential env var "+strings.Join(updated, ", ")+"'s config was updated; use the values in the current environment.")
	}
	if len(unavailable) > 0 {
		notes = append(notes, "Project credential env var "+strings.Join(unavailable, ", ")+" is unavailable this turn.")
	}
	if unknownBinding {
		notes = append(notes, "Bound project credentials are unavailable this turn.")
	}
	if len(updated) > 0 || len(unavailable) > 0 || unknownBinding {
		notes = append(notes, "Continue the user request; mention unavailable credentials only when the task truly needs them.")
	}
	prompts.changes = "\n" + strings.Join(notes, "\n") + "\n"
	return prompts, observations
}

func (h *assistantHandlers) sessionProjectCredentials(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if !ok || user.ID <= 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Please sign in first"})
		return
	}
	session, ok := h.repo.AssistantSession(user.ID, c.Param("id"))
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "Session not found"})
		return
	}
	var body struct {
		IDs []string `json:"projectCredentialIds"`
	}
	if !decode(c, &body) {
		return
	}
	if body.IDs == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Provide projectCredentialIds; an empty array clears the binding"})
		return
	}
	session.ProjectCredentialIDs = body.IDs
	if !h.validateSessionProjectCredentials(c, session, user.ID) {
		return
	}
	if err := h.repo.SetAssistantSessionProjectCredentials(user.ID, session.ID, session.ProjectID, body.IDs); err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}
	stored, _ := h.repo.AssistantSession(user.ID, session.ID)
	c.JSON(http.StatusOK, stored)
}

func (s *AgentToolSession) recordProjectCredentialValues(env map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, value := range env {
		if !slices.Contains(s.projectCredentialValues, value) {
			s.projectCredentialValues = append(s.projectCredentialValues, value)
		}
	}
}

func (s *AgentToolSession) projectSecrets() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.projectCredentialValues)
}

func maskProjectSecrets(text string, secrets []string) string {
	for _, value := range secrets {
		if value != "" {
			text = strings.ReplaceAll(text, value, "[redacted]")
		}
	}
	return text
}
