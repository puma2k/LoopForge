package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

func (h *assistantHandlers) nativeApprovals(c *gin.Context) {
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
	if c.Request.Method == "GET" {
		stored, _ := h.repo.User(user.ID)
		items := h.repo.PendingNativeApprovals(owner, c.Param("id"))
		items = slices.DeleteFunc(items, func(item domain.AssistantNativeApproval) bool { return item.ActorID != user.ID })
		for i := range items {
			items[i].Input = redactNativeApprovalInput(items[i].Input, stored)
		}
		c.JSON(200, items)
		return
	}
	var body struct {
		Decision string `json:"decision"`
	}
	if !decode(c, &body) {
		return
	}
	item, ok := h.repo.NativeApproval(owner, c.Param("id"), c.Param("approvalId"))
	if !ok {
		c.JSON(404, gin.H{"error": "Approval not found"})
		return
	}
	if item.GenerationID != "" {
		g, ok := h.readGeneration(owner, c.Param("id"))
		if !ok || g.ID != item.GenerationID || g.Status != "running" || g.CancelRequested {
			c.JSON(409, gin.H{"error": "This turn ended; approval expired"})
			return
		}
	}
	if err = h.repo.DecideNativeApproval(owner, user.ID, c.Param("id"), item.ID, body.Decision); err != nil {
		c.JSON(409, gin.H{"error": err.Error()})
		return
	}
	c.JSON(200, gin.H{"decision": body.Decision})
}

// redactNativeApprovalInput redacts each decoded string of the input. Text
// redaction over the encoded JSON can cut an escape such as \" and leave the
// card with invalid JSON, which renders as an empty response.
func redactNativeApprovalInput(raw json.RawMessage, user domain.User) json.RawMessage {
	out, _ := redactNativeApprovalInputFields(raw, user)
	return out
}

// redactNativeApprovalInputFields also returns the fields hidden as a whole,
// so the card can tell the approver what it does not show.
func redactNativeApprovalInputFields(raw json.RawMessage, user domain.User) (json.RawMessage, []string) {
	hidden := json.RawMessage(`"[redacted]"`)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return hidden, nil
	}
	var fields []string
	out, err := json.Marshal(redactJSONStrings(value, user, "", &fields))
	if err != nil {
		return hidden, nil
	}
	slices.Sort(fields)
	return out, fields
}

// secretFieldSuffixes match a normalized key (lower case, without -, _, . and
// spaces): apiToken, PRIVATE-TOKEN, x-api-key, client_secret, refresh_token...
// Counters such as max_tokens or tokenCount stay visible.
var secretFieldSuffixes = []string{"token", "secret", "password", "passwd", "passphrase", "apikey", "accesskey", "secretkey", "privatekey", "credential", "credentials", "authorization", "cookie", "sessionid"}

func secretFieldName(key string) bool {
	normalized := strings.Map(func(r rune) rune {
		switch r {
		case '-', '_', '.', ' ':
			return -1
		}
		return unicode.ToLower(r)
	}, key)
	if normalized == "" {
		return false
	}
	for _, suffix := range secretFieldSuffixes {
		if strings.HasSuffix(normalized, suffix) {
			return true
		}
	}
	return false
}

// secretValuePatterns find credentials inside any string, whatever the key:
// bearer tokens, GitHub/GitLab/Slack/OpenAI/AWS keys, JWTs and PEM keys.
var secretValuePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(bearer|basic|token)\s+[A-Za-z0-9._~+/=-]{8,}`),
	regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})`),
	regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`),
	regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`),
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----|$)`),
}

func redactSecretValues(text string) string {
	for _, pattern := range secretValuePatterns {
		text = pattern.ReplaceAllString(text, "[redacted]")
	}
	return text
}

func redactJSONStrings(value any, user domain.User, path string, hidden *[]string) any {
	switch v := value.(type) {
	case string:
		return redactSecretValues(redactAgentToolResult(v, user))
	case []any:
		for i := range v {
			v[i] = redactJSONStrings(v[i], user, fmt.Sprintf("%s[%d]", path, i), hidden)
		}
	case map[string]any:
		for key := range v {
			field := key
			if path != "" {
				field = path + "." + key
			}
			switch child := v[key].(type) {
			case map[string]any, []any:
				// Containers such as headers or credentials may carry the
				// payload itself: only their secret fields are hidden.
				v[key] = redactJSONStrings(child, user, field, hidden)
			default:
				if secretFieldName(key) && child != nil && child != "" {
					v[key] = "[redacted]"
					*hidden = append(*hidden, field)
				} else {
					v[key] = redactJSONStrings(child, user, field, hidden)
				}
			}
		}
	}
	return value
}

// Native callbacks poll this private RPC. Each callback keeps one invocation
// ID across transport retries, so reconnects neither create another approval
// nor change the exact action being approved.
type nativeToolApprovalResult struct {
	Allow   bool   `json:"allow"`
	Pending bool   `json:"pending,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

