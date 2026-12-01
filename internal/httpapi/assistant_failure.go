package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/runtime"
)

var errAssistantMissingResult = errors.New("CLI did not return a non-empty answer in type=result")
var errAssistantExecutionUnavailable = errors.New("conversation execution machine unavailable")
var errAssistantRunnerAccessRevoked = errors.New("The session-bound execution machine is unavailable; open a new conversation or ask the machine binder to restore sharing")

func assistantCLIMaxTurns(text string) bool {
	text = strings.ToLower(strings.TrimSpace(text))
	return strings.HasPrefix(text, "max turns (") && strings.HasSuffix(text, ") exceeded")
}

// Some CLI failures are emitted as assistant text instead of type=result.
// Keep their terminal cause even when the process itself exits successfully.
func assistantCLIStreamFailure(line string) error {
	var event struct {
		Type    string          `json:"type"`
		Error   json.RawMessage `json:"error"`
		Message struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &event) != nil {
		return nil
	}
	if event.Type == "assistant" {
		for _, block := range event.Message.Content {
			if assistantCLIMaxTurns(block.Text) {
				return runtime.ErrMaxTurns
			}
		}
	}
	if event.Type == "error" {
		var message string
		if json.Unmarshal(event.Error, &message) != nil {
			var detail struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal(event.Error, &detail)
			message = detail.Message
		}
		if assistantCLIMaxTurns(message) {
			return runtime.ErrMaxTurns
		}
		if strings.TrimSpace(message) != "" {
			return errors.New(message)
		}
	}
	return nil
}

// Summaries use fixed wording; sanitized provider details are available in the
// diagnostic report instead of interpolating arbitrary stderr into the UI.
func assistantGenerationFailure(ctx context.Context, err error) (int, string) {
	failure := classifyAssistantFailure(ctx, err)
	status := http.StatusBadGateway
	switch failure.Code {
	case "EXECUTION_MACHINE_ACCESS_REVOKED":
		status = http.StatusForbidden
	case "SHARED_SESSION_BUSY":
		status = http.StatusConflict
	case "CONVERSATION_STATE_ERROR":
		status = http.StatusInternalServerError
	case "EXECUTION_MACHINE_UNAVAILABLE", "WORKSPACE_BOUND_ELSEWHERE", "WORKSPACE_REBOUND":
		status = http.StatusServiceUnavailable
	case "EXECUTION_CANCELLED", "EXECUTION_TIMEOUT":
		status = http.StatusGatewayTimeout
	}
	return status, failure.Message
}

