package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"agentflow/internal/application"
	"agentflow/internal/domain"
	"agentflow/internal/mcpserver"
)

const mainBotBrowserPrefix = "workbench_browser_"

// errMainBotBrowserNoWorkspace keeps the ordinary conversation case
// actionable: the browser runs on an execution machine, which only exists once
// the conversation has a workspace.
var errMainBotBrowserNoWorkspace = errors.New("This conversation has no workspace yet, so the browser has no execution machine: call workbench_workspace_open first, then workbench_browser_navigate to open a page")

// mainBotBrowserRun is the run whose workspace hosts the browser: the task run
// of a task conversation, or the temporary workspace Main Bot opened in an
// ordinary conversation.
func mainBotBrowserRun(s *AgentToolSession) (string, error) {
	if len(mainBotBrowserTools(s)) == 0 {
		return "", errAgentToolForbidden
	}
	runID := strings.TrimSpace(s.workspaceRun())
	if runID == "" {
		return "", errMainBotBrowserNoWorkspace
	}
	return runID, nil
}

func mainBotBrowserTools(s *AgentToolSession) []agentToolDescriptor {
	if len(mainBotWorkspaceTools(s)) == 0 {
		return nil
	}
	descriptors := []struct{ name, description, schema string }{
		{"navigate", "Open a URL in this session/task's Agent browser (search by keyword when it is not a URL), or run back/forward/reload. Starts the browser automatically if needed; it runs on the same execution machine as the file workspace. Ordinary conversations must open a workspace with workbench_workspace_open first. Returns a snapshot of the loaded page.", `{"type":"object","properties":{"url":{"type":"string"},"action":{"type":"string","enum":["back","forward","reload"]}},"additionalProperties":false}`},
		{"snapshot", "Read the current page: URL, title, tabs, visible text, and interactive elements with refs (e.g. e12). Take a snapshot before click or type.", `{"type":"object","properties":{},"additionalProperties":false}`},
		{"click", "Click an element from the snapshot with a real mouse. Returns a new snapshot after the click (refs refresh).", `{"type":"object","properties":{"ref":{"type":"string"}},"required":["ref"],"additionalProperties":false}`},
		{"type", "Clear and type into the input from the snapshot; when submit=true, press Enter afterward. Returns a new snapshot.", `{"type":"object","properties":{"ref":{"type":"string"},"text":{"type":"string"},"submit":{"type":"boolean"}},"required":["ref","text"],"additionalProperties":false}`},
		{"press", "Press a key in the current focus: Enter, Tab, Escape, Backspace, Delete, Space, ArrowUp/Down/Left/Right, PageUp, PageDown, Home, End. Returns a new snapshot.", `{"type":"object","properties":{"key":{"type":"string"}},"required":["key"],"additionalProperties":false}`},
		{"screenshot", "Capture the current tab as an image to confirm layout, styling, or content a snapshot cannot express. Screenshots attach automatically under this turn's reply for the user (below the body; the last 4 per turn are kept). The user can also view and drive this browser live in the conversation sidebar's Browser tab: write the page address in the reply (file:///workspace/… or http://localhost:<port>/…); clicking opens it in that tab. Workspace files and http://localhost:<port> dev servers are proxied by the platform and rendered natively in the user's browser (openable in a new window; hot reload is not supported for the proxied dev server—ask the user to refresh after changes).", `{"type":"object","properties":{},"additionalProperties":false}`},
		{"tabs", "Manage tabs: list to list, switch to switch to tabId, new to create, close to close tabId (defaults to the current tab).", `{"type":"object","properties":{"action":{"type":"string","enum":["list","switch","new","close"]},"tabId":{"type":"string"}},"required":["action"],"additionalProperties":false}`},
	}
	out := make([]agentToolDescriptor, 0, len(descriptors))
	for _, d := range descriptors {
		out = append(out, agentToolDescriptor{Name: mainBotBrowserPrefix + d.name, Description: d.description, InputSchema: json.RawMessage(d.schema), Kind: "browser"})
	}
	return out
}

func mainBotBrowserRequest(name string, args map[string]any) (domain.BrowserRequest, error) {
	text := func(key string) string { v, _ := args[key].(string); return strings.TrimSpace(v) }
	req := domain.BrowserRequest{Ensure: true}
	switch strings.TrimPrefix(name, mainBotBrowserPrefix) {
	case "navigate":
		req.WithSnapshot = true
		switch action := text("action"); action {
		case "back", "forward", "reload":
			req.Operation = action
		case "":
			if req.URL = text("url"); req.URL == "" {
				return req, errors.New("Provide either url or action")
			}
			req.Operation = "navigate"
		default:
			return req, fmt.Errorf("Unsupported action %q", action)
		}
	case "snapshot", "screenshot":
		req.Operation = strings.TrimPrefix(name, mainBotBrowserPrefix)
	case "click":
		req.Operation, req.Ref = "click", text("ref")
	case "type":
		value, ok := args["text"].(string)
		if !ok {
			return req, errors.New("text must be a string")
		}
		submit, _ := args["submit"].(bool)
		req.Operation, req.Ref, req.Text, req.Submit = "type", text("ref"), value, submit
	case "press":
		req.Operation, req.Key = "press", text("key")
	case "tabs":
		switch text("action") {
		case "list":
			req.Operation = "status"
		case "switch":
			if req.TargetID = text("tabId"); req.TargetID == "" {
				return req, errors.New("switch requires tabId")
			}
			req.Operation, req.WithSnapshot = "activate", true
		case "new":
			req.Operation = "newTab"
		case "close":
			req.Operation, req.TargetID = "closeTab", text("tabId")
		default:
			return req, errors.New("action must be list, switch, new, or close")
		}
	default:
		return req, errAgentToolUnknown
	}
	return req, nil
}

