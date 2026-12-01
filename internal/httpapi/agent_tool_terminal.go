package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"agentflow/internal/domain"
)

const (
	agentToolMaxQuestions   = 12
	agentToolMaxOptions     = 10
	agentToolMaxQuestionLen = 500
	agentToolMaxOptionLen   = 200
	agentToolMaxSummaryLen  = 4000
	agentToolMaxMessageLen  = 20000
	agentToolMaxPayload     = 256 << 10
	agentToolMaxDrafts      = assistantMaxBatch
)

const (
	submitClarificationTool      = "submit_clarification"
	submitAssistantReplyTool     = "submit_assistant_reply"
	submitNotificationReportTool = "submit_notification_report"
)

func terminalToolDescriptors(mode AgentToolMode, exec assistantExecMode) []agentToolDescriptor {
	switch mode {
	case AgentToolReport:
		schema, _ := json.Marshal(map[string]any{"type": "object", "additionalProperties": false, "required": []string{"body"}, "properties": map[string]any{
			"title": map[string]any{"type": "string", "maxLength": 200}, "summary": map[string]any{"type": "string", "maxLength": 4000}, "body": map[string]any{"type": "string", "minLength": 1, "maxLength": 20000},
		}})
		return []agentToolDescriptor{{Name: submitNotificationReportTool, Description: "Submit the overall results report of this LOOP. body is required, Markdown can be used; only the provided information will be summarized. If the verification fails, correct the parameters and resubmit. If successful, the round ends.", InputSchema: schema, Kind: "terminal", Terminal: true, UpstreamName: submitNotificationReportTool}}
	case AgentToolClarify:
		schema, _ := json.Marshal(submitClarificationSchema())
		return []agentToolDescriptor{{
			Name:         submitClarificationTool,
			Description:  "Call this tool to submit this round of clarification conclusions. A summary is provided when ready=true; otherwise the specific problem must be provided and the gap cannot be just described in the summary. Multiple-choice questions provide at least two different options; when users are required to fill in path, quantity, etc., set freeText=true and options=[]. When the verification fails, the parameters are corrected and the call is called again. The current round ends only when the submission is successful.",
			InputSchema:  schema,
			Kind:         "terminal",
			Terminal:     true,
			UpstreamName: submitClarificationTool,
		}}
	case AgentToolAssistant:
		schema, _ := json.Marshal(submitAssistantReplySchema(exec))
		return []agentToolDescriptor{{
			Name:         submitAssistantReplyTool,
			Description:  submitAssistantReplyDescription(exec),
			InputSchema:  schema,
			Kind:         "terminal",
			Terminal:     true,
			UpstreamName: submitAssistantReplyTool,
		}}
	default:
		return nil
	}
}

// submitAssistantReplyDescription describes the purpose of drafts by session execution mode:
// confirm means all drafts will be used; assisted means no drafts will be used for final review by AI; auto means no drafts will be used at all.
// The tool description is a key signal for whether the model chooses to write directly or submit a draft. It must be consistent with the gateway's
// The write interception policy is consistent.
func submitAssistantReplyDescription(exec assistantExecMode) string {
	switch {
	case exec.ReviewWrites:
		return "This tool is only used to submit drafts to be confirmed, and this round will end immediately upon success. Currently, it is the help-me-approval mode. The platform writing tool directly calls and the independent AI review directly decides whether to release or reject without manual approval. Do not call this tool. After completing the operation or receiving rejection, directly summarize the results or explain the reasons to the user in natural language."
	case exec.AutoWrite && !exec.ConfirmDangerous:
		return "This tool is only used to submit drafts to be confirmed, and this round will end immediately upon success. It is currently in full permission mode, and the platform writing tool has been authorized to directly call and execute; after completing all operations, use natural language to summarize the actual results. Do not call this tool, and do not accept empty drafts or progress placeholder replies."
	case exec.AutoWrite && exec.ConfirmDangerous:
		return "Only use this tool to submit a draft that needs to be confirmed, and this round will end immediately upon success. The saved class platform writing tool will take effect if directly called; only dangerous writes (deleted/published/distributed/started) intercepted by the platform will be put into drafts (maximum 1 per round, with complete parameters, deleting classes must first self-check the reference and carry the target id) for user confirmation. message summarizes actual results and pending actions. Empty drafts or progress placeholder replies will not be accepted; in other cases, reply in natural language and continue to complete the user request."
	default:
		return "Only use this tool to submit a draft that needs to be confirmed, and this round will end immediately upon success. When you need to write to the platform, put the operation into drafts (maximum 1 draft per round, use read-only tools to check reference dependencies before submitting deletion operations), and it will only be executed after the user confirms. message describes the actual query results and operations to be confirmed. Empty drafts or progress placeholder responses will not be accepted; general Q&A and read-only queries are responded to in natural language. Before submitting the draft, use workbench_tool_schema to query the exact parameters of the operation and provide the body/path/query wrapper."
	}
}

func submitClarificationSchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"summary", "questions", "ready"},
		"properties": map[string]any{
			"summary": map[string]any{"type": "string", "description": "User-oriented brief analysis conclusion"},
			"questions": map[string]any{
				"type":     "array",
				"maxItems": agentToolMaxQuestions,
				"items": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"id", "question", "options", "multiSelect"},
					"properties": map[string]any{
						"id":          map[string]any{"type": "string", "minLength": 1},
						"question":    map[string]any{"type": "string", "minLength": 1},
						"options":     map[string]any{"type": "array", "items": map[string]any{"type": "string", "minLength": 1}, "maxItems": agentToolMaxOptions},
						"multiSelect": map[string]any{"type": "boolean"},
						"freeText":    map[string]any{"type": "boolean", "description": "Open fill-in questions are set to true and options=[]; the default is multiple choice questions, options provides at least two different operable options"},
					},
				},
			},
			"ready": map[string]any{"type": "boolean", "description": "The scope of this requirement is enough to be true when work is started, and a clarifying conclusion is given in the summary"},
		},
	}
}

// submitAssistantReplySchema offers LOOP proposals only where the user
// answers them: full access starts a LOOP without asking.
func submitAssistantReplySchema(exec assistantExecMode) map[string]any {
	names := assistantWriteToolNameList()
	toolSchema := map[string]any{"type": "string", "description": "Required: The name of the writing tool to be executed in this draft, such as issues_save, issues_dispatch; do not omit it, without the mcp__ prefix"}
	if len(names) > 0 {
		enum := make([]any, 0, len(names)+1)
		for _, name := range names {
			enum = append(enum, name)
		}
		enum = append(enum, "assistant_tasks_save")
		toolSchema["enum"] = enum
	}
	draft := map[string]any{
		"tool":  toolSchema,
		"path":  map[string]any{"type": "object"},
		"query": map[string]any{"type": "object"},
		"body":  map[string]any{},
	}
	if !exec.AutoWrite {
		draft["proposal"] = assistantProposalSchema()
	}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"message", "drafts"},
		"properties": map[string]any{
			"message": map[string]any{"type": "string", "description": "Markdown text displayed to the user"},
			"drafts": map[string]any{
				"type":     "array",
				"minItems": 1,
				"maxItems": agentToolMaxDrafts,
				"items": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"tool"},
					"properties":           draft,
				},
			},
		},
	}
}

func assistantWriteToolNameList() []string {
	names := make([]string, 0, len(assistantWriteOperations))
	for name := range assistantWriteOperations {
		names = append(names, name)
	}
	return names
}

