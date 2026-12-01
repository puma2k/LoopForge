package domain

import (
	"slices"
	"time"
)

// AnalyticsFilter scopes platform analytics without coupling the store to HTTP.
type AnalyticsFilter struct {
	Origin string // empty/all, internal, external
	// ProjectIDs is a server-resolved scope; nil means unrestricted, empty means no projects.
	ProjectIDs []string `json:"-"`
	ProjectID  string
	WorkflowID string
	From       time.Time
	To         time.Time
	// Scope "overview" skips delivery scans and detailed breakdowns. "dashboard"
	// also includes compact delivery and intervention cohorts without write paths.
	Scope string
	// IncludeDashboard adds compact panel aggregates and dated token attribution
	// to overview/full responses, preserving their legacy time buckets and indexes.
	IncludeDashboard bool
	// UserID keeps runs whose responsible executor or linked issue assignee matches.
	UserID string
	// IssueSource keeps only runs/deliveries whose issue comes from a source: local, gongfeng, tapd.
	IssueSource string
	// RequirementsOnly includes platform and TAPD requirements, excluding issue-fix runs.
	RequirementsOnly bool
	// Grain buckets Trend as day (default), week, month, or all (month buckets, no window).
	Grain string
	// TimeZone is the IANA zone used by business-domain delivery trend buckets
	// and by the analytics weekday × hour heatmap (default Asia/Shanghai).
	TimeZone string
	// IncludeEvolutionReplays keeps asset-evolution replay runs. Business
	// lists and analytics leave it false so replays never skew metrics.
	IncludeEvolutionReplays bool
}

