package domain

import "strings"

const (
	ClarificationInProgress = "in_progress"
	ClarificationReady      = "ready"
	ClarificationNeedsUser  = "needs_user"
	ClarificationAnalyzing  = "analyzing"
	ClarificationKickoff    = "First review this work item's description and related code, then tell me which critical information is still missing."
)

// ShouldResumeClarification reports whether the server should resume an AI
// clarification round without a browser. Clarification is always started by
// the user; only a round that crashed mid-analysis is picked up again.
func ShouldResumeClarification(issue Issue) bool {
	return strings.TrimSpace(issue.ID) != "" && issue.Clarification.Status == ClarificationAnalyzing
}
