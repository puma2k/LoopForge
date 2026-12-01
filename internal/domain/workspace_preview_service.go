package domain

import (
	"errors"
	"regexp"
	"strings"
)

var workspacePreviewServiceName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// WorkspacePreviewServiceRequest controls a named development server in the
// current workspace's sandbox. Command is only supplied when starting it.
type WorkspacePreviewServiceRequest struct {
	Operation string `json:"operation"`
	Name      string `json:"name"`
	Command   string `json:"command,omitempty"`
}

type WorkspacePreviewServiceState struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

func (r WorkspacePreviewServiceRequest) Validate() error {
	if !workspacePreviewServiceName.MatchString(r.Name) {
		return errors.New("Service name must be 1–64 lowercase letters, digits, or hyphens, and start with a letter or digit")
	}
	switch r.Operation {
	case "start":
		if strings.TrimSpace(r.Command) == "" || len(r.Command) > 16<<10 || strings.ContainsRune(r.Command, 0) {
			return errors.New("Starting a preview requires a valid foreground command (max 16 KiB)")
		}
	case "status", "stop":
		if r.Command != "" {
			return errors.New("Only start may specify a launch command")
		}
	default:
		return errors.New("Preview service action must be start, status, or stop")
	}
	return nil
}