func nativeApprovalPhase(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (h *agentToolGateway) approveNativeTool(ctx context.Context, s *AgentToolSession, raw json.RawMessage) nativeToolApprovalResult {
	deny := func(reason string) nativeToolApprovalResult { return nativeToolApprovalResult{Reason: reason} }
	var action struct {
		ID    string          `json:"id"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	if len(raw) > 256<<10 || json.Unmarshal(raw, &action) != nil || strings.TrimSpace(action.Name) == "" || len(action.ID) > 128 {
		return deny("Invalid native tool approval parameters")
	}
	if !h.nativeToolTurnActive(ctx, s) {
		return deny("Session is stopping or handing off; end this phase")
	}
	if h.nativeGatewayTool(ctx, s, action.Name, action.Input) {
		return nativeToolApprovalResult{Allow: true}
	}
	switch strings.ToLower(action.Name) {
	case "skill", "read", "read_file", "readfile", "glob", "grep", "list", "ls", "list_directory", "list_resources", "view_image", "readmediafile", "todowrite", "todo_read", "todoread":
		return nativeToolApprovalResult{Allow: true}
	}
	if s.RuntimeMode != domain.AssistantModeWorkspace {
		return deny("Platform mode disables native command and write tools; open a workspace first")
	}
	// Files and commands inside the sandbox run in every approval mode. Only
	// commands that write to outside systems follow the approval mode.
	label, external := nativeExternalWrite(action.Input)
	if !external {
		return nativeToolApprovalResult{Allow: true}
	}
	var compact bytes.Buffer
	if json.Compact(&compact, action.Input) != nil {
		return deny("Invalid native tool approval parameters")
	}
	action.Input = compact.Bytes()
	generation := ""
	if s.ctx != nil {
		generation = assistantControlScopeFrom(s.ctx).GenerationID
	}
	phase := nativeApprovalPhase(s.Token)
	id := nativeApprovalPhase(s.Token + "/" + action.ID)
	// Resolve an existing exact invocation before considering the policy again.
	// A declined request must not turn into a new permit on the next poll.
	if h.repo != nil && action.ID != "" {
		if old, ok := h.repo.NativeApproval(s.ChatOwnerID, s.ChatSessionID, id); ok {
			if old.GenerationID != generation || old.ActorID != s.UserID || old.Tool != action.Name || old.InputDigest != nativeApprovalPhase(string(action.Input)) {
				return deny("Approval call id already used by another operation")
			}
			switch old.Decision {
			case "allow":
				return nativeToolApprovalResult{Allow: true}
			case "deny":
				return deny("The user rejected this external write; do not retry another way—ask how they want to proceed")
			}
			if time.Since(old.CreatedAt) > nativeApprovalWait {
				_ = h.repo.DecideNativeApproval(s.ChatOwnerID, old.ActorID, s.ChatSessionID, old.ID, "deny")
				return deny("Timed out waiting for user approval; the operation was not executed. Tell the user what needs approval and retry after they reply")
			}
			return nativeToolApprovalResult{Pending: true}
		}
	}
	if s.ExecMode.AutoWrite && !s.ExecMode.ReviewWrites {
		return nativeToolApprovalResult{Allow: true}
	}
	if s.ExecMode.ReviewWrites {
		// Assisted mode decides with the reviewer alone: allow or deny, never
		// a card for the speaker. The review outlives one hook request (20s),
		// so it runs in the background and the hook polls for the verdict.
		if action.ID == "" {
			return deny("Missing approval call id")
		}
		review, done, ok := s.nativeReview(ctx, nativeReviewPoll, id, nativeApprovalPhase(string(action.Input)), func(reviewCtx context.Context) assistantApprovalReview {
			args := map[string]any{"tool": action.Name, "input": action.Input, "runId": s.workspaceRun()}
			return reviewAssistantAction(withApprovalActionSource(withAssistantApprovalReviewer(reviewCtx, s.approvalReviewer), approvalSourceNativeCommand), "native_"+action.Name, "workspace command ("+label+"), writes outside the sandbox", args)
		})
		switch {
		case !ok:
			return deny("Approval call id already used by another operation")
		case !done:
			return nativeToolApprovalResult{Pending: true}
		case review.allows():
			if !h.nativeToolTurnActive(ctx, s) {
				return deny("This turn ended; approval expired")
			}
			return nativeToolApprovalResult{Allow: true, Reason: review.Rationale}
		default:
			return deny(nativeReviewRefusal(review))
		}
	}
	// Ask the speaker; the hook polls until they decide or the turn ends.
	if h.repo == nil || s.ChatSessionID == "" || s.ChatOwnerID == 0 || generation == "" || action.ID == "" {
		return deny("Missing approval context or call id")
	}
	item := domain.AssistantNativeApproval{ID: id, GenerationID: generation, ActorID: s.UserID, Tool: action.Name, Summary: label, Input: action.Input}
	if err := h.repo.CreateNativeApproval(s.ChatOwnerID, s.ChatSessionID, phase, item); err != nil {
		return deny("Cannot save approval request")
	}
	if !h.nativeToolTurnActive(ctx, s) {
		_ = h.repo.ReleaseNativeApprovals(s.ChatOwnerID, s.ChatSessionID, generation, phase)
		return deny("This phase ended; approval expired")
	}
	if s.Notify != nil {
		s.Notify("native_approval", map[string]string{"id": item.ID})
	}
	return nativeToolApprovalResult{Pending: true}
}

// nativeReviewRefusal tells the agent why assisted mode declined a command.
// The reviewer's own texts for an unavailable review still mention a manual
// confirmation used by platform drafts; native commands have none.
func nativeReviewRefusal(review assistantApprovalReview) string {
	reason := strings.TrimSpace(review.Rationale)
	if review.Outcome != "allow" && review.Outcome != "deny" {
		if reason != "" && !strings.Contains(reason, "manual confirm") {
			return "Approve for me: automatic review temporarily unavailable (" + reason + "), this external write was denied and not executed; tell the user what needs to run, do not retry another way"
		}
		return "Approve for me: automatic review is temporarily unavailable; this external write was denied and not executed. Tell the user what needs to run; do not retry another way"
	}
	if reason == "" {
		reason = "review denied"
	}
	return "Approve for me: review denied this external write (" + reason + "); the operation was not executed—do not retry another way; tell the user why first"
}

// nativeReviewBudget bounds one background review. The reviewer stops at 5
// minutes itself; the extra margin covers CLI teardown and stays below the
// hook's 570-second hard ceiling.
const nativeReviewBudget = assistantApprovalMaxTimeout + 15*time.Second

// nativeReviewPoll is how long one hook request waits for the verdict before
// answering pending, below the hook's 20-second request timeout.
const nativeReviewPoll = 10 * time.Second

// nativeApprovalWait bounds how long a command waits for the speaker. It
// stays below Kimi's 600-second hook cap, past which Kimi runs the tool.
const nativeApprovalWait = 9 * time.Minute

// Native hooks see the CLI's local MCP name, not necessarily the wire name.
// Permit only the session gateway's aliases/wrappers here; tools/call still
// checks the current catalog, token, mode and concrete action permissions.
func (h *agentToolGateway) nativeGatewayTool(ctx context.Context, s *AgentToolSession, name string, input json.RawMessage) bool {
	for _, prefix := range []string{"mcp__" + agentToolSessionMCPName + "__", agentToolSessionMCPName + "_"} {
		if strings.HasPrefix(name, prefix) && len(name) > len(prefix) {
			return true
		}
	}
	var args struct {
		ServerName string `json:"ServerName"`
		ToolName   string `json:"ToolName"`
		Namespace  string `json:"namespace"`
		Server     string `json:"server"`
	}
	if strings.HasPrefix(name, "MCP:") {
		// Cursor's generic hook exposes MCP:<wire tool name>. Its native
		// tools never use this prefix; match the session catalog exactly.
		_, ok := lookupAgentTool(h.buildCatalog(ctx, s), strings.TrimPrefix(name, "MCP:"))
		return ok
	}
	if json.Unmarshal(input, &args) != nil {
		return false
	}
	server := args.Namespace
	if server == "" {
		server = args.Server
	}
	if args.Server != "" && args.Server != server {
		return false
	}
	switch name {
	case "call_mcp_tool": // Agy
		return args.ServerName == agentToolSessionMCPName && args.ToolName != ""
	case "CallMcpTool", "CallDynamicTool": // Cursor
		return server == agentToolSessionMCPName && args.ToolName != ""
	case "GetMcpTools", "GetDynamicTools":
		return server == agentToolSessionMCPName
	default:
		return false
	}
}

func (s *AgentToolSession) nativeToolPhaseActive(ctx context.Context) bool {
	return ctx.Err() == nil && !s.nativePhaseClosed.Load() && !s.closed.Load() && !s.expired(time.Now()) && s.requestedMode() == ""
}

func (h *agentToolGateway) nativeToolTurnActive(ctx context.Context, s *AgentToolSession) bool {
	if !s.nativeToolPhaseActive(ctx) {
		return false
	}
	if s.ctx == nil {
		return true
	}
	generation := assistantControlScopeFrom(s.ctx).GenerationID
	if generation == "" {
		return true
	}
	if h.repo == nil {
		return false
	}
	current, ok := readAssistantGeneration(h.repo, s.ChatOwnerID, s.ChatSessionID)
	return ok && current.ID == generation && current.Status == "running" && !current.CancelRequested
}
