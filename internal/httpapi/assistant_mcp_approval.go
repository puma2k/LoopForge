package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"agentflow/internal/domain"
)

var errMCPApprovalExpired = errors.New("This external MCP call already ended; approval expired and the operation was not executed")

func (h *agentToolGateway) waitForMCPWriteApproval(ctx context.Context, session *AgentToolSession, name string, call assistantMCPCall) error {
	if ctx.Value(legacyRunnerToolRequestKey{}) != nil {
		return errors.New("Upgrade the execution machine's Runner before using external MCP human approval")
	}
	if h.deps == nil || h.repo == nil || session.ctx == nil || session.ChatSessionID == "" || session.ChatOwnerID == 0 {
		return errors.New("External MCP writes need a valid session approval context")
	}
	generation := assistantControlScopeFrom(session.ctx).GenerationID
	if generation == "" || !session.nativeToolPhaseActive(ctx) {
		return errMCPApprovalExpired
	}
	if _, ok := h.lookupServer(session, call.Server); !ok {
		return errors.New("This session has no callable external MCP services")
	}

	// Only this waiting request can execute the call. Every transport retry
	// needs its own approval, and the browser never sends execution arguments.
	id, err := newAgentToolSessionToken()
	if err != nil {
		return fmt.Errorf("Cannot create external MCP approval id: %w", err)
	}
	input, err := json.Marshal(call)
	if err != nil {
		return fmt.Errorf("Invalid external MCP approval parameters: %w", err)
	}
	phase := nativeApprovalPhase(session.Token)
	shown, hiddenFields := redactNativeApprovalInputFields(input, session.User)
	summary := mcpServerName(h, session, call.Server) + " · " + name
	if len(hiddenFields) > 0 {
		// The approver must know the card does not show everything that will
		// be sent upstream.
		summary += fmt.Sprintf("(%d fields hidden: %s)", len(hiddenFields), truncateRunes(strings.Join(hiddenFields, ", "), 120))
	}
	item := domain.AssistantNativeApproval{
		ID:           id,
		GenerationID: generation,
		ActorID:      session.UserID,
		Tool:         name,
		Summary:      redactAgentToolResult(summary, session.User),
		Input:        shown,
	}
	if err := h.repo.CreateNativeApproval(session.ChatOwnerID, session.ChatSessionID, phase, item); err != nil {
		return fmt.Errorf("Cannot save external MCP approval request: %w", err)
	}
	defer func() {
		_ = h.repo.ReleaseNativeApproval(session.ChatOwnerID, session.ChatSessionID, generation, phase, id)
	}()

	wait, cancel := context.WithTimeout(ctx, nativeApprovalWait)
	defer cancel()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		if errors.Is(wait.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return errors.New("Approval wait timed out; external MCP operation was not executed")
		}
		if !session.nativeToolPhaseActive(wait) {
			return errMCPApprovalExpired
		}
		current, ok := h.repo.NativeApproval(session.ChatOwnerID, session.ChatSessionID, id)
		if !ok || current.GenerationID != generation {
			return errMCPApprovalExpired
		}
		switch current.Decision {
		case "allow":
			if !session.nativeToolPhaseActive(wait) {
				return errMCPApprovalExpired
			}
			return nil
		case "deny":
			return fmt.Errorf("The user rejected this external MCP write %s; it was not executed. Do not retry another way.", name)
		}
		select {
		case <-wait.Done():
		case <-ticker.C:
		}
	}
}