type AnalyticsSummary struct {
	ExternalRuns      int       `json:"externalRuns"`
	QualityRuns       int       `json:"qualityRuns"`
	TotalRuns         int       `json:"totalRuns"`
	ActiveRuns        int       `json:"activeRuns"`
	WaitingRuns       int       `json:"waitingRuns"`
	SucceededRuns     int       `json:"succeededRuns"`
	FailedRuns        int       `json:"failedRuns"`
	CancelledRuns     int       `json:"cancelledRuns"`
	ReworkedRuns      int       `json:"reworkedRuns"`
	TotalReworks      int       `json:"totalReworks"`
	CompletionRate    float64   `json:"completionRate"`
	FirstPassRate     float64   `json:"firstPassRate"`
	AverageDurationMs int64     `json:"averageDurationMs"`
	P50DurationMs     int64     `json:"p50DurationMs"`
	P95DurationMs     int64     `json:"p95DurationMs"`
	P99DurationMs     int64     `json:"p99DurationMs"`
	TotalTokens       int64     `json:"totalTokens"`
	TotalCostUSD      float64   `json:"totalCostUsd"`
	TotalCostCNY      float64   `json:"totalCostCny"`
	ToolCalls         int       `json:"toolCalls"`
	Artifacts         int       `json:"artifacts"`
	TelemetryEvents   int       `json:"telemetryEvents"`
	LogRecords        int       `json:"logRecords"`
	GeneratedAt       time.Time `json:"generatedAt"`

	// Conversation* cover conversations that changed code directly in a
	// conversation workspace, without a LOOP. Their tokens are part of
	// TotalTokens/TotalCost*, but the workspaces are not LOOP runs and stay out
	// of TotalRuns and every run status or duration metric.
	ConversationWorkspaces int `json:"conversationWorkspaces"`
	// ConversationLinkedWorkspaces have a requirement linked.
	ConversationLinkedWorkspaces int `json:"conversationLinkedWorkspaces"`
	ConversationIssues           int `json:"conversationIssues"`
	// Of ConversationIssues, those with a submitted MR and those whose MR
	// merged to the default branch. Unlike Delivery, also set in overview scope.
	ConversationIssuesWithMR          int     `json:"conversationIssuesWithMr"`
	ConversationIssuesDelivered       int     `json:"conversationIssuesDelivered"`
	ConversationTokens                int64   `json:"conversationTokens"`
	ConversationCostUSD               float64 `json:"conversationCostUsd"`
	ConversationCostCNY               float64 `json:"conversationCostCny"`
	ConversationCostUnknownWorkspaces int     `json:"conversationCostUnknownWorkspaces"`

	CostCurrency       string  `json:"costCurrency"`
	USDToCNY           float64 `json:"usdToCny"`
	CostPricingVersion string  `json:"costPricingVersion"`

	// Token breakdown: input/output/cache-read/cache-write; sum is not TotalTokens (billing basis).
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`
	ReasoningTokens  int64 `json:"reasoningTokens,omitempty"`
	// CacheHitRate = ΣCacheRead ÷ Σ(Input + CacheRead) × 100 within the same accounting basis.
	CacheHitRate float64 `json:"cacheHitRate"`

	// SuccessRate excludes cancelled (success ÷ (success + failed)); CompletionRate keeps closed-loop rate (cancelled in denominator).
	SuccessRate float64 `json:"successRate"`
	// CancelRate = cancelled ÷ all terminal runs × 100.
	CancelRate float64 `json:"cancelRate"`

	// Execution duration = Σ(LOOP node FinishedAt−StartedAt), excluding approval/queue/recovery waits;
	// AverageDurationMs family remains end-to-end wall clock (Run created → last finish), kept as reference.
	ExecutionAverageDurationMs int64 `json:"executionAverageDurationMs"`
	ExecutionP50DurationMs     int64 `json:"executionP50DurationMs"`
	ExecutionP95DurationMs     int64 `json:"executionP95DurationMs"`
	ExecutionP99DurationMs     int64 `json:"executionP99DurationMs"`
	// WaitAverageDurationMs = average end-to-end wall clock − average execution duration ("what are we waiting on").
	WaitAverageDurationMs int64 `json:"waitAverageDurationMs"`

	// Cost recognition: costStatus=reported/estimated counts as known; unknown shows as "unrecognized" rather than ¥0.
	CostCoveragePct float64 `json:"costCoveragePct"`
	CostReportedUSD float64 `json:"costReportedUsd"`
	CostReportedCNY float64 `json:"costReportedCny"`
	CostUnknownRuns int     `json:"costUnknownRuns"`

	// Issue dimension: UniqueIssues is distinct linked requirements; the next two are per-issue average runs/failures.
	UniqueIssues     int     `json:"uniqueIssues"`
	RunsPerIssue     float64 `json:"runsPerIssue"`
	FailuresPerIssue float64 `json:"failuresPerIssue"`
	// InProgressIssues is requirements still undelivered at window end (WIP snapshot).
	InProgressIssues int `json:"inProgressIssues"`
	// Issue duration distribution: node-summed duration aggregated per requirement.
	IssueP50ExecutionDurationMs int64 `json:"issueP50ExecutionDurationMs"`
	IssueP95ExecutionDurationMs int64 `json:"issueP95ExecutionDurationMs"`

	// Per-person weekly throughput: distinct delivered requirements in 7d ÷ members with deliveries in 7d.
	WeeklyDeliveredIssues    int     `json:"weeklyDeliveredIssues"`
	WeeklyActiveContributors int     `json:"weeklyActiveContributors"`
	WeeklyThroughputPerUser  float64 `json:"weeklyThroughputPerUser"`

	// MergedMRs counts unique linked work MRs by their actual merge time.
	MergedMRs int `json:"mergedMrs"`
	// MergedMRsMissingTime cannot be assigned to the requested date window.
	MergedMRsMissingTime int `json:"mergedMrsMissingTime"`
}

type AnalyticsTrendPoint struct {
	CostUnknownRuns int     `json:"costUnknownRuns"`
	Date            string  `json:"date"`
	Runs            int     `json:"runs"`
	Succeeded       int     `json:"succeeded"`
	Failed          int     `json:"failed"`
	Reworks         int     `json:"reworks"`
	DurationMs      int64   `json:"durationMs"`
	Tokens          int64   `json:"tokens"`
	CostUSD         float64 `json:"costUsd"`
	CostCNY         float64 `json:"costCny"`

	// Execution duration (node sum) and token breakdown emitted with the trend.
	ExecutionDurationMs int64 `json:"executionDurationMs"`
	InputTokens         int64 `json:"inputTokens"`
	OutputTokens        int64 `json:"outputTokens"`
	CacheReadTokens     int64 `json:"cacheReadTokens"`
	CacheWriteTokens    int64 `json:"cacheWriteTokens"`

	// Issues is distinct requirements with runs that day, for weekly/monthly volume trends.
	Issues    int `json:"issues,omitempty"`
	MergedMRs int `json:"mergedMrs"`

	// Conversation* is the share of Tokens/Cost* used by conversation
	// workspaces in this bucket; they are not LOOP runs, and their
	// requirements are not part of Issues.
	ConversationWorkspaces            int     `json:"conversationWorkspaces,omitempty"`
	ConversationIssues                int     `json:"conversationIssues,omitempty"`
	ConversationTokens                int64   `json:"conversationTokens,omitempty"`
	ConversationCostUSD               float64 `json:"conversationCostUsd,omitempty"`
	ConversationCostCNY               float64 `json:"conversationCostCny,omitempty"`
	ConversationCostUnknownWorkspaces int     `json:"conversationCostUnknownWorkspaces,omitempty"`
}

// AnalyticsWeekHourCell is one non-empty weekday × hour bucket in the requested time zone.
type AnalyticsWeekHourCell struct {
	// Weekday counts from Monday=0 to Sunday=6.
	Weekday int     `json:"weekday"`
	Hour    int     `json:"hour"`
	Runs    int     `json:"runs"`
	Tokens  int64   `json:"tokens"`
	CostUSD float64 `json:"costUsd"`
	CostCNY float64 `json:"costCny"`
}

// AnalyticsMRMerge retains the timestamp evidence used for the MR count.
type AnalyticsMRMerge struct {
	MRProject    string    `json:"mrProject"`
	MRIID        int       `json:"mrIid"`
	MRURL        string    `json:"mrUrl"`
	TargetBranch string    `json:"targetBranch"`
	IssueID      string    `json:"issueId"`
	Title        string    `json:"title"`
	MergedAt     time.Time `json:"mergedAt"`
}

type AnalyticsBreakdown struct {
	CostUnknownRuns    int     `json:"costUnknownRuns"`
	QualityUnknownRuns int     `json:"qualityUnknownRuns"`
	Key                string  `json:"key"`
	Name               string  `json:"name"`
	Runs               int     `json:"runs"`
	Succeeded          int     `json:"succeeded"`
	Failed             int     `json:"failed"`
	Active             int     `json:"active"`
	Reworks            int     `json:"reworks"`
	SuccessRate        float64 `json:"successRate"`
	AverageDurationMs  int64   `json:"averageDurationMs"`
	P95DurationMs      int64   `json:"p95DurationMs"`
	Tokens             int64   `json:"tokens"`
	CostUSD            float64 `json:"costUsd"`
	CostCNY            float64 `json:"costCny"`

	Cancelled int `json:"cancelled"`
	// CancelRate/ReworkRate in %: cancelled ÷ terminal runs, reworks ÷ runs.
	CancelRate float64 `json:"cancelRate"`
	ReworkRate float64 `json:"reworkRate"`

	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`

	// AverageExecutionDurationMs/P95ExecutionDurationMs use the node-sum basis.
	AverageExecutionDurationMs int64 `json:"averageExecutionDurationMs"`
	P95ExecutionDurationMs     int64 `json:"p95ExecutionDurationMs"`

	// TokenSharePct/CostSharePct are this dimension's share of the global total (%).
	TokenSharePct float64 `json:"tokenSharePct"`
	CostSharePct  float64 `json:"costSharePct"`

	ToolCalls int `json:"toolCalls"`

	// CompletedIssues is distinct successfully delivered requirements (category/source dimensions).
	CompletedIssues int `json:"completedIssues,omitempty"`

	// Node dimension: retry/failure/rework node counts and rates.
	NodeRuns     int     `json:"nodeRuns,omitempty"`
	RetriedNodes int     `json:"retriedNodes,omitempty"`
	RetryRate    float64 `json:"retryRate,omitempty"`
	FailedNodes  int     `json:"failedNodes,omitempty"`
	ReworkNodes  int     `json:"reworkNodes,omitempty"`

	// Model and orchestration profile.
	Model     string            `json:"model,omitempty"`
	ModelMix  map[string]int    `json:"modelMix,omitempty"`
	NodeCount int               `json:"nodeCount,omitempty"`
	NodeTypes map[string]int    `json:"nodeTypes,omitempty"`
	Category  string            `json:"category,omitempty"`
	Versions  map[string]int    `json:"versions,omitempty"`
	Extra     map[string]string `json:"extra,omitempty"`
}

