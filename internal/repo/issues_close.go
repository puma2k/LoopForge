package repo

import (
	"agentflow/internal/domain"
	"errors"
	"strings"
)

var ErrIssueCloseBusy = errors.New("Requirement is clarifying or running a LOOP; stop it before closing")

// CloseIssue belongs to the issue domain and must not close active work.
func (r *IssuesRepo) CloseIssue(issueID string) (domain.Issue, error) {
	return r.PatchIssue(strings.TrimSpace(issueID), func(issue *domain.Issue) error {
		allowed, err := r.IssueClosureAllowed([]domain.Issue{*issue})
		if err != nil {
			return err
		}
		if !allowed[issue.ID] {
			return ErrIssueCloseBusy
		}
		issue.Status = "closed"
		issue.CloseSource = "manual"
		issue.AutomationState = "ignored"
		return nil
	})
}
