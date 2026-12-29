package agent

import (
	"context"
	"errors"

	"github.com/afjcjsbx/picoclaw/pkg/commands"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

// ContextManager manages conversation context via a pluggable strategy.
// Exactly ONE ContextManager is active per AgentLoop, selected by config.
// The default ("legacy") preserves current summarization behavior.
type ContextManager interface {
	// Assemble builds budget-aware context from the ContextManager's own storage.
	// Called before BuildMessages. Returns assembled messages ready for LLM.
	Assemble(ctx context.Context, req *AssembleRequest) (*AssembleResponse, error)

	// Compact compresses conversation history.
	// Called after turn completes (may be async internally) and on context overflow (sync).
	Compact(ctx context.Context, req *CompactRequest) error

	// Ingest records a message into the ContextManager's own storage.
	// Called after each message is persisted to session JSONL.
	Ingest(ctx context.Context, req *IngestRequest) error

	// Clear removes all stored context for a session (messages, summaries, etc.).
	// Called when the user issues /clear or /reset.
	Clear(ctx context.Context, sessionKey string) error
}

// AssembleRequest is the input to Assemble.
type AssembleRequest struct {
	SessionKey string // session identifier
	Budget     int    // context window in tokens
	MaxTokens  int    // max response tokens
}

// AssembleResponse is the output of Assemble.
type AssembleResponse struct {
	History []providers.Message // assembled conversation history for BuildMessages
	Summary string              // conversation summary embedded into system prompt by BuildMessages
}

// CompactRequest is the input to Compact.
type CompactRequest struct {
	SessionKey string                // session identifier
	Reason     ContextCompressReason // proactive_budget | llm_retry | summarize | manual
	Budget     int                   // context window budget (used for retry aggressive compaction)
	// ActiveTurnMessages is the number of trailing messages persisted by the
	// turn in progress. Compaction must never fold these messages into a
	// summary; it is zero when no turn is active (for example post-turn
	// compaction).
	ActiveTurnMessages int
	// Protection optionally overrides the agent's head/tail policy for this
	// request. The pipeline fills it with the active model's window so a
	// fallback or light model does not retain the primary model's tail budget.
	Protection *ContextProtection
	// Instructions optionally steers what the summary should focus on (manual only).
	Instructions string
	// Force makes a manual request ignore the budget target and compact until
	// no further progress is possible (manual only).
	Force bool
	// Outcome is optionally filled by Compact for manual requests with the
	// no-op reason, target, and created-summary counts. The command adapter
	// fills TokensBefore and TokensAfter from the assembled context.
	Outcome *commands.CompactOutcome
}

// ContextTokenReporter is an optional extension implemented by context managers
// that can report the token size of their stored context independently of the
// currently assembled prompt. Implementations should calibrate the count to
// real-token units when they can (seahorse does), so it is comparable with the
// threshold and with the provider-reported prompt size.
type ContextTokenReporter interface {
	ContextTokens(ctx context.Context, sessionKey string) (int, error)
}

// ErrNothingToCompact is returned by Compact for a manual request when the
// history is too short (or already compacted) for anything to be summarized.
var ErrNothingToCompact = errors.New("nothing to compact")

// ErrCompactionInProgress is returned when another compaction already owns the
// session. Callers must treat it as transient, not as a failed attempt.
var ErrCompactionInProgress = errors.New("a summarization is already in progress")

// ErrCompactionThrottled is returned when automatic compaction is skipped
// because an earlier attempt failed or did not reduce the context below the
// threshold. Manual compaction bypasses the throttle.
var ErrCompactionThrottled = errors.New("compaction throttled")

// CompactionHealthOutcome describes one automatic compaction check.
// Attempted is false when the prompt was already below the threshold; Effective
// then tells the manager that any stale backoff state can be cleared.
type CompactionHealthOutcome struct {
	// AgentID scopes the health state to the agent that owns the session.
	AgentID      string
	Attempted    bool
	Effective    bool
	PromptTokens int
	Threshold    int
}

// CompactionHealthReporter is an optional extension implemented by context
// managers that throttle repeated ineffective or failing automatic compactions.
type CompactionHealthReporter interface {
	RecordCompactionHealth(ctx context.Context, sessionKey string, outcome CompactionHealthOutcome)
}

// PrepareCompactionRequest asks a context manager to prepare a compaction
// summary in the background, without mutating the live session.
type PrepareCompactionRequest struct {
	SessionKey string
	// Protection optionally overrides the agent's head/tail policy (for
	// example the active model's policy during a tool loop).
	Protection *ContextProtection
	// ActiveTurnMessages are the messages persisted by the turn in progress.
	// They must never be folded into the prepared summary. Empty means the
	// turn has ended and all history is eligible.
	ActiveTurnMessages []providers.Message
}

// ApplyPreparedCompactionRequest asks a context manager to splice a ready
// prepared summary into the session.
type ApplyPreparedCompactionRequest struct {
	SessionKey string
	Protection *ContextProtection
	// ActiveTurnMessages is the number of trailing messages persisted by the
	// turn in progress. They must never be folded into the prepared summary.
	ActiveTurnMessages int
}

// PreparedCompactionStatus is the outcome of trying to apply a prepared
// compaction before an LLM call.
type PreparedCompactionStatus int

const (
	// PreparedCompactionNone means no usable prepared summary exists.
	PreparedCompactionNone PreparedCompactionStatus = iota
	// PreparedCompactionRunning means a matching preparation pass is still in
	// progress; the caller may proceed uncompressed when the request fits.
	PreparedCompactionRunning
	// PreparedCompactionApplied means the prepared summary was spliced into
	// the session.
	PreparedCompactionApplied
)

// CompactionPreparer is an optional extension implemented by context managers
// that can summarize a snapshot of the session in the background and later
// splice that summary when its covered messages are still unchanged.
type CompactionPreparer interface {
	// StartPreparedCompaction snapshots the session and starts at most one
	// background preparation pass for it. It returns true when a new pass was
	// started.
	StartPreparedCompaction(ctx context.Context, req *PrepareCompactionRequest) bool
	// ApplyPreparedCompaction splices a ready prepared summary into the session
	// when it still matches the current transcript and policy.
	ApplyPreparedCompaction(ctx context.Context, req *ApplyPreparedCompactionRequest) (PreparedCompactionStatus, error)
	// CancelPreparedCompaction discards any ready or in-flight prepared
	// summary for the session.
	CancelPreparedCompaction(sessionKey string)
}

// IngestRequest is the input to Ingest.
type IngestRequest struct {
	SessionKey string            // session identifier
	Message    providers.Message // the message just persisted
}