type AnalyticsFailure struct {
	Code   string `json:"code"`
	NodeID string `json:"nodeId,omitempty"`
	Count  int    `json:"count"`
}

type AnalyticsCoverage struct {
	RunsWithTelemetry int            `json:"runsWithTelemetry"`
	RunsWithLogs      int            `json:"runsWithLogs"`
	AdapterEvents     map[string]int `json:"adapterEvents"`
	LogLevels         map[string]int `json:"logLevels"`
}

type AnalyticsDelivery struct {
	IssueID      string `json:"issueId"`
	ExternalID   string `json:"externalId,omitempty"`
	ExternalIID  int    `json:"externalIid,omitempty"`
	Title        string `json:"title"`
	Source       string `json:"source"`
	IssueURL     string `json:"issueUrl,omitempty"`
	WorkflowID   string `json:"workflowId"`
	WorkflowName string `json:"workflowName"`
	RunID        string `json:"runId"`
	RunStatus    string `json:"runStatus"`
	SOPSucceeded bool   `json:"sopSucceeded"`
	// DirectDelivery marks a requirement delivered only from conversation
	// workspaces, without a LOOP run: it counts as delivered once its MR merges.
	DirectDelivery bool    `json:"directDelivery,omitempty"`
	DurationMs     int64   `json:"durationMs"`
	Tokens         int64   `json:"tokens"`
	CostUSD        float64 `json:"costUsd"`
	CostCNY        float64 `json:"costCny"`
	MRURL          string  `json:"mrUrl,omitempty"`
	MRProject      string  `json:"mrProject,omitempty"`
	MRIID          int     `json:"mrIid,omitempty"`
	MRState        string  `json:"mrState,omitempty"` // merged (default branch), integrated (baseline), opened, closed, reopened, none, unknown
	// MRs retains every associated MR; the singular fields are compatibility / primary-link fields.
	MRs       []DeliveryMR `json:"mrs,omitempty"`
	Delivered bool         `json:"delivered"`

	// Aggregated result of all runs linked to this requirement (including failures and rework).
	RunCount   int `json:"runCount"`
	FailedRuns int `json:"failedRuns"`
	// Reworks is node reject/rework count across all runs for this requirement.
	Reworks int `json:"reworks"`
	// ExecutionDurationMs is cumulative node-summed duration across all runs for this requirement.
	ExecutionDurationMs int64 `json:"executionDurationMs"`
	// CycleDurationMs is first run start → last run end for the requirement (end-to-end).
	CycleDurationMs int64 `json:"cycleDurationMs"`
	// ClarificationDurationMs is the wall-clock interval from the first observed
	// clarification start to the first development node start. Development and
	// testing still sum completed execution nodes across associated Runs.
	ClarificationDurationMs int64     `json:"clarificationDurationMs"`
	DevelopmentDurationMs   int64     `json:"developmentDurationMs"`
	TestDurationMs          int64     `json:"testDurationMs"`
	ClarificationStartedAt  time.Time `json:"clarificationStartedAt,omitempty"`
	DevelopmentStartedAt    time.Time `json:"developmentStartedAt,omitempty"`
	// PhaseSamples distinguishes an observed zero duration from an uncollected phase.
	PhaseSamples AnalyticsPhaseSamples `json:"phaseSamples"`
	// PhaseEvidence links node durations and the clarification boundary to Run evidence.
	PhaseEvidence []AnalyticsPhaseEvidence `json:"phaseEvidence,omitempty"`
	// UnclassifiedPhaseNodes are completed nodes without an explicit or legacy phase.
	UnclassifiedPhaseNodes int `json:"unclassifiedPhaseNodes"`
	// FirstRunAt/LastRunAt are time bounds for delivery cycle calculation.
	FirstRunAt time.Time `json:"firstRunAt,omitempty"`
	LastRunAt  time.Time `json:"lastRunAt,omitempty"`
	// UserID is the requirement owner (ResponsibleUserID from the latest run).
	UserID string `json:"userId,omitempty"`
	// Category comes from the LOOP controlled metricCategory label.
	Category string `json:"category,omitempty"`
	// CostKnown false means cost unrecognized; UI shows "unrecognized" rather than ¥0.
	CostKnown bool `json:"costKnown"`
	// Lanes split this requirement's runs by product/frontend/backend role chains.
	Lanes []RequirementLane `json:"lanes,omitempty"`
}