func (h *agentToolGateway) callMainBotBrowser(ctx context.Context, s *AgentToolSession, name string, args map[string]any) (map[string]any, error) {
	releaseTurn := s.workspaceTurn.lockOperation()
	defer releaseTurn()
	runID, runErr := mainBotBrowserRun(s)
	if runErr != nil {
		if errors.Is(runErr, errMainBotBrowserNoWorkspace) {
			return mcpToolTextResult(runErr.Error(), true), nil
		}
		return nil, runErr
	}
	if run, ok := h.repo.RunState(runID); !ok || !h.mayUseWorkspace(s, run) {
		return nil, errAgentToolForbidden
	}
	req, err := mainBotBrowserRequest(name, args)
	if err != nil {
		return mcpToolTextResult(err.Error(), true), nil
	}
	ctx, _, release, err := h.mainBotWorkspaceLease(ctx, s, runID)
	if err != nil {
		return mcpToolTextResult(err.Error(), true), nil
	}
	defer release()
	ctx = context.WithValue(ctx, requestUserContextKey{}, domainUserToAuth(s.User))
	ctx = context.WithValue(ctx, mainBotWorkspaceKey{}, runID)
	result, err := (mcpserver.LocalInvoker{Handler: h.api}).Invoke(ctx, application.Operation{Method: "POST", Path: "/api/runs/{id}/browser"}, mcpserver.ToolInput{Path: map[string]string{"id": runID}, Body: req})
	if err != nil {
		return mcpToolTextResult(err.Error(), true), nil
	}
	var state domain.BrowserState
	actionErr := ""
	if result.Status == 409 {
		var conflict struct {
			Error string              `json:"error"`
			State domain.BrowserState `json:"state"`
		}
		_ = json.Unmarshal(result.Body, &conflict)
		state, actionErr = conflict.State, conflict.Error
	} else if result.Status < 200 || result.Status >= 300 {
		return mcpToolTextResult(strings.TrimSpace(string(result.Body)), true), nil
	} else if err := json.Unmarshal(result.Body, &state); err != nil {
		return nil, err
	}
	if !state.Available {
		reason := state.Reason
		if reason == "" {
			reason = "Agent browser unavailable"
		}
		return mcpToolTextResult(reason, true), nil
	}
	summary := redactAgentToolResult(formatBrowserState(state, actionErr), s.User)
	if req.Operation == "screenshot" && state.Frame != "" && actionErr == "" {
		// The image block only reaches the model; keep a copy for the reply so
		// the user sees the same frame the answer talks about.
		if data, err := base64.StdEncoding.DecodeString(state.Frame); err == nil && len(data) > 0 && len(data) <= 8<<20 {
			if mimeType := http.DetectContentType(data); strings.HasPrefix(mimeType, "image/") {
				s.addReplyScreenshot(mimeType, data)
				summary += "\n\nThis screenshot attaches automatically under this turn's reply (below the body) so the user can see it."
			}
		}
		return map[string]any{"content": []map[string]any{
			{"type": "text", "text": summary},
			{"type": "image", "mimeType": "image/jpeg", "data": state.Frame},
		}}, nil
	}
	return mcpToolTextResult(summary, actionErr != ""), nil
}

// formatBrowserState renders the page for a language model: tabs, then the
// interactive elements it can address by ref, then the visible text.
func formatBrowserState(state domain.BrowserState, actionErr string) string {
	var b strings.Builder
	if actionErr != "" {
		b.WriteString("Operation failed: " + actionErr + "\n\n")
	}
	b.WriteString("URL: " + state.URL + "\nTitle: " + state.Title + "\n")
	if len(state.Tabs) > 1 {
		b.WriteString("\nTabs:\n")
		for _, tab := range state.Tabs {
			mark := "  "
			if tab.Active {
				mark = "* "
			}
			fmt.Fprintf(&b, "%s%s %q %s\n", mark, tab.ID, tab.Title, tab.URL)
		}
	}
	snap := state.Snapshot
	if snap == nil {
		return b.String()
	}
	if len(snap.Elements) > 0 {
		b.WriteString("\nInteractive elements:\n")
		for _, el := range snap.Elements {
			fmt.Fprintf(&b, "[%s] %s %q", el.Ref, el.Role, el.Name)
			if el.Value != "" {
				fmt.Fprintf(&b, " value=%q", el.Value)
			}
			if el.Checked {
				b.WriteString(" checked")
			}
			if el.Disabled {
				b.WriteString(" disabled")
			}
			b.WriteByte('\n')
		}
	}
	b.WriteString("\nPage text:\n" + snap.Text + "\n")
	if snap.Truncated {
		b.WriteString("…(page text truncated; scroll or click and take a new snapshot)\n")
	}
	return b.String()
}
