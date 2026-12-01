package repo

import (
	"agentflow/internal/domain"
	"fmt"
	"slices"
)

// workflowRunNotificationEventsOK allows run-scope LOOP bindings that always
// include succeeded and may add cancelled / pr_opened (Discord NotifyEvents).
func workflowRunNotificationEventsOK(events []string) bool {
	if len(events) == 0 || len(events) > 3 {
		return false
	}
	if !slices.Contains(events, "succeeded") {
		return false
	}
	for _, e := range events {
		switch e {
		case "succeeded", "cancelled", "pr_opened":
		default:
			return false
		}
	}
	return true
}

func (r *CatalogRepo) validateWorkflowNotifications(w domain.WorkflowDefinition) error {
	runBots := map[string]bool{}
	if len(w.Notifications) > 1 {
		return fmt.Errorf("Configure only one notification Bot per LOOP")
	}
	if len(w.Notifications) > 0 {
		if w.ProjectID == "" || w.Shared || w.Generic {
			return fmt.Errorf("Notification bindings can only be saved on project-local flows; copy the shared template first")
		}
		if err := r.notifications.ValidateNotificationBindings(w.ProjectID, w.Notifications, false); err != nil {
			return err
		}
		for _, b := range w.Notifications {
			if b.Scope != "run" || !workflowRunNotificationEventsOK(b.Events) {
				return fmt.Errorf("LOOP notifications only support whole-LOOP completion")
			}
			runBots[b.BotID] = true
		}
	}
	for _, node := range w.Nodes {
		if len(node.Notifications) == 0 {
			continue
		}
		if node.Type != "agent" {
			return fmt.Errorf("Only Agent nodes can configure notifications")
		}
		if w.ProjectID == "" || w.Shared || w.Generic {
			return fmt.Errorf("Notification bindings can only be saved on project-local flows; copy the shared template first")
		}
		if err := r.notifications.ValidateNotificationBindings(w.ProjectID, node.Notifications, false); err != nil {
			return err
		}
		for _, binding := range node.Notifications {
			if binding.Scope == "run" {
				if runBots[binding.BotID] {
					return fmt.Errorf("Flow-scoped notifications for the same Bot can only be configured once")
				}
				runBots[binding.BotID] = true
			}
		}
	}
	return nil
}