type AnalyticsPhaseSamples struct {
	Clarification int `json:"clarification"`
	Development   int `json:"development"`
	Testing       int `json:"testing"`
	Inferred      int `json:"inferred"`
}

type AnalyticsPhaseEvidence struct {
	RunID      string    `json:"runId"`
	NodeID     string    `json:"nodeId"`
	Stage      string    `json:"stage"`
	Source     string    `json:"source"` // explicit or inferred
	DurationMs int64     `json:"durationMs"`
	StartedAt  time.Time `json:"startedAt,omitempty"`
	FinishedAt time.Time `json:"finishedAt,omitempty"`
}

type AnalyticsDeliverySummary struct {
	Issues       int `json:"issues"`
	SOPSucceeded int `json:"sopSucceeded"`
	// DirectIssues were worked on only in conversations, without a LOOP run;
	// DirectWithMR of them have submitted an MR, DirectDelivered are delivered.
	DirectIssues       int     `json:"directIssues"`
	DirectWithMR       int     `json:"directWithMr"`
	DirectDelivered    int     `json:"directDelivered"`
	WithMR             int     `json:"withMr"`
	TotalMRs           int     `json:"totalMrs"`
	MRMerged           int     `json:"mrMerged"`
	MRIntegrated       int     `json:"mrIntegrated,omitempty"`
	IssuesWithMergedMR int     `json:"issuesWithMergedMr"`
	Delivered          int     `json:"delivered"`
	AverageDurationMs  int64   `json:"averageDurationMs"`
	TotalTokens        int64   `json:"totalTokens"`
	TotalCostUSD       float64 `json:"totalCostUsd"`
	TotalCostCNY       float64 `json:"totalCostCny"`

	// CompletedIssues is distinct successful requirements by IssueID (multiple successes count once).
	CompletedIssues int `json:"completedIssues"`
	// AverageExecutionDurationMs/IssueP50 are delivery cycle using the node-sum basis.
	AverageExecutionDurationMs int64 `json:"averageExecutionDurationMs"`
	P50ExecutionDurationMs     int64 `json:"p50ExecutionDurationMs"`
	P95ExecutionDurationMs     int64 `json:"p95ExecutionDurationMs"`
	// RequirementCount is distinct requirements by metricCategory (e.g. feature/bugfix).
	RequirementCount int `json:"requirementCount"`
	BugFixCount      int `json:"bugFixCount"`
	// CostUnknownIssues is the count of requirements with unrecognized cost.
	CostUnknownIssues int `json:"costUnknownIssues"`
}

