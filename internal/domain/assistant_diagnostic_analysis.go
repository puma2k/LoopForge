package domain

import (
	"fmt"
	"strings"
)

// AnalyzeAssistantDiagnostics is deterministic and works on an exported file
// without database access. It separates terminal facts from unknown causes.
func AnalyzeAssistantDiagnostics(d *AssistantDiagnostics) {
	if d == nil || d.Version < 2 {
		return
	}
	a := &AssistantDiagnosticAssessment{Outcome: "undetermined", Summary: "Current evidence is insufficient to confirm the failure cause"}
	d.Assessment = a
	d.Coverage = []string{
		"Collected platform lifecycle, CLI process state, native error metadata, and tool-call status; content is redacted limited snippets.",
		"Did not collect prompts, thinking bodies, tool arguments, successful tool outputs, full stdout, environment variables, or credentials.",
		"Internal network waits, deadlocks, or upstream account state not exposed by the CLI cannot be confirmed from this file.",
	}
	requestIDs := map[string]bool{}
	traceIDs := map[string]bool{}
	pending := analyzeDiagnosticTools(d, a, requestIDs, traceIDs)
	hasEarlyError := false
	for i := range d.Attempts {
		attempt := &d.Attempts[i]
		if attempt.CLIVersion == "" {
			a.Unknowns = appendUniqueDiagnostic(a.Unknowns, "CLI version was not collected.")
		}
		if attempt.ExitCode != nil {
			a.Evidence = append(a.Evidence, fmt.Sprintf("Call %s process exit code %d, protocol result %s", attempt.ID, *attempt.ExitCode, attempt.Status))
		}
		if attempt.FirstError != nil {
			hasEarlyError = true
			desc := attempt.FirstError.Kind
			if attempt.FirstError.StatusCode > 0 {
				desc = fmt.Sprintf("%s (HTTP %d)", desc, attempt.FirstError.StatusCode)
			}
			if attempt.FirstError.RequestID != "" {
				requestIDs[attempt.FirstError.RequestID] = true
			}
			if attempt.FirstError.TraceID != "" {
				traceIDs[attempt.FirstError.TraceID] = true
			}
			a.Evidence = append(a.Evidence, fmt.Sprintf("Call %s first captured exception event: %s", attempt.ID, desc))
		}
		if p := attempt.Process; p != nil {
			if p.State == "start_failed" {
				a.Evidence = append(a.Evidence, fmt.Sprintf("Call %s CLI process failed to start", attempt.ID))
			}
			if p.Signal != "" {
				a.Evidence = append(a.Evidence, "Call "+attempt.ID+" received process signal "+p.Signal)
				a.Unknowns = appendUniqueDiagnostic(a.Unknowns, "A process signal alone cannot prove OOM, admin action, or host failure.")
			}
			if (p.State == "running" || p.State == "unknown_after_interruption") && d.Status != "running" {
				p.State = "unknown_after_interruption"
				a.Evidence = append(a.Evidence, fmt.Sprintf("Call %s was still running when the platform record ended; no process exit event was received", attempt.ID))
			}
			if (d.Status == "running" || d.Status == "cancelled" || d.Status == "interrupted") && p.State != "start_failed" && p.StdoutLines == 0 && p.StderrLines == 0 {
				a.Evidence = append(a.Evidence, fmt.Sprintf("Call %s CLI process started (PID %d) but produced no stdout/stderr yet", attempt.ID, p.PID))
			}
		}
		for _, e := range attempt.Events {
			if e.RequestID != "" {
				requestIDs[e.RequestID] = true
			}
			if e.TraceID != "" {
				traceIDs[e.TraceID] = true
			}
		}
	}
	if d.Termination != nil {
		switch d.Termination.Code {
		case "USER_CANCELLED":
			a.Outcome = "cancelled_by_user"
			if hasEarlyError {
				a.Evidence = append(a.Evidence, "A CLI or upstream error was captured before the user stop (see firstError); it may explain the long wait")
			}
		case "USER_STEER":
			a.Outcome = "redirected_by_user"
		default:
			a.Outcome = "termination_recorded"
		}
		a.Summary = d.Termination.Message
		a.Evidence = append(a.Evidence, "Platform termination reason: "+d.Termination.Code)
		if d.Termination.Code == "CHECKPOINT_LOST" {
			if d.LastCheckpointAt != nil {
				a.Evidence = append(a.Evidence, "Last run-instance heartbeat at: "+d.LastCheckpointAt.UTC().Format("2006-01-02T15:04:05Z"))
			}
			a.Unknowns = appendUniqueDiagnostic(a.Unknowns, "Only confirms the platform stopped saving execution state; this record alone cannot distinguish process crash, service restart, OOM, or DB write interruption.")
			a.NextSteps = appendUniqueDiagnostic(a.NextSteps, "Query platform and host logs by environment.instanceId, generationId, and lastCheckpointAt.")
		}
	} else {
		switch d.Status {
		case "completed":
			a.Outcome, a.Summary = "completed", "This turn completed; CLI warnings and recovered tool errors are kept for troubleshooting"
		case "running":
			a.Outcome, a.Summary = "pending", "This turn has not finished; the current file is a live execution snapshot"
			if pending == 0 {
				a.Unknowns = appendUniqueDiagnostic(a.Unknowns, "No in-flight tool observed; lack of output alone cannot distinguish model reasoning wait, network wait, or CLI internal blocking.")
			}
		case "failed":
			if d.Failure != nil {
				a.Summary = d.Failure.Message
				a.Evidence = append(a.Evidence, "Failure phase: "+d.Failure.Phase+"; category: "+d.Failure.Code)
				if d.Failure.Code != "GENERATION_FAILED" && d.Failure.Code != "CLI_EXIT_NONZERO" && d.Failure.Code != "MISSING_RESULT" {
					a.Outcome = "failure_observed"
				}
				switch d.Failure.Code {
				case "AUTHENTICATION_FAILED", "PERMISSION_DENIED", "RATE_LIMITED", "QUOTA_EXCEEDED", "UPSTREAM_UNAVAILABLE":
					a.Unknowns = appendUniqueDiagnostic(a.Unknowns, "Upstream rejection or service error was observed; account config, rate limits, and internal service causes need upstream logs.")
				case "NETWORK_ERROR":
					a.Unknowns = appendUniqueDiagnostic(a.Unknowns, "The specific network hop or proxy cause of the connection failure was not exposed by the CLI.")
				case "CLI_EXIT_NONZERO", "MISSING_RESULT", "GENERATION_FAILED":
					a.Unknowns = appendUniqueDiagnostic(a.Unknowns, "The current error confirms execution failure but is not enough alone to determine the CLI-internal root cause.")
				}
			}
		case "interrupted", "cancelled":
			a.Unknowns = appendUniqueDiagnostic(a.Unknowns, "No clear termination initiator was recorded; cannot treat this as a user-initiated stop.")
		}
	}
	if len(requestIDs) > 0 {
		a.NextSteps = appendUniqueDiagnostic(a.NextSteps, "Record contains a real requestId that can correlate upstream model or gateway logs.")
	}
	if len(traceIDs) > 0 {
		a.NextSteps = appendUniqueDiagnostic(a.NextSteps, "Record contains a real traceId that can correlate distributed tracing logs.")
	}
	if d.Status != "completed" && d.Environment != nil && d.Environment.InstanceID != "" {
		a.NextSteps = appendUniqueDiagnostic(a.NextSteps, fmt.Sprintf("Search platform server logs for diagnostic=%s and instance=%s to inspect the full backend record.", d.GenerationID, d.Environment.InstanceID))
	}
	if d.Truncated {
		a.Unknowns = appendUniqueDiagnostic(a.Unknowns, "Some evidence was truncated at the limit; first error, opening snippets, and recent records were kept separately; see dropped for counts.")
	}
	if len(a.Unknowns) > 0 && d.Status != "completed" {
		a.NextSteps = appendUniqueDiagnostic(a.NextSteps, "Inspect firstError, failed/incomplete tools, termination, and timeline first; treat unconfirmed items as unknowns.")
	}
}