func classifyAssistantFailure(ctx context.Context, err error) domain.AssistantFailure {
	f := domain.AssistantFailure{Code: "GENERATION_FAILED", Phase: "execution", Message: "AI assistant generation failed; see diagnostics for details", Suggestion: "Download diagnostics for an admin; check what already ran before retrying."}
	if err == nil {
		return f
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		f.Code, f.Message = "EXECUTION_TIMEOUT", "Generation canceled or timed out; please retry"
		return f
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		f.Code, f.Message = "EXECUTION_CANCELLED", "Generation canceled or timed out; please retry"
		return f
	}
	if errors.Is(err, runtime.ErrMaxTurns) || assistantCLIMaxTurns(err.Error()) {
		f.Code, f.Message = "EXECUTION_LIMIT", "The AI assistant hit the execution-turn limit and could not finish; please retry"
		return f
	}
	if errors.Is(err, errAssistantNativeBusy) {
		f.Code, f.Phase, f.Message, f.Suggestion = "SHARED_SESSION_BUSY", "setup", errAssistantNativeBusy.Error(), "Wait for the in-flight request to finish before sending another message."
		return f
	}
	var stateErr *runtime.ConversationStateError
	if errors.As(err, &stateErr) {
		f.Code, f.Phase, f.Message, f.Suggestion = "CONVERSATION_STATE_ERROR", "setup", stateErr.Error(), "Ask an admin to check the session path in the prompt."
		return f
	}
	if errors.Is(err, errAssistantRunnerAccessRevoked) {
		f.Code, f.Phase, f.Message, f.Suggestion = "EXECUTION_MACHINE_ACCESS_REVOKED", "setup", errAssistantRunnerAccessRevoked.Error(), ""
		return f
	}
	if errors.Is(err, errAssistantExecutionUnavailable) {
		f.Code, f.Phase, f.Message, f.Suggestion = "EXECUTION_MACHINE_UNAVAILABLE", "setup", "The session-bound execution machine is temporarily unavailable; wait for the original machine to recover and retry", "The session is pinned to the original execution machine; confirm that Runner is online and retry."
		return f
	}
	if errors.Is(err, engine.ErrConversationWorkspaceBound) {
		f.Code, f.Phase, f.Message, f.Suggestion = "WORKSPACE_BOUND_ELSEWHERE", "setup", "The workspace is still bound to another LoopForge instance; wait for that instance to recover and retry", "Confirm the instance holding this workspace is still online; if it is offline, retrying lets the current instance take over."
		return f
	}
	if errors.Is(err, engine.ErrConversationWorkspaceLost) {
		f.Code, f.Phase, f.Message, f.Suggestion = "WORKSPACE_REBOUND", "setup", engine.ErrConversationWorkspaceLost.Error(), "Please resend the previous message."
		return f
	}
	var missing assistantCLIMissingError
	if errors.As(err, &missing) {
		f.Code, f.Phase, f.Message = "CLI_NOT_INSTALLED", "setup", missing.Error()
		if runtime.OnDemandInstallable(missing.engine) {
			f.Suggestion = "This executor can be installed from chat; resend after install."
		}
		return f
	}
	// The process error usually carries the CLI's stderr tail. Classify the
	// error itself first so unrelated stderr words (an earlier retry warning,
	// sandbox notices) cannot outrank the real cause; stderr is the fallback.
	f, _ = classifyAssistantFailureParts(f, err)
	return f
}

// assistantFailureGeneric reports codes that only say "the CLI failed" and
// leave room for a more specific cause from stderr or structured events.
func assistantFailureGeneric(code string) bool {
	return code == "GENERATION_FAILED" || code == "CLI_EXIT_NONZERO" || code == "MISSING_RESULT"
}

// classifyAssistantFailureParts classifies the error text before its stderr
// tail first; specific reports whether that part alone named the cause.
func classifyAssistantFailureParts(f domain.AssistantFailure, err error) (domain.AssistantFailure, bool) {
	head, tail, _ := strings.Cut(err.Error(), "; stderr=")
	c := classifyAssistantFailureText(f, err, head)
	if !assistantFailureGeneric(c.Code) || tail == "" {
		return c, !assistantFailureGeneric(c.Code)
	}
	if t := classifyAssistantFailureText(f, err, tail); !assistantFailureGeneric(t.Code) {
		return t, false
	}
	return c, false
}

var assistantModelMissingRe = regexp.MustCompile("(?i)\\bmodel\\s+[`'\"]?[^\\s`'\"]*[`'\"]?\\s*(?:does not exist|not found|is not available)")