// AnalyticsWorkflowVersion compares execution outcomes across versions of the same LOOP.
type AnalyticsWorkflowVersion struct {
	CostUnknownRuns int    `json:"costUnknownRuns"`
	WorkflowID      string `json:"workflowId"`
	Name            string `json:"name"`
	Version         int    `json:"version"`
	Runs            int    `json:"runs"`
	Succeeded       int    `json:"succeeded"`
	Failed          int    `json:"failed"`
	// True when sample size is insufficient (runs < 5); UI labels "insufficient sample".
	InsufficientSample bool    `json:"insufficientSample"`
	SuccessRate        float64 `json:"successRate"`
	AverageDurationMs  int64   `json:"averageDurationMs"`
	// AverageExecutionDurationMs uses the node-sum basis.
	AverageExecutionDurationMs int64   `json:"averageExecutionDurationMs"`
	Tokens                     int64   `json:"tokens"`
	CostUSD                    float64 `json:"costUsd"`
	CostCNY                    float64 `json:"costCny"`
}

// AnalyticsUserUsage is per-user per-day usage: owner × calendar day.
type AnalyticsUserUsage struct {
	UserID  string `json:"userId"`
	Date    string `json:"date"`
	Runs    int    `json:"runs"`
	Success int    `json:"success"`
	Failed  int    `json:"failed"`

	Tokens           int64 `json:"tokens"`
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`

	CostUSD float64 `json:"costUsd"`

	CostCNY float64 `json:"costCny"`
	// CostKnown false means cost was unrecognized that day.
	CostKnown bool `json:"costKnown"`

	DurationMs          int64 `json:"durationMs"`
	ExecutionDurationMs int64 `json:"executionDurationMs"`
}

// AnalyticsProjectUsage aggregates usage by project; splits projects when viewing a person across projects.
type AnalyticsProjectUsage struct {
	ProjectID    string  `json:"projectId"`
	Runs         int     `json:"runs"`
	Success      int     `json:"success"`
	Failed       int     `json:"failed"`
	Tokens       int64   `json:"tokens"`
	UniqueIssues int     `json:"uniqueIssues"`
	CostUSD      float64 `json:"costUsd"`
	CostCNY      float64 `json:"costCny"`
	CostKnown    bool    `json:"costKnown"`
}

// AnalyticsDemoSummary exposes the first Loop demo metrics with explicit,
// auditable denominators. Tool success only counts finished tool observations;
// automation means a successful run with no recorded human decision event.
type AnalyticsDemoSummary struct {
	CoveredRuns               int     `json:"coveredRuns"`
	CoveredSucceededRuns      int     `json:"coveredSucceededRuns"`
	AverageTokensPerRun       float64 `json:"averageTokensPerRun"`
	ToolCallsObserved         int     `json:"toolCallsObserved"`
	ToolCallsSucceeded        int     `json:"toolCallsSucceeded"`
	ToolCallsFailed           int     `json:"toolCallsFailed"`
	ToolSuccessRate           float64 `json:"toolSuccessRate"`
	HumanInterventions        int     `json:"humanInterventions"`
	AverageHumanInterventions float64 `json:"averageHumanInterventions"`
	AutomatedSucceededRuns    int     `json:"automatedSucceededRuns"`
	AutomationRate            float64 `json:"automationRate"`
}

// AnalyticsRunTrace is the compact TAPD -> workflow task -> Run -> trace row
// used by the dashboard. Event details remain cursor-paged on the Run endpoint.
type AnalyticsRunTrace struct {
	ExecutionDurationMs *int64    `json:"executionDurationMs,omitempty"`
	Origin              string    `json:"origin,omitempty"`
	SourceID            string    `json:"sourceId,omitempty"`
	WorkflowName        string    `json:"workflowName,omitempty"`
	ProjectID           string    `json:"projectId,omitempty"`
	IssueID             string    `json:"issueId,omitempty"`
	IssueSource         string    `json:"issueSource,omitempty"`
	ExternalID          string    `json:"externalId,omitempty"`
	ExternalURL         string    `json:"externalUrl,omitempty"`
	WorkflowTaskID      string    `json:"workflowTaskId,omitempty"`
	RunID               string    `json:"runId"`
	TraceID             string    `json:"traceId"`
	Status              string    `json:"status"`
	DurationMs          int64     `json:"durationMs"`
	Tokens              int64     `json:"tokens"`
	CostUSD             float64   `json:"costUsd"`
	CostCNY             float64   `json:"costCny"`
	CostKnown           bool      `json:"costKnown"`
	ToolCalls           int       `json:"toolCalls"`
	ToolCallsSucceeded  int       `json:"toolCallsSucceeded"`
	ToolCallsFailed     int       `json:"toolCallsFailed"`
	HumanInterventions  int       `json:"humanInterventions"`
	ErrorNodeID         string    `json:"errorNodeId,omitempty"`
	ErrorMessage        string    `json:"errorMessage,omitempty"`
	CreatedAt           time.Time `json:"createdAt"`
	FinishedAt          time.Time `json:"finishedAt,omitempty"`
}

// AnalyticsActivity counts persisted conversations, created requirements and
// top-level requirement LOOP executions independently of token/run coverage.
type AnalyticsActivity struct {
	Sessions              int `json:"sessions"`
	CollaborativeSessions int `json:"collaborativeSessions"`
	Requirements          int `json:"requirements"`
	SOPRuns               int `json:"sopRuns"`
	// Usage is counted by reply time, independently of session creation time.
	SessionUsage       AnalyticsSessionUsage `json:"sessionUsage"`
	CollaborativeUsage AnalyticsSessionUsage `json:"collaborativeUsage"`
}

// CollaborativeUsage is a subset of SessionUsage, never an additional charge.
type AnalyticsSessionUsage struct {
	Tokens           int64 `json:"tokens"`
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`
	ReportedReplies  int   `json:"reportedReplies"`
	MissingReplies   int   `json:"missingReplies"`
	// UndatedReplies only participate in cumulative usage, never date buckets.
	UndatedReplies int `json:"undatedReplies"`
}