func parseSubmitClarificationArgs(raw json.RawMessage) (clarifyModelResult, error) {
	if err := rejectOversizedAgentToolPayload(raw); err != nil {
		return clarifyModelResult{}, err
	}
	if jsonHasKey(raw, "mcpCalls") {
		return clarifyModelResult{}, fmt.Errorf("submit_clarification does not accept mcpCalls")
	}
	var payload struct {
		Summary   string                         `json:"summary"`
		Questions []domain.ClarificationQuestion `json:"questions"`
		Ready     bool                           `json:"ready"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return clarifyModelResult{}, fmt.Errorf("submit_clarification Invalid parameter: %w", err)
	}
	result := clarifyModelResult{
		Summary:   strings.TrimSpace(payload.Summary),
		Questions: sanitizeClarificationQuestions(payload.Questions),
		Ready:     payload.Ready,
	}
	if utf8.RuneCountInString(result.Summary) > agentToolMaxSummaryLen {
		result.Summary = string([]rune(result.Summary)[:agentToolMaxSummaryLen])
	}
	if err := validateSubmitClarification(result); err != nil {
		return clarifyModelResult{}, err
	}
	rawMap := map[string]any{
		"summary":   result.Summary,
		"questions": result.Questions,
		"ready":     result.Ready,
	}
	result.raw = rawMap
	return result, nil
}

func validateSubmitClarification(result clarifyModelResult) error {
	if strings.TrimSpace(result.Summary) != "" {
		if result.Ready {
			return nil
		}
	} else if result.Ready {
		return fmt.Errorf("ready conclusion is missing summary")
	}
	if len(result.Questions) == 0 {
		return fmt.Errorf("When ready=false, questions require at least one specific question, and you cannot submit just a summary. Please complete the questions and options and call submit_clarification again; use freeText=true, options=[] for open fill-in questions")
	}
	seen := map[string]bool{}
	for _, q := range result.Questions {
		id := strings.TrimSpace(q.ID)
		if id == "" {
			return fmt.Errorf("Problem is missing id")
		}
		if seen[id] {
			return fmt.Errorf("Duplicate issue id: %s", id)
		}
		seen[id] = true
		if strings.TrimSpace(q.Question) == "" {
			return fmt.Errorf("Question text is empty")
		}
		if utf8.RuneCountInString(q.Question) > agentToolMaxQuestionLen {
			return fmt.Errorf("Question too long")
		}
		if len(q.Options) > agentToolMaxOptions {
			return fmt.Errorf("Too many options for a single question")
		}
		if q.FreeText {
			if len(q.Options) != 0 || q.MultiSelect {
				return fmt.Errorf("Question %s: Questions with freeText=true should use options=[], multiSelect=false", id)
			}
		} else {
			options := map[string]bool{}
			for _, option := range q.Options {
				if option = strings.TrimSpace(option); option != "" {
					options[option] = true
				}
			}
			if len(options) < 2 {
				return fmt.Errorf("Question %s: Multiple-choice question options requires at least two different options, please complete them and call submit_clarification again; open fill-in questions use freeText=true, options=[]", id)
			}
		}
	}
	if len(result.Questions) > agentToolMaxQuestions {
		return fmt.Errorf("The number of questions exceeds %d", agentToolMaxQuestions)
	}
	return nil
}

func sanitizeClarificationQuestions(in []domain.ClarificationQuestion) []domain.ClarificationQuestion {
	out := make([]domain.ClarificationQuestion, 0, len(in))
	for _, q := range in {
		q.ID = strings.TrimSpace(q.ID)
		q.Question = strings.TrimSpace(q.Question)
		opts := make([]string, 0, len(q.Options))
		for _, opt := range q.Options {
			opt = strings.TrimSpace(opt)
			if opt == "" {
				continue
			}
			if utf8.RuneCountInString(opt) > agentToolMaxOptionLen {
				opt = string([]rune(opt)[:agentToolMaxOptionLen])
			}
			opts = append(opts, opt)
		}
		q.Options = opts
		if q.ID == "" && q.Question == "" && len(q.Options) == 0 {
			continue
		}
		out = append(out, q)
	}
	return out
}

func parseSubmitAssistantReplyArgs(raw json.RawMessage, projectID string) (assistantReply, error) {
	if err := rejectOversizedAgentToolPayload(raw); err != nil {
		return assistantReply{}, err
	}
	var payload assistantReply
	if err := json.Unmarshal(raw, &payload); err != nil {
		return assistantReply{}, fmt.Errorf("submit_assistant_reply Invalid parameter: %w", err)
	}
	if jsonHasKey(raw, "lookups") || jsonHasKey(raw, "mcpCalls") {
		return assistantReply{}, fmt.Errorf("submit_assistant_reply does not accept lookups or mcpCalls")
	}
	payload.Message = strings.TrimSpace(payload.Message)
	if payload.Message == "" {
		return assistantReply{}, fmt.Errorf("message cannot be empty")
	}
	if utf8.RuneCountInString(payload.Message) > agentToolMaxMessageLen {
		payload.Message = string([]rune(payload.Message)[:agentToolMaxMessageLen])
	}
	if payload.Drafts == nil {
		payload.Drafts = []assistantDraft{}
	}
	if err := validateAssistantBatch(payload); err != nil {
		return assistantReply{}, err
	}
	for i := range payload.Drafts {
		if err := validateAssistantDraft(&payload.Drafts[i], projectID); err != nil {
			return assistantReply{}, err
		}
	}
	return payload, nil
}

func jsonHasKey(raw json.RawMessage, key string) bool {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return false
	}
	_, ok := obj[key]
	return ok
}

func rejectOversizedAgentToolPayload(raw json.RawMessage) error {
	if len(raw) > agentToolMaxPayload {
		return fmt.Errorf("Tool parameters are too large")
	}
	return nil
}

func parseSubmitNotificationReportArgs(raw json.RawMessage) (domain.AINotificationContent, error) {
	var report domain.AINotificationContent
	if err := rejectOversizedAgentToolPayload(raw); err != nil {
		return report, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&report); err != nil {
		return report, fmt.Errorf("Report parameter is invalid")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return report, fmt.Errorf("Report parameters must be a single JSON object")
	}
	report.Title = strings.TrimSpace(report.Title)
	report.Summary = strings.TrimSpace(report.Summary)
	report.Body = strings.TrimSpace(report.Body)
	if report.Body == "" {
		return report, fmt.Errorf("body cannot be empty, please fill in the overall report and resubmit it")
	}
	if utf8.RuneCountInString(report.Title) > 200 || utf8.RuneCountInString(report.Summary) > 4000 || utf8.RuneCountInString(report.Body) > 20000 {
		return report, fmt.Errorf("Report exceeds length limit: title 200, summary 4000, body 20000 characters")
	}
	return report, nil
}
