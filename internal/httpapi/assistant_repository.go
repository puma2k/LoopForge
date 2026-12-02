package httpapi

import (
	"fmt"
	"path"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

// sessionRepository changes only the conversation's repository scope preference.
// It never rewrites an already-bound workspace.
func (h *assistantHandlers) sessionRepository(c *gin.Context) {
	u, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(401, gin.H{"error": "Please sign in first"})
		return
	}
	ownerID, _, err := h.conversationScope(c, c.Param("id"), "", "", u.ID)
	if err != nil {
		c.JSON(403, gin.H{"error": err.Error()})
		return
	}
	s, ok := h.repo.AssistantSession(ownerID, c.Param("id"))
	if !ok || s.ProjectID == "" || s.Shared || s.RunID != "" {
		c.JSON(403, gin.H{"error": "Only ordinary project sessions can choose a repository scope"})
		return
	}
	var body struct {
		RepositoryID   *string `json:"repositoryId"`
		RepositoryPath *string `json:"repositoryPath"`
	}
	if !decode(c, &body) {
		return
	}
	if body.RepositoryID == nil {
		c.JSON(400, gin.H{"error": "Provide repositoryId; an empty string clears the repository scope"})
		return
	}
	id := strings.TrimSpace(*body.RepositoryID)
	pathValue := ""
	if body.RepositoryPath != nil {
		pathValue = *body.RepositoryPath
	}
	id, pathValue, err = h.validateConversationRepositoryChoice(s.ProjectID, id, pathValue)
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	if conversationRepositoryLocked(s) && (id != s.RepositoryID || pathValue != s.RepositoryPath) {
		c.JSON(409, gin.H{"error": "This conversation's workspace is already bound; start a new chat to choose a different repository"})
		return
	}
	if err := h.repo.SetAssistantSessionRepository(ownerID, s.ID, id, pathValue); err != nil {
		c.JSON(409, gin.H{"error": err.Error()})
		return
	}
	stored, _ := h.repo.AssistantSession(ownerID, s.ID)
	c.JSON(200, stored)
}

func conversationRepositoryLocked(s domain.AssistantSession) bool {
	return strings.TrimSpace(s.WorkspaceRunID) != "" || len(s.OwnWorkspaceRunIDs) > 0
}

// validateConversationRepositoryChoice accepts an empty id (no scope) or one
// registered project repository plus an optional relative subfolder.
func (h *assistantHandlers) validateConversationRepositoryChoice(projectID, repositoryID, repositoryPath string) (string, string, error) {
	repositoryID = strings.TrimSpace(repositoryID)
	repositoryPath = strings.TrimSpace(repositoryPath)
	if err := validateConversationRepositoryPath(repositoryPath); err != nil {
		return "", "", err
	}
	if repositoryID == "" {
		return "", "", nil
	}
	repo, err := conversationProjectRepository(h.repo, projectID, repositoryID)
	if err != nil {
		return "", "", err
	}
	return repo.ID, repositoryPath, nil
}

func conversationProjectRepository(store *repo.Store, projectID, repositoryID string) (domain.Repository, error) {
	repositoryID = strings.TrimSpace(repositoryID)
	if repositoryID == "" {
		return domain.Repository{}, fmt.Errorf("repositoryId is required")
	}
	for _, r := range projectRepositories(store.Repositories(), projectID) {
		if r.ID != repositoryID {
			continue
		}
		if strings.TrimSpace(r.CloneURL) == "" && strings.TrimSpace(r.LocalPath) == "" {
			return domain.Repository{}, fmt.Errorf("Repository %q has no clone URL or local path and cannot scope a workspace", r.Name)
		}
		return r, nil
	}
	return domain.Repository{}, fmt.Errorf("Repository %q is not registered in this project", repositoryID)
}

// validateConversationRepositoryPath rejects absolute paths, traversal, and
// Windows/NUL separators. Empty is allowed.
func validateConversationRepositoryPath(raw string) error {
	value := strings.TrimSpace(raw)
	if value == "" {
		return nil
	}
	if strings.ContainsRune(value, 0) {
		return fmt.Errorf("repositoryPath must not contain NUL")
	}
	if strings.Contains(value, `\`) {
		return fmt.Errorf("repositoryPath must use forward slashes")
	}
	if path.IsAbs(value) || strings.HasPrefix(value, "/") {
		return fmt.Errorf("repositoryPath must be a relative path")
	}
	parts := strings.Split(value, "/")
	if len(parts) == 0 {
		return fmt.Errorf("repositoryPath must name a subdirectory")
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("repositoryPath must not contain .. or empty segments")
		}
	}
	return nil
}