// analyzeDiagnosticTools records tool failure and unfinished-tool evidence,
// collects tool request/trace IDs and returns the number of pending tools.
// Tools still running after the generation stopped are marked unfinished.
func analyzeDiagnosticTools(d *AssistantDiagnostics, a *AssistantDiagnosticAssessment, requestIDs, traceIDs map[string]bool) int {
	toolFailures, pending := 0, 0
	firstFailedTool := ""
	for i := range d.Tools {
		t := &d.Tools[i]
		if t.Status == "failed" {
			toolFailures++
			if firstFailedTool == "" {
				firstFailedTool = fmt.Sprintf("%s (source: %s)", t.Name, t.Source)
			}
		}
		if t.Status == "running" || t.Status == "unfinished" {
			if d.Status != "running" {
				t.Status = "unfinished"
			}
			pending++
			a.Evidence = append(a.Evidence, fmt.Sprintf("Tool %s (%s, source: %s) has a start record but no end record", t.Name, t.ID, t.Source))
		}
		if t.RequestID != "" {
			requestIDs[t.RequestID] = true
		}
		if t.TraceID != "" {
			traceIDs[t.TraceID] = true
		}
	}
	if toolFailures > 0 {
		a.Evidence = append(a.Evidence, fmt.Sprintf("Recorded %d tool failures (first: %s); a tool error alone is not the same as whole-turn generation failure", toolFailures, firstFailedTool))
	}
	return pending
}

func appendUniqueDiagnostic(items []string, value string) []string {
	for _, item := range items {
		if strings.EqualFold(item, value) {
			return items
		}
	}
	return append(items, value)
}
