package repo

import (
	"agentflow/internal/domain"
	"errors"
	"fmt"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"strings"
)

var ErrAssistantSessionProjectChanged = errors.New("Session project changed; reopen the session")

var ErrAssistantExecutionLocked = errors.New("This session's runner is fixed and cannot be changed; create a new chat")

// SetAssistantRuntimeMode changes only the execution mode. The retained
// workspace and execution target survive returning to platform mode.
func (r *AssistantRepo) SetAssistantRuntimeMode(userID int64, id, projectID, mode string, generationID ...string) error {
	if mode != domain.AssistantModePlatform && mode != domain.AssistantModeWorkspace {
		return fmt.Errorf("Invalid session mode")
	}
	return r.DB.Transaction(func(tx *gorm.DB) error {
		var row assistantSessionRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND user_id = ?", assistantRecordID(id), userID).Take(&row).Error; err != nil {
			return err
		}
		item := decodeAssistantSession(row)
		var active assistantGenerationRow
		err := tx.Where("session_id = ? AND status = ?", row.ID, "running").Take(&active).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil && (len(generationID) == 0 || generationID[0] == "" || active.GenerationID != generationID[0] || active.CancelRequested) {
			return fmt.Errorf("Stop the current generation before switching modes")
		}
		if strings.TrimSpace(item.ProjectID) != strings.TrimSpace(projectID) {
			return ErrAssistantSessionProjectChanged
		}
		if mode == domain.AssistantModeWorkspace && item.WorkspaceRunID == "" && item.RunID == "" {
			return fmt.Errorf("Open a workspace first")
		}
		item.RuntimeMode = mode
		return tx.Model(&assistantSessionRow{}).Where("id = ? AND user_id = ?", row.ID, userID).Update("payload", encodeAssistantSession(item)).Error
	})
}