func classifyAssistantFailureText(f domain.AssistantFailure, err error, text string) domain.AssistantFailure {
	message := strings.ToLower(text)
	has := func(parts ...string) bool {
		for _, p := range parts {
			if strings.Contains(message, p) {
				return true
			}
		}
		return false
	}
	switch {
	case has("local login"):
		f.Code, f.Phase, f.Message, f.Suggestion = "RUNNER_LOGIN_REQUIRED", "setup", "CLI local login on the execution machine is unavailable; check CLI login on that machine", "Check CLI login under the system account that runs the Runner, or switch to personal credentials."
	case has("Upgrade execution machine to"):
		f.Code, f.Phase, f.Message, f.Suggestion = "EXECUTION_MACHINE_UPDATE_REQUIRED", "setup", "Execution machine version is too old; upgrade the Runner and retry", "Upgrade the Runner on the execution machine and retry."
	case has("insufficient_quota", "quota exceeded", "credit balance", "billing", "quota exceeded", "insufficient balance"):
		f.Code, f.Phase, f.Message, f.Suggestion = "QUOTA_EXCEEDED", "provider", "Model service quota exhausted; cannot continue generation", "Check the model service balance or quota."
	case has("rate limit", "rate_limit", "too many requests", "http 429", "status 429", "status code 429", "status=429"):
		f.Code, f.Phase, f.Message, f.Suggestion = "RATE_LIMITED", "provider", "Model service rate limited (429)", "Try again later, or check the model service rate-limit settings."
	case errors.Is(err, errAssistantCredentialRejected), has("unauthorized", "invalid api key", "invalid_api_key", "invalid token", "api key expired", "invalid credential", "http 401", "status 401", "status code 401", "status=401", "authentication_error"):
		f.Code, f.Phase, f.Message, f.Suggestion = "AUTHENTICATION_FAILED", "provider", "Model service credentials are invalid or expired; check personal settings and retry", "Check the API Key and Base URL for the CLI in use."
		var credential assistantCredentialError
		if errors.As(err, &credential) {
			f.Message = credential.Error()
		}
		if err == errAssistantCredentialRejected {
			f.Message = err.Error()
		}
	case has("forbidden", "http 403", "status 403", "status code 403", "status=403"):
		f.Code, f.Phase, f.Message, f.Suggestion = "PERMISSION_DENIED", "provider", "Model service denied access (403)", "Check the API Key permissions and model access scope."
	case has("context_length", "context window", "maximum context", "prompt is too long", "too many tokens"):
		f.Code, f.Phase, f.Message, f.Suggestion = "CONTEXT_LIMIT_EXCEEDED", "provider", "Conversation exceeds the model context limit", "Shorten the input, start a new conversation, or use a model with a larger context window."
	case has("model_not_found", "model not found", "unknown model", "model does not exist") || assistantModelMissingRe.MatchString(text):
		f.Code, f.Phase, f.Message, f.Suggestion = "MODEL_UNAVAILABLE", "provider", "Selected model does not exist or this account cannot use it", "Check the model name and access, or switch models."
	case has("upstream unavailable", "service unavailable", "bad gateway", "gateway timeout", "http 502", "http 503", "http 504", "status 502", "status 503", "status 504", "status code 502", "status code 503", "status code 504", "overloaded", "servers are currently busy"):
		f.Code, f.Phase, f.Message, f.Suggestion = "UPSTREAM_UNAVAILABLE", "provider", "Model service temporarily unavailable", "Try again later, or switch model services."
	case has("connection refused", "connection reset", "connection closed", "network interrupted", "network error", "network_error", "no such host", "dial tcp", "tls handshake", "tls: ", "i/o timeout", "broken pipe", "stream disconnected", "econnreset", "econnrefused", "unexpected eof"):
		f.Code, f.Phase, f.Message, f.Suggestion = "NETWORK_ERROR", "connection", "CLI lost connection to the model service", "Check the model service URL, network, and proxy settings."
	default:
		var exit *exec.ExitError
		var path *os.PathError
		switch {
		case errors.As(err, &path), errors.Is(err, exec.ErrNotFound):
			f.Code, f.Phase, f.Message, f.Suggestion = "CLI_START_FAILED", "setup", "CLI failed to start or initialize", "Ask an admin to check CLI install, directories, and file permissions."
		case errors.Is(err, errAssistantMissingResult):
			f.Code, f.Phase, f.Message = "MISSING_RESULT", "protocol", "AI assistant generation interrupted without a full answer; please retry"
		case errors.As(err, &exit), has("exit status"):
			f.Code, f.Message = "CLI_EXIT_NONZERO", "CLI exited abnormally without finishing this turn's reply"
		}
	}
	return f
}

// assistantGenerationFailedMessage is the generic generation failure. A CLI
// that was missing is reported separately, and a finished install replaces
// both that report and this generic text.
const assistantGenerationFailedMessage = "AI assistant generation failed; please retry later"
