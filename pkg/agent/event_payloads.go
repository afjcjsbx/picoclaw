package agent

import "time"

// TurnEndStatus describes the terminal state of a turn.
type TurnEndStatus string

const (
	// TurnEndStatusCompleted indicates the turn finished normally.
	TurnEndStatusCompleted TurnEndStatus = "completed"
	// TurnEndStatusError indicates the turn ended because of an error.
	TurnEndStatusError TurnEndStatus = "error"
	// TurnEndStatusAborted indicates the turn was hard-aborted and rolled back.
	TurnEndStatusAborted TurnEndStatus = "aborted"
)

// TurnStartPayload describes the start of a turn.
type TurnStartPayload struct {
	UserMessage string
	MediaCount  int
}

const (
	skillContextTriggerInitialBuild        = "initial_build"
	skillContextTriggerContextRetryRebuild = "context_retry_rebuild"
	skillContextTriggerThresholdRebuild    = "threshold_rebuild"
)

type SkillContextSnapshot struct {
	Sequence   int      `json:"sequence"`
	Trigger    string   `json:"trigger"`
	SkillNames []string `json:"skill_names,omitempty"`
}

type ToolExecutionRecord struct {
	Name         string   `json:"name"`
	Success      bool     `json:"success"`
	ErrorSummary string   `json:"error_summary,omitempty"`
	SkillNames   []string `json:"skill_names,omitempty"`
}

// TurnEndPayload describes the completion of a turn.
type TurnEndPayload struct {
	Status                TurnEndStatus
	Workspace             string
	Iterations            int
	Duration              time.Duration
	FinalContentLen       int
	UserMessage           string
	FinalContent          string
	ActiveSkills          []string
	AttemptedSkills       []string
	FinalSuccessfulPath   []string
	SkillContextSnapshots []SkillContextSnapshot
	ToolKinds             []string
	ToolExecutions        []ToolExecutionRecord
}

// LLMRequestPayload describes an outbound LLM request.
type LLMRequestPayload struct {
	Model         string
	MessagesCount int
	ToolsCount    int
	MaxTokens     int
	Temperature   float64
}

// LLMResponsePayload describes an inbound LLM response. Token counts are
// populated from the provider usage report and stay zero when the provider
// does not return usage information.
type LLMResponsePayload struct {
	ContentLen   int
	ToolCalls    int
	HasReasoning bool
	InputTokens  int
	OutputTokens int
	TotalTokens  int
}

// LLMDeltaPayload describes a streamed LLM delta.
type LLMDeltaPayload struct {
	ContentDeltaLen   int
	ReasoningDeltaLen int
}

// LLMRetryPayload describes a retry of an LLM request.
type LLMRetryPayload struct {
	Attempt    int
	MaxRetries int
	Reason     string
	Error      string
	Backoff    time.Duration
}

// ContextCompressReason identifies why emergency compression ran.
type ContextCompressReason string

const (
	// ContextCompressReasonProactive indicates compression before the first LLM call.
	ContextCompressReasonProactive ContextCompressReason = "proactive_budget"
	// ContextCompressReasonRetry indicates compression during context-error retry handling.
	ContextCompressReasonRetry ContextCompressReason = "llm_retry"
	// ContextCompressReasonSummarize indicates the post-turn compaction opportunity.
	ContextCompressReasonSummarize ContextCompressReason = "summarize"
	// ContextCompressReasonThreshold indicates synchronous compaction right before an
	// LLM call, at turn start or mid-turn, once the prompt reached the summarize threshold.
	ContextCompressReasonThreshold ContextCompressReason = "threshold"
	// ContextCompressReasonManual indicates a user-requested /compact.
	ContextCompressReasonManual ContextCompressReason = "manual"
)

// SessionStartPayload describes why a session started.
type SessionStartPayload struct {
	Reason string
}

// SessionEndPayload describes why a session ended.
type SessionEndPayload struct {
	Reason string
}

// CompactBeforePayload describes a context compaction about to start.
type CompactBeforePayload struct {
	Reason             ContextCompressReason
	Budget             int
	ActiveTurnMessages int
	Instructions       string
}

// CompactAfterPayload describes a context compaction that completed.
type CompactAfterPayload struct {
	Reason             ContextCompressReason
	Compacted          bool
	TokensBefore       int
	TokensAfter        int
	LeafSummaries      int
	CondensedSummaries int
}

// ContextCompressPayload describes a forced history compression.
type ContextCompressPayload struct {
	Reason             ContextCompressReason
	DroppedMessages    int
	SummarizedMessages int
	RemainingMessages  int
	// Attempts is how many bounded recovery steps were tried; the destructive
	// drop fallback, when used, is always the last one.
	Attempts int
	// Fallback is true when summarization was impossible and the oldest turns
	// were dropped.
	Fallback bool
	// ArchivedPath is the pre-compression transcript written before a
	// destructive fallback.
	ArchivedPath string
}

// SessionSummarizePayload describes a completed session summarization.
type SessionSummarizePayload struct {
	SummarizedMessages int
	KeptMessages       int
	SummaryLen         int
	OmittedOversized   bool
}

// ToolExecStartPayload describes a tool execution request.
type ToolExecStartPayload struct {
	Tool      string
	Arguments map[string]any
}

// ToolExecEndPayload describes the outcome of a tool execution.
type ToolExecEndPayload struct {
	Tool       string
	Duration   time.Duration
	ForLLMLen  int
	ForUserLen int
	IsError    bool
	Async      bool
}

// ToolExecSkippedPayload describes a skipped tool call.
type ToolExecSkippedPayload struct {
	Tool        string
	Reason      string
	HookOutcome HookOutcome
}

// SteeringInjectedPayload describes steering messages appended before the next LLM call.
type SteeringInjectedPayload struct {
	Count           int
	TotalContentLen int
}

// FollowUpQueuedPayload describes an async follow-up queued back into the inbound bus.
type FollowUpQueuedPayload struct {
	SourceTool string
	ContentLen int
}

type InterruptKind string

const (
	InterruptKindSteering InterruptKind = "steering"
	InterruptKindGraceful InterruptKind = "graceful"
	InterruptKindHard     InterruptKind = "hard_abort"
)

// InterruptReceivedPayload describes accepted turn-control input.
type InterruptReceivedPayload struct {
	Kind       InterruptKind
	Role       string
	ContentLen int
	QueueDepth int
	HintLen    int
}

// SubTurnSpawnPayload describes the creation of a child turn.
type SubTurnSpawnPayload struct {
	AgentID      string
	ChildID      string
	Label        string
	ParentTurnID string
	Goal         string
	ContextLen   int
	Model        string
	Depth        int
}

// SubTurnEndPayload describes the completion of a child turn.
type SubTurnEndPayload struct {
	AgentID        string
	ChildID        string
	Label          string
	Status         string
	Reason         string
	DurationMS     int64
	ResultLen      int
	Truncated      bool
	TimeoutPhase   string
	LastEventAgeMS int64
}

// SubTurnResultDeliveredPayload describes delivery of a sub-turn result.
type SubTurnResultDeliveredPayload struct {
	TargetChannel string
	TargetChatID  string
	ContentLen    int
}

// SubTurnOrphanPayload describes a sub-turn result that could not be delivered.
type SubTurnOrphanPayload struct {
	ParentTurnID string
	ChildTurnID  string
	Reason       string
}

// ErrorPayload describes an execution error inside the agent loop.
type ErrorPayload struct {
	Stage   string
	Message string
}
