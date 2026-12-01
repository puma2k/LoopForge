package httpapi

import (
	"fmt"
	"github.com/gin-gonic/gin"
	"strings"
	"time"
)

func (h *assistantHandlers) validateSessionIssue(c *gin.Context, projectID, issueID string, userID int64) error {
	if issueID == "" {
		return nil
	}
	if projectID == "" || !h.workbenchProjectAllowed(c, projectID, userID) {
		return fmt.Errorf("Select a project you can access before linking an issue")
	}
	issue, ok := h.repo.Issue(issueID)
	if !ok || issue.ProjectID != projectID {
		return fmt.Errorf("Issue does not exist or is not in the current project")
	}
	return nil
}
func (h *assistantHandlers) sessionIssue(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(401, gin.H{"error": "Please sign in first"})
		return
	}
	owner, _, err := h.conversationScope(c, c.Param("id"), "", "", user.ID)
	if err != nil {
		c.JSON(403, gin.H{"error": err.Error()})
		return
	}
	s, ok := h.repo.AssistantSession(owner, c.Param("id"))
	if !ok {
		c.JSON(404, gin.H{"error": "Session not found"})
		return
	}
	var body struct {
		IssueID   string    `json:"issueId"`
		UpdatedAt time.Time `json:"updatedAt"`
	}
	if !decode(c, &body) {
		return
	}
	body.IssueID = strings.TrimSpace(body.IssueID)
	if err := h.validateSessionIssue(c, s.ProjectID, body.IssueID, user.ID); err != nil {
		c.JSON(403, gin.H{"error": err.Error()})
		return
	}
	saved, err := h.repo.SetAssistantSessionIssue(owner, s.ID, body.IssueID, body.UpdatedAt)
	if err != nil {
		c.JSON(409, gin.H{"error": err.Error()})
		return
	}
	c.JSON(200, saved)
}
func (h *assistantHandlers) issueConversations(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(401, gin.H{"error": "Please sign in first"})
		return
	}
	issue, ok := h.repo.Issue(c.Param("id"))
	if !ok {
		c.JSON(404, gin.H{"error": "Issue not found"})
		return
	}
	if !h.workbenchProjectAllowed(c, issue.ProjectID, user.ID) {
		c.JSON(403, gin.H{"error": "No access to this project"})
		return
	}
	c.Set("assistantIssueID", issue.ID)
	h.listSessions(c)
}