type AnalyticsActivityPoint struct {
	Date string `json:"date"`
	AnalyticsActivity
}

// AnalyticsTokenUsagePoint reconciles execution tokens by UTC day, responsible
// member and observed model. An empty model denotes tokens without attribution.
type AnalyticsTokenUsagePoint struct {
	Date   string `json:"date"`
	UserID string `json:"userId"`
	Model  string `json:"model"`
	Tokens int64  `json:"tokens"`
}

type AnalyticsSnapshot struct {
	Dashboard     *AnalyticsDashboard      `json:"dashboard,omitempty"`
	Activity      AnalyticsActivity        `json:"activity"`
	ActivityTrend []AnalyticsActivityPoint `json:"activityTrend"`
	DataErrors    []string                 `json:"dataErrors,omitempty"`
	Filter        AnalyticsFilter          `json:"filter"`
	Summary       AnalyticsSummary         `json:"summary"`
	Trend         []AnalyticsTrendPoint    `json:"trend"`
	Workflows     []AnalyticsBreakdown     `json:"workflows"`
	Agents        []AnalyticsBreakdown     `json:"agents"`
	Executors     []AnalyticsBreakdown     `json:"executors"`
	Models        []AnalyticsBreakdown     `json:"models"`
	Nodes         []AnalyticsBreakdown     `json:"nodes"`
	Failures      []AnalyticsFailure       `json:"failures"`
	Coverage      AnalyticsCoverage        `json:"coverage"`
	Deliveries    []AnalyticsDelivery      `json:"deliveries,omitempty"`
	Delivery      AnalyticsDeliverySummary `json:"delivery"`
	MRMerges      []AnalyticsMRMerge       `json:"mrMerges"`

	TokenUsage []AnalyticsTokenUsagePoint `json:"tokenUsage,omitempty"`

	// IssueSources is requirement-type distribution (local/gongfeng/tapd).
	IssueSources []AnalyticsBreakdown `json:"issueSources,omitempty"`
	// Categories break down by LOOP controlled metricCategory labels.
	Categories []AnalyticsBreakdown `json:"categories,omitempty"`
	// WorkflowVersions compares LOOP versions.
	WorkflowVersions []AnalyticsWorkflowVersion `json:"workflowVersions,omitempty"`
	// UserUsage is per-user per-day tokens/cost/run counts.
	UserUsage []AnalyticsUserUsage `json:"userUsage,omitempty"`
	// ProjectUsage splits current-filter usage by project.
	ProjectUsage []AnalyticsProjectUsage `json:"projectUsage,omitempty"`
	// Demo/RunTraces provide the minimum Loop metrics loop and its drill-down index.
	Demo      AnalyticsDemoSummary `json:"demo"`
	RunTraces []AnalyticsRunTrace  `json:"runTraces,omitempty"`
	// WeekHour aggregates runs by weekday×hour with the same time basis as Trend; non-zero cells only.
	WeekHour []AnalyticsWeekHourCell `json:"weekHour,omitempty"`
}

// MatchesProject treats a non-nil empty scope as no projects, never as all projects.
func (f AnalyticsFilter) MatchesProject(id string) bool {
	if f.ProjectID != "" && f.ProjectID != id {
		return false
	}
	if f.ProjectIDs == nil {
		return true
	}
	return slices.Contains(f.ProjectIDs, id)
}
