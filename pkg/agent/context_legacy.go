package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/sipeed/picoclaw/pkg/channels"
	"github.com/sipeed/picoclaw/pkg/commands"
	runtimeevents "github.com/sipeed/picoclaw/pkg/events"
	"github.com/sipeed/picoclaw/pkg/logger"
	"github.com/sipeed/picoclaw/pkg/providers"
)

const (
	// maxIneffectiveCompactions disables automatic threshold compaction after
	// this many attempts fail to bring the prompt below the threshold. Manual
	// /compact always bypasses the breaker and gives the session a fresh start.
	maxIneffectiveCompactions = 2

	// maxCompactionHealthEntries bounds the per-session health map. Losing an
	// entry only re-enables automatic compaction, so clearing the map is safe.
	maxCompactionHealthEntries = 256

	// Failure cooldowns escalate with consecutive failed automatic attempts.
	compactionCooldownFirst  = time.Minute
	compactionCooldownSecond = 5 * time.Minute
	compactionCooldownMax    = 15 * time.Minute
)

// compactionHealthState tracks automatic threshold compaction for one session.
// It is guarded by legacyContextManager.healthMu.
type compactionHealthState struct {
	lastAttempt time.Time
	// turnID is the turn that produced the failure and ineffective counters.
	// The verdict does not necessarily hold for the next turn: while a turn
	// runs, compaction cannot fold its protected tail, so a prompt that stays
	// over the threshold may be structural, but once the turn ends that tail is
	// ordinary history and can be summarized.
	turnID string
	// failureCount counts consecutive automatic attempts that errored or made
	// no progress. It drives the cooldown.
	failureCount int
	// ineffectiveCount counts consecutive measured compactions that left the
	// prompt at or above the threshold. It drives the automatic-compaction
	// breaker.
	ineffectiveCount int
	cooldownUntil    time.Time
}

// legacyContextManager wraps the existing summarization/compression logic
// as a ContextManager implementation. It is the default when no other
// ContextManager is configured.
type legacyContextManager struct {
	al          *AgentLoop
	summarizing sync.Map // dedup so /compact and threshold compaction never truncate one session concurrently

	// now is overridable in tests; nil means time.Now.
	now func() time.Time

	healthMu sync.Mutex
	health   map[string]*compactionHealthState
}

func (m *legacyContextManager) currentTime() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func compactionHealthKey(agent *AgentInstance, sessionKey string) string {
	if agent != nil && agent.ID != "" {
		return agent.ID + ":" + sessionKey
	}
	return sessionKey
}

// healthStateLocked returns the state for key, creating it (and bounding the
// map) when absent. The caller must hold healthMu.
func (m *legacyContextManager) healthStateLocked(key string) *compactionHealthState {
	if m.health == nil {
		m.health = make(map[string]*compactionHealthState)
	}
	state := m.health[key]
	if state == nil {
		if len(m.health) >= maxCompactionHealthEntries {
			m.health = make(map[string]*compactionHealthState)
		}
		state = &compactionHealthState{}
		m.health[key] = state
	}
	return state
}

func (m *legacyContextManager) resetCompactionHealth(agent *AgentInstance, sessionKey string) {
	key := compactionHealthKey(agent, sessionKey)
	m.healthMu.Lock()
	delete(m.health, key)
	m.healthMu.Unlock()
}

// turnForSession returns the turn in progress for a session, preferring the one
// carried by ctx so a caller inside a turn cannot observe a newer one.
func (m *legacyContextManager) turnForSession(ctx context.Context, sessionKey string) *turnState {
	if ts := turnStateFromContext(ctx); ts != nil && ts.sessionKey == sessionKey {
		return ts
	}
	return m.al.getActiveTurnState(sessionKey)
}

// noteThresholdTurn records which turn owns an automatic threshold attempt and
// drops health produced by an earlier turn. While a turn runs, compaction cannot
// fold its protected tail; once the turn ends that tail is ordinary history, so
// the old verdict must not throttle a context it was never measured against. The
// turn ID (not the active-message count) is the signal: summarizeActiveTurn
// shrinks the turn's own record within the same turn.
func (m *legacyContextManager) noteThresholdTurn(
	ctx context.Context,
	agent *AgentInstance,
	sessionKey string,
) {
	ts := m.turnForSession(ctx, sessionKey)
	if ts == nil || ts.turnID == "" {
		return
	}

	key := compactionHealthKey(agent, sessionKey)
	m.healthMu.Lock()
	state := m.healthStateLocked(key)
	if state.turnID != "" && state.turnID != ts.turnID {
		state.failureCount = 0
		state.ineffectiveCount = 0
		state.cooldownUntil = time.Time{}
	}
	state.turnID = ts.turnID
	m.healthMu.Unlock()
}

func compactionFailureCooldown(failures int) time.Duration {
	switch {
	case failures <= 1:
		return compactionCooldownFirst
	case failures == 2:
		return compactionCooldownSecond
	default:
		return compactionCooldownMax
	}
}

// thresholdCompactionBlocked reports whether automatic threshold compaction
// must be skipped for this session, and why. Hard-budget paths (proactive and
// context-error retry) deliberately bypass this gate: they are the safety net
// that must still run when the provider is about to reject the request.
func (m *legacyContextManager) thresholdCompactionBlocked(
	agent *AgentInstance,
	sessionKey string,
) (bool, string) {
	key := compactionHealthKey(agent, sessionKey)
	now := m.currentTime()

	m.healthMu.Lock()
	state := m.health[key]
	if state == nil {
		m.healthMu.Unlock()
		return false, ""
	}
	ineffective := state.ineffectiveCount
	failures := state.failureCount
	cooldownUntil := state.cooldownUntil
	lastAttempt := state.lastAttempt
	m.healthMu.Unlock()

	if ineffective >= maxIneffectiveCompactions {
		return true, fmt.Sprintf(
			"context compaction did not reduce the prompt below the threshold after %d attempts (last attempt %s); run /compact to force it",
			ineffective,
			healthAge(now, lastAttempt),
		)
	}
	if now.Before(cooldownUntil) {
		return true, fmt.Sprintf(
			"context compaction is cooling down for %s after %d failed attempts",
			cooldownUntil.Sub(now).Round(time.Second),
			failures,
		)
	}
	return false, ""
}

func healthAge(now, then time.Time) string {
	if then.IsZero() {
		return "unknown"
	}
	age := now.Sub(then)
	if age < 0 {
		age = 0
	}
	return age.Round(time.Second).String() + " ago"
}

func (m *legacyContextManager) recordCompactionFailure(
	agent *AgentInstance,
	sessionKey string,
	cause error,
) {
	key := compactionHealthKey(agent, sessionKey)
	now := m.currentTime()

	m.healthMu.Lock()
	state := m.healthStateLocked(key)
	state.failureCount++
	state.lastAttempt = now
	cooldown := compactionFailureCooldown(state.failureCount)
	state.cooldownUntil = now.Add(cooldown)
	failures := state.failureCount
	cooldownUntil := state.cooldownUntil
	m.healthMu.Unlock()

	logger.WarnCF("agent", "Automatic context compaction failed; cooldown armed", map[string]any{
		"session_key":    sessionKey,
		"error":          cause.Error(),
		"failures":       failures,
		"cooldown":       cooldown.String(),
		"cooldown_until": cooldownUntil.Format(time.RFC3339),
	})
}

// recordCompactionSuccess clears the failure cooldown after a hard-budget
// recovery made progress. It leaves the ineffective breaker alone: only a
// threshold compaction measured below the threshold (or a manual reset) does
// that.
func (m *legacyContextManager) recordCompactionSuccess(agent *AgentInstance, sessionKey string) {
	key := compactionHealthKey(agent, sessionKey)
	now := m.currentTime()

	m.healthMu.Lock()
	if state := m.health[key]; state != nil {
		state.lastAttempt = now
		state.failureCount = 0
		state.cooldownUntil = time.Time{}
	}
	m.healthMu.Unlock()
}

// RecordCompactionHealth implements CompactionHealthReporter. It is called by
// CompactBeforeLLM after the rebuilt prompt has been measured.
func (m *legacyContextManager) RecordCompactionHealth(
	_ context.Context,
	sessionKey string,
	outcome CompactionHealthOutcome,
) {
	var key string
	if outcome.AgentID != "" {
		key = outcome.AgentID + ":" + sessionKey
	} else {
		key = compactionHealthKey(m.al.agentForSession(sessionKey), sessionKey)
	}
	now := m.currentTime()

	m.healthMu.Lock()
	if !outcome.Attempted {
		state := m.health[key]
		if state == nil {
			m.healthMu.Unlock()
			return
		}
		if outcome.Effective && (state.ineffectiveCount > 0 || state.failureCount > 0 ||
			!state.cooldownUntil.IsZero()) {
			state.ineffectiveCount = 0
			state.failureCount = 0
			state.cooldownUntil = time.Time{}
		}
		m.healthMu.Unlock()
		return
	}

	state := m.healthStateLocked(key)
	state.lastAttempt = now
	if outcome.Effective {
		state.ineffectiveCount = 0
		state.failureCount = 0
		state.cooldownUntil = time.Time{}
		m.healthMu.Unlock()
		return
	}
	state.ineffectiveCount++
	ineffective := state.ineffectiveCount
	m.healthMu.Unlock()

	logger.WarnCF("agent", "Context compaction did not bring the prompt below the threshold", map[string]any{
		"session_key":          sessionKey,
		"prompt_tokens":        outcome.PromptTokens,
		"threshold":            outcome.Threshold,
		"ineffective_attempts": ineffective,
	})
	if ineffective >= maxIneffectiveCompactions {
		logger.WarnCF("agent", "Automatic context compaction disabled for this session", map[string]any{
			"session_key":          sessionKey,
			"ineffective_attempts": ineffective,
			"remedy":               "run /compact to force a new attempt or /clear to reset",
		})
	}
}

func (m *legacyContextManager) Assemble(ctx context.Context, req *AssembleRequest) (*AssembleResponse, error) {
	// Legacy: read history from session, return as-is.
	// Budget enforcement happens in BuildMessages caller via
	// isOverContextBudget + forceCompression.
	// Assemble the history of the agent that owns the session, like Compact and
	// Clear do, so routed agents do not fall back to the default agent's store.
	agent := m.al.agentForSession(req.SessionKey)
	if agent == nil {
		return &AssembleResponse{}, nil
	}
	history, err := agent.Sessions.GetHistory(ctx, req.SessionKey)
	if err != nil {
		return nil, fmt.Errorf("assemble history: %w", err)
	}
	summary, err := agent.Sessions.GetSummary(ctx, req.SessionKey)
	if err != nil {
		return nil, fmt.Errorf("assemble summary: %w", err)
	}
	return &AssembleResponse{
		History: history,
		Summary: summary,
	}, nil
}

func (m *legacyContextManager) Compact(ctx context.Context, req *CompactRequest) error {
	completed := false
	if m != nil && m.al != nil && req != nil && req.Reason != ContextCompressReasonManual {
		m.al.notifyCompactionStateFromCtx(ctx, req.SessionKey, channels.CompactionStateRunning)
		defer func() {
			state := channels.CompactionStateIdle
			if completed {
				state = channels.CompactionStateCompleted
			}
			m.al.notifyCompactionStateFromCtx(ctx, req.SessionKey, state)
		}()
	}
	agent := m.al.agentForSession(req.SessionKey)
	if req.Reason == ContextCompressReasonThreshold {
		// A new turn changes what compaction can summarize; drop the previous
		// turn's verdict before consulting the throttle.
		m.noteThresholdTurn(ctx, agent, req.SessionKey)
		if blocked, reason := m.thresholdCompactionBlocked(agent, req.SessionKey); blocked {
			return fmt.Errorf("%w: %s", ErrCompactionThrottled, reason)
		}
	}
	switch req.Reason {
	case ContextCompressReasonProactive, ContextCompressReasonRetry:
		// Sync emergency compression — budget exceeded. Hard-budget paths bypass
		// the threshold throttle so a provider overflow can still recover.
		if result, ok := m.forceCompression(ctx, req.SessionKey, req.Protection); ok {
			completed = true
			m.recordCompactionSuccess(agent, req.SessionKey)
			m.al.emitEvent(
				runtimeevents.KindAgentContextCompress,
				m.al.newTurnEventScope(
					m.al.eventAgentIDForSession(ctx, req.SessionKey),
					req.SessionKey,
					nil,
				).meta(0, "forceCompression", "turn.context.compress"),
				ContextCompressPayload{
					Reason:             req.Reason,
					DroppedMessages:    result.DroppedMessages,
					SummarizedMessages: result.SummarizedMessages,
					RemainingMessages:  result.RemainingMessages,
					Attempts:           result.Attempts,
					Fallback:           result.Fallback,
					ArchivedPath:       result.ArchivedPath,
				},
			)
			// A successful summarization already published its own notice from
			// summarizeSession/summarizeActiveTurn. Only the destructive
			// fallback needs the emergency-compression wording.
			if result.DroppedMessages > 0 {
				m.al.notifyContextFeedbackFromCtx(
					ctx,
					req.SessionKey,
					formatContextCompactFeedback(result.DroppedMessages, result.RemainingMessages),
				)
			}
		}
	case ContextCompressReasonSummarize:
		// Legacy compacts synchronously right before an LLM call
		// (ContextCompressReasonThreshold), never after the turn.
	case ContextCompressReasonThreshold:
		// Same agent as Assemble, so the rebuilt prompt reads what was compacted.
		err := m.compactSession(ctx, agent, req)
		if err == nil {
			completed = true
		}
		if err != nil && !errors.Is(err, ErrCompactionInProgress) && ctx.Err() == nil {
			m.recordCompactionFailure(agent, req.SessionKey, err)
		}
		return err
	case ContextCompressReasonManual:
		// Manual compaction is the operator's escape hatch: it always bypasses
		// the cooldown and the ineffective breaker, and gives automatic
		// compaction a fresh start.
		err := m.compactSession(ctx, agent, req)
		if err == nil {
			completed = true
		}
		if !errors.Is(err, ErrCompactionInProgress) {
			m.resetCompactionHealth(agent, req.SessionKey)
		}
		if req.Outcome != nil {
			switch {
			case err == nil:
				req.Outcome.Compacted = true
				req.Outcome.Reason = commands.CompactReasonCompacted
			case errors.Is(err, ErrNothingToCompact):
				req.Outcome.Reason = commands.CompactReasonNoCandidates
			}
		}
		return err
	}
	return nil
}

// compactSession summarizes the session synchronously, for /compact and for the
// summarize threshold reached before an LLM call. When the threshold is what
// triggered it, it summarizes earlier Turns first, then the middle of the turn
// in progress, and as a last resort clears old tool outputs. ErrNothingToCompact
// means the session did not change.
func (m *legacyContextManager) compactSession(ctx context.Context, agent *AgentInstance, req *CompactRequest) error {
	if agent == nil || agent.Sessions == nil {
		return fmt.Errorf("sessions not initialized")
	}
	return m.withSummarizeLock(agent, req.SessionKey, func() error {
		return m.compactSessionLocked(ctx, agent, req)
	})
}

// withSummarizeLock serializes every path that rewrites a session's summary or
// history. Emergency overflow recovery uses it too, so a drop can never race a
// /compact or threshold summarization.
func (m *legacyContextManager) withSummarizeLock(agent *AgentInstance, sessionKey string, fn func() error) error {
	if agent == nil || agent.Sessions == nil {
		return fmt.Errorf("sessions not initialized")
	}
	summarizeKey := agent.ID + ":" + sessionKey
	if _, loading := m.summarizing.LoadOrStore(summarizeKey, true); loading {
		return ErrCompactionInProgress
	}
	defer m.summarizing.Delete(summarizeKey)
	return fn()
}

func (m *legacyContextManager) compactSessionLocked(
	ctx context.Context,
	agent *AgentInstance,
	req *CompactRequest,
) error {
	// /compact reports its own outcome; the threshold path notifies the turn's chat.
	var ts *turnState
	if req.Reason == ContextCompressReasonThreshold {
		ts = m.turnForSession(ctx, req.SessionKey)
	}
	if m.summarizeSession(ctx, agent, req.SessionKey, ts, req.Instructions, req.Protection) {
		return nil
	}
	if req.Reason == ContextCompressReasonThreshold {
		// Nothing older than the turn left: summarize the turn's own middle.
		if ts != nil && m.summarizeActiveTurn(ctx, agent, req.SessionKey, ts, req.Protection) {
			return nil
		}
		if remaining, ok := m.pruneSessionToolResults(ctx, agent, req.SessionKey, ts, req.Protection); ok {
			m.al.emitEvent(
				runtimeevents.KindAgentContextCompress,
				m.al.newTurnEventScope(agent.ID, req.SessionKey, nil).
					meta(0, "compactSession", "turn.context.compress"),
				ContextCompressPayload{Reason: req.Reason, RemainingMessages: remaining},
			)
			return nil
		}
	}
	return ErrNothingToCompact
}

func (m *legacyContextManager) Ingest(_ context.Context, _ *IngestRequest) error {
	// Legacy: no-op. Messages are persisted by Sessions JSONL.
	return nil
}

func (m *legacyContextManager) Clear(ctx context.Context, sessionKey string) error {
	// Routed (non-default) agents keep history in their own session store,
	// so resolve the owning agent instead of assuming the default one.
	agent := m.al.agentForSession(sessionKey)
	if agent == nil || agent.Sessions == nil {
		return fmt.Errorf("sessions not initialized")
	}
	m.resetCompactionHealth(agent, sessionKey)
	warnSessionStoreError(sessionKey, "set history", agent.Sessions.SetHistory(ctx, sessionKey, []providers.Message{}))
	warnSessionStoreError(sessionKey, "set summary", agent.Sessions.SetSummary(ctx, sessionKey, ""))
	return agent.Sessions.Save(ctx, sessionKey)
}

// historyLimitForTurn returns the end of the history region eligible for
// compaction: the start of the turn in progress when its persisted record still
// matches the history tail, or len(history) when ts is nil. activeLen is the
// number of trailing messages owned by the turn.
func historyLimitForTurn(history []providers.Message, ts *turnState) (compactableEnd, activeLen int) {
	if ts == nil {
		return len(history), 0
	}
	activeLen = matchingTurnMessageTail(history, ts.persistedMessagesSnapshot())
	return len(history) - activeLen, activeLen
}

// keepHeadAndTail assembles the compacted history from the protected prefix and
// the retained tail.
func keepHeadAndTail(history []providers.Message, headEnd, tailStart int) []providers.Message {
	kept := make([]providers.Message, 0, headEnd+len(history)-tailStart)
	kept = append(kept, history[:headEnd]...)
	kept = append(kept, history[tailStart:]...)
	return kept
}

// appendMessagesAddedSince returns kept followed by the messages appended to the
// session after snapshot, or nil when the stored history no longer has snapshot
// as its prefix.
func appendMessagesAddedSince(
	current, snapshot, kept []providers.Message,
) []providers.Message {
	if len(current) < len(snapshot) {
		return nil
	}
	if !messageSlicesEquivalent(current[:len(snapshot)], snapshot) {
		return nil
	}
	if len(current) == len(snapshot) {
		return kept
	}
	extended := make([]providers.Message, 0, len(kept)+len(current)-len(snapshot))
	extended = append(extended, kept...)
	extended = append(extended, current[len(snapshot):]...)
	return extended
}

// pruneSessionToolResults applies the head/tail protection to the stored
// history and reports the resulting message count. When ts is the turn in
// progress, its newest keepActiveRounds rounds are kept whole as well: the
// newest round holds results the model has not seen yet.
func (m *legacyContextManager) pruneSessionToolResults(
	ctx context.Context,
	agent *AgentInstance,
	sessionKey string,
	ts *turnState,
	protectionOverride *ContextProtection,
) (remaining int, ok bool) {
	history, err := agent.Sessions.GetHistory(ctx, sessionKey)
	if err != nil {
		warnSessionStoreError(sessionKey, "get history", err)
		return 0, false
	}

	compactableEnd, activeLen := historyLimitForTurn(history, ts)
	activeEnd := len(history)
	if ts != nil {
		// Older rounds of the active turn are prunable; its newest
		// keepActiveRounds rounds and the turn's opening message are not.
		activeEnd = activeTurnPruneEnd(history, ts.persistedMessagesSnapshot())
	}

	protection := computeHistoryProtectionWith(history, compactableEnd, agent, protectionOverride)
	pruned := pruneProtectedHistory(history, protection, agent)
	if activeEnd > compactableEnd {
		if pruneToolResultsInRange(history, compactableEnd, activeEnd, agent.Workspace) {
			pruned = true
		}
	}
	if !pruned {
		return 0, false
	}
	if activeLen > 0 {
		// The turn's record must keep matching the session, or the active turn
		// (and the hard-abort restore point) would shrink to the unpruned tail.
		ts.replacePersistedMessages(history[len(history)-activeLen:])
	}
	warnSessionStoreError(sessionKey, "set history", agent.Sessions.SetHistory(ctx, sessionKey, history))
	warnSessionStoreError(sessionKey, "save", agent.Sessions.Save(ctx, sessionKey))
	return len(history), true
}

type compressionResult struct {
	DroppedMessages    int
	RemainingMessages  int
	SummarizedMessages int
	// Attempts counts the bounded recovery steps tried in this call: lossless
	// tool pruning, summarization of earlier turns, summarization of the
	// active turn's middle, and the destructive drop fallback.
	Attempts int
	// Fallback is true when summarization was impossible and the oldest turns
	// had to be dropped.
	Fallback bool
	// ArchivedPath is the pre-compression transcript archive written before a
	// destructive fallback.
	ArchivedPath string
}

// storedHistoryLen returns the persisted history length, falling back to the
// caller's count when the store cannot be read.
func storedHistoryLen(agent *AgentInstance, sessionKey string, fallback int) int {
	history, err := agent.Sessions.GetHistory(context.Background(), sessionKey)
	if err != nil {
		warnSessionStoreError(sessionKey, "get history", err)
		return fallback
	}
	return len(history)
}

// forceCompression reduces context when the limit is hit, least destructively
// first. It tries lossless tool-output pruning, then summarizes earlier Turns
// and the middle of the active Turn. Only when neither can make progress does
// it archive the full transcript and drop the oldest ~50% of Turns (a Turn is
// a complete user→LLM→response cycle, as defined in #1316), keeping the
// protected head and active turn where possible, so tool-call sequences are
// never split and the dropped content stays recoverable.
func (m *legacyContextManager) forceCompression(
	ctx context.Context,
	sessionKey string,
	protection *ContextProtection,
) (compressionResult, bool) {
	agent := m.al.agentForSession(sessionKey)
	if agent == nil || agent.Sessions == nil {
		return compressionResult{}, false
	}
	if ctx == nil {
		ctx = context.Background()
	}

	// Hold the same per-session lock as /compact and threshold compaction for
	// the whole recovery, including the destructive fallback: a drop must not
	// race a summarization that is rewriting the same session.
	var result compressionResult
	var ok bool
	if err := m.withSummarizeLock(agent, sessionKey, func() error {
		result, ok = m.forceCompressionLocked(ctx, agent, sessionKey, protection)
		return nil
	}); err != nil {
		logger.WarnCF("agent", "Overflow compression skipped; another summarization is in progress", map[string]any{
			"session_key": sessionKey,
			"error":       err.Error(),
		})
		return compressionResult{}, false
	}
	return result, ok
}

func (m *legacyContextManager) forceCompressionLocked(
	ctx context.Context,
	agent *AgentInstance,
	sessionKey string,
	protection *ContextProtection,
) (compressionResult, bool) {
	history, err := agent.Sessions.GetHistory(ctx, sessionKey)
	if err != nil {
		warnSessionStoreError(sessionKey, "get history", err)
		history = []providers.Message{}
	}
	// Keep the pre-prune transcript: if the fallback has to drop turns, this is
	// the copy written to disk before the session loses them.
	originalHistory := cloneMessagesForArchive(history)
	result := compressionResult{Attempts: 1}

	// Resolve the turn in progress before pruning. pruneSessionToolResults both
	// protects the turn's newest rounds and keeps its persisted-message record
	// in sync with the session, so the rebuild and any later summarization see
	// the same active-turn boundary as the store.
	ts := m.turnForSession(ctx, sessionKey)

	// 1. Lossless tool-output pruning: no LLM call, no message loss.
	if remaining, pruned := m.pruneSessionToolResults(ctx, agent, sessionKey, ts, protection); pruned {
		result.RemainingMessages = remaining
		logger.InfoCF("agent", "Overflow compression pruned old tool outputs", map[string]any{
			"session_key": sessionKey,
			"attempts":    result.Attempts,
			"new_count":   remaining,
		})
		return result, true
	}

	// 2. Summarize earlier Turns, then the active Turn's middle. This mirrors
	// threshold compaction and never splits a tool-call sequence.
	result.Attempts = 2
	if m.summarizeSession(ctx, agent, sessionKey, ts, "", protection) {
		remaining := storedHistoryLen(agent, sessionKey, len(originalHistory))
		result.RemainingMessages = remaining
		if remaining < len(originalHistory) {
			result.SummarizedMessages = len(originalHistory) - remaining
		}
		logger.InfoCF("agent", "Overflow compression summarized history before dropping turns", map[string]any{
			"session_key": sessionKey,
			"attempts":    result.Attempts,
			"summarized":  result.SummarizedMessages,
			"remaining":   remaining,
		})
		return result, true
	}
	if ts != nil {
		result.Attempts = 3
		if m.summarizeActiveTurn(ctx, agent, sessionKey, ts, protection) {
			remaining := storedHistoryLen(agent, sessionKey, len(originalHistory))
			result.RemainingMessages = remaining
			if remaining < len(originalHistory) {
				result.SummarizedMessages = len(originalHistory) - remaining
			}
			logger.InfoCF(
				"agent",
				"Overflow compression summarized the active turn before dropping turns",
				map[string]any{
					"session_key": sessionKey,
					"attempts":    result.Attempts,
					"summarized":  result.SummarizedMessages,
					"remaining":   remaining,
				},
			)
			return result, true
		}
	}
	if ctx.Err() != nil {
		// The caller was canceled (hard abort): a half-finished recovery must
		// not turn into a destructive drop.
		return compressionResult{}, false
	}
	if len(history) <= 2 {
		return compressionResult{}, false
	}

	// 3. Last resort: archive the full pre-compression transcript, then drop
	// the oldest ~50% of Turns. Without a durable archive we refuse to drop.
	result.Attempts++
	archivedPath, archiveErr := archiveOverflowHistory(agent.Workspace, sessionKey, originalHistory)
	if archiveErr != nil {
		logger.WarnCF("agent", "Refusing destructive overflow compression: transcript archive failed", map[string]any{
			"session_key": sessionKey,
			"error":       archiveErr.Error(),
		})
		return compressionResult{}, false
	}

	compactableEnd, _ := historyLimitForTurn(history, ts)
	historyProtection := computeHistoryProtectionWith(history, compactableEnd, agent, protection)
	turns := parseTurnBoundaries(history)
	var mid int
	if len(turns) >= 2 {
		mid = turns[len(turns)/2]
	} else {
		mid = findSafeBoundary(history, len(history)/2)
	}
	if compactableEnd > 0 && mid > compactableEnd {
		// Never cut into the active turn when older history can be dropped
		// instead; a steering message inside the turn is not a safe cut.
		mid = compactableEnd
	}

	var keptHistory []providers.Message
	keptHead := false
	if mid <= 0 {
		for i := len(history) - 1; i >= 0; i-- {
			if history[i].Role == "user" {
				keptHistory = []providers.Message{history[i]}
				break
			}
		}
	} else if mid > historyProtection.headEnd {
		// Keep the protected opening and the newest half: drop the middle,
		// not the first instruction. The fallback below still drops the head
		// when there is no room for a middle.
		keptHistory = keepHeadAndTail(history, historyProtection.headEnd, mid)
		keptHead = historyProtection.headEnd > 0
	} else {
		keptHistory = history[mid:]
	}

	droppedCount := len(history) - len(keptHistory)

	existingSummary, err := agent.Sessions.GetSummary(ctx, sessionKey)
	if err != nil {
		// Without the existing summary the archive note would overwrite context
		// we cannot reconstruct, so the transcript stays intact.
		warnSessionStoreError(sessionKey, "get summary", err)
		return compressionResult{}, false
	}
	if ctx.Err() != nil {
		// Cancellation can arrive while the archive is written; a canceled
		// recovery must not turn into a destructive drop.
		return compressionResult{}, false
	}
	compressionNote := fmt.Sprintf(
		"[Emergency compression dropped %d oldest messages due to context limit; "+
			"the full transcript was archived at %s before the drop. "+
			"Read it with read_file if details are needed.]",
		droppedCount, archivedPath,
	)
	if keptHead {
		compressionNote = fmt.Sprintf(
			"[Emergency compression dropped %d messages from the middle due to context limit; "+
				"the full transcript was archived at %s before the drop. "+
				"Read it with read_file if details are needed.]",
			droppedCount, archivedPath,
		)
	}
	if existingSummary != "" {
		compressionNote = existingSummary + "\n\n" + compressionNote
	}

	// Persist the pointer before dropping the messages it points at. Without
	// this note the model cannot find the archive, so a failed write keeps the
	// transcript.
	if err := agent.Sessions.SetSummary(ctx, sessionKey, compressionNote); err != nil {
		warnSessionStoreError(sessionKey, "set summary", err)
		return compressionResult{}, false
	}
	if ctx.Err() != nil {
		// The summary was written but the caller is gone: undo the note and keep
		// the transcript.
		warnSessionStoreError(
			sessionKey,
			"restore summary",
			agent.Sessions.SetSummary(context.WithoutCancel(ctx), sessionKey, existingSummary),
		)
		return compressionResult{}, false
	}
	if err := agent.Sessions.SetHistory(ctx, sessionKey, keptHistory); err != nil {
		warnSessionStoreError(sessionKey, "set history", err)
		// A summary that announces a drop must not outlive a failed history
		// write.
		warnSessionStoreError(
			sessionKey,
			"restore summary",
			agent.Sessions.SetSummary(context.WithoutCancel(ctx), sessionKey, existingSummary),
		)
		return compressionResult{}, false
	}
	warnSessionStoreError(sessionKey, "save", agent.Sessions.Save(ctx, sessionKey))

	logger.WarnCF("agent", "Forced compression executed", map[string]any{
		"session_key":   sessionKey,
		"attempts":      result.Attempts,
		"dropped_msgs":  droppedCount,
		"new_count":     len(keptHistory),
		"archived_path": archivedPath,
	})

	result.DroppedMessages = droppedCount
	result.RemainingMessages = len(keptHistory)
	result.Fallback = true
	result.ArchivedPath = archivedPath
	return result, true
}

// summarizeSession summarizes the middle between the protected head and tail,
// synchronously. focus, when non-empty, tells the summarizer which details to
// preserve. It reports whether a summary was applied.
func (m *legacyContextManager) summarizeSession(
	parent context.Context,
	agent *AgentInstance,
	sessionKey string,
	ts *turnState,
	focus string,
	protectionOverride *ContextProtection,
) bool {
	ctx, cancel := context.WithTimeout(parent, 120*time.Second)
	defer cancel()

	history, err := agent.Sessions.GetHistory(ctx, sessionKey)
	if err != nil {
		warnSessionStoreError(sessionKey, "get history", err)
		history = []providers.Message{}
	}
	summary, err := agent.Sessions.GetSummary(ctx, sessionKey)
	if err != nil {
		warnSessionStoreError(sessionKey, "get summary", err)
		summary = ""
	}

	// The turn in progress is never cut: a steering message inside it is a user
	// message too, and would otherwise look like a Turn boundary.
	compactableEnd, _ := historyLimitForTurn(history, ts)
	protection := computeHistoryProtectionWith(history, compactableEnd, agent, protectionOverride)
	if !protection.ok {
		return false
	}
	safeCut := protection.snappedTailStart
	if safeCut <= protection.headEnd || safeCut > compactableEnd {
		return false
	}
	toSummarize := history[protection.headEnd:safeCut]
	keptHistory := keepHeadAndTail(history, protection.headEnd, safeCut)

	maxMessageTokens := agent.ContextWindow / 2
	validMessages := make([]providers.Message, 0)
	omitted := false

	for _, msg := range toSummarize {
		if msg.Role != "user" && msg.Role != "assistant" {
			continue
		}
		msgTokens := len(msg.Content) / 2
		if msgTokens > maxMessageTokens {
			omitted = true
			continue
		}
		validMessages = append(validMessages, msg)
	}

	if len(validMessages) == 0 {
		return false
	}

	const (
		maxSummarizationMessages = 10
		llmMaxRetries            = 3
	)

	var finalSummary string
	if len(validMessages) > maxSummarizationMessages {
		mid := len(validMessages) / 2
		mid = m.findNearestUserMessage(validMessages, mid)

		part1 := validMessages[:mid]
		part2 := validMessages[mid:]

		s1, _ := m.summarizeBatch(ctx, agent, part1, "", focus)
		s2, _ := m.summarizeBatch(ctx, agent, part2, "", focus)

		mergePrompt := fmt.Sprintf(
			"Merge these two conversation summaries into one cohesive summary:%s\n\n1: %s\n\n2: %s",
			focusInstruction(focus), s1, s2,
		)

		resp, err := m.retryLLMCall(ctx, agent, mergePrompt, llmMaxRetries)
		if err == nil && resp.Content != "" {
			finalSummary = resp.Content
		} else {
			finalSummary = s1 + " " + s2
		}
	} else {
		finalSummary, _ = m.summarizeBatch(ctx, agent, validMessages, summary, focus)
	}

	if omitted && finalSummary != "" {
		finalSummary += "\n[Note: Some oversized messages were omitted from this summary for efficiency.]"
	}

	// A canceled caller (hard abort) must not turn a half-finished summarization
	// into a degraded summary that replaces the real history.
	if parent.Err() != nil {
		return false
	}

	if finalSummary != "" {
		// Do not overwrite messages appended to the session while the summary
		// was generated: the summary only covers the snapshot.
		current, err := agent.Sessions.GetHistory(ctx, sessionKey)
		if err != nil {
			warnSessionStoreError(sessionKey, "get history after summary", err)
			return false
		}
		keptHistory = appendMessagesAddedSince(current, history, keptHistory)
		if keptHistory == nil {
			logger.WarnCF("agent", "Skipping summarization: session changed while summarizing", map[string]any{
				"session_key": sessionKey,
			})
			return false
		}
		keepCount := len(keptHistory)

		warnSessionStoreError(sessionKey, "set summary", agent.Sessions.SetSummary(ctx, sessionKey, finalSummary))
		warnSessionStoreError(
			sessionKey,
			"set history",
			agent.Sessions.SetHistory(ctx, sessionKey, keptHistory),
		)
		warnSessionStoreError(sessionKey, "save", agent.Sessions.Save(ctx, sessionKey))
		m.al.emitEvent(
			runtimeevents.KindAgentSessionSummarize,
			m.al.newTurnEventScope(agent.ID, sessionKey, nil).meta(0, "summarizeSession", "turn.session.summarize"),
			SessionSummarizePayload{
				SummarizedMessages: len(validMessages),
				KeptMessages:       keepCount,
				SummaryLen:         len(finalSummary),
				OmittedOversized:   omitted,
			},
		)
		m.al.notifyContextFeedback(
			ts,
			formatContextSummarizeFeedback(len(validMessages), keepCount),
		)
		return true
	}
	return false
}

// findNearestUserMessage finds the nearest user message to the given index.
// It searches backward first, then forward if no user message is found.
func (m *legacyContextManager) findNearestUserMessage(messages []providers.Message, mid int) int {
	originalMid := mid

	for mid > 0 && messages[mid].Role != "user" {
		mid--
	}

	if messages[mid].Role == "user" {
		return mid
	}

	mid = originalMid
	for mid < len(messages) && messages[mid].Role != "user" {
		mid++
	}

	if mid < len(messages) {
		return mid
	}

	return originalMid
}

// retryLLMCall calls the LLM with retry logic.
func (m *legacyContextManager) retryLLMCall(
	ctx context.Context,
	agent *AgentInstance,
	prompt string,
	maxRetries int,
) (*providers.LLMResponse, error) {
	const llmTemperature = 0.3

	var resp *providers.LLMResponse
	var err error
	// The provider wants the model ID, not the model_list alias agent.Model holds.
	target := agent.compactionTarget(m.al.cfg)
	maxTokens := agent.MaxTokens
	if m.al.cfg != nil {
		maxTokens = target.maxTokens(&m.al.cfg.Agents.Defaults, maxTokens)
	}
	opts := map[string]any{
		"max_tokens":       maxTokens,
		"temperature":      llmTemperature,
		"prompt_cache_key": agent.ID,
	}
	target.applyThinking(opts, agent.ID)

	for attempt := 0; attempt < maxRetries; attempt++ {
		m.al.activeRequestsInc()
		resp, err = func() (*providers.LLMResponse, error) {
			defer m.al.activeRequestsDec()
			return chatRetryingTransient(
				ctx,
				target.provider,
				[]providers.Message{{Role: "user", Content: prompt}},
				nil,
				target.model,
				opts,
				llmRetryFromConfig(m.al.cfg),
			)
		}()

		if err == nil && resp != nil && resp.Content != "" {
			return resp, nil
		}
		// A transient failure was already retried with backoff.
		if _, transient := transientLLMRetryReason(err); transient {
			break
		}
		if attempt < maxRetries-1 {
			time.Sleep(time.Duration(attempt+1) * 100 * time.Millisecond)
		}
	}

	return resp, err
}

// summarizeBatch summarizes a batch of messages.
func (m *legacyContextManager) summarizeBatch(
	ctx context.Context,
	agent *AgentInstance,
	batch []providers.Message,
	existingSummary string,
	focus string,
) (string, error) {
	const (
		llmMaxRetries             = 3
		fallbackMinContentLength  = 200
		fallbackMaxContentPercent = 10
	)

	var sb strings.Builder
	sb.WriteString("Provide a concise summary of this conversation segment, preserving core context and key points.")
	sb.WriteString(focusInstruction(focus))
	sb.WriteString("\n")
	if existingSummary != "" {
		sb.WriteString("Existing context: ")
		sb.WriteString(existingSummary)
		sb.WriteString("\n")
	}
	sb.WriteString("\nCONVERSATION:\n")
	for _, msg := range batch {
		fmt.Fprintf(&sb, "%s: %s\n", msg.Role, msg.Content)
	}
	prompt := sb.String()

	response, err := m.retryLLMCall(ctx, agent, prompt, llmMaxRetries)
	if err == nil && response.Content != "" {
		return strings.TrimSpace(response.Content), nil
	}

	var fallback strings.Builder
	if existingSummary != "" {
		fallback.WriteString(existingSummary)
		fallback.WriteString("\n\n")
	}
	fallback.WriteString("Conversation summary: ")
	for i, msg := range batch {
		if i > 0 {
			fallback.WriteString(" | ")
		}
		content := strings.TrimSpace(msg.Content)
		runes := []rune(content)
		if len(runes) == 0 {
			fallback.WriteString(fmt.Sprintf("%s: ", msg.Role))
			continue
		}

		keepLength := len(runes) * fallbackMaxContentPercent / 100
		if keepLength < fallbackMinContentLength {
			keepLength = fallbackMinContentLength
		}
		if keepLength > len(runes) {
			keepLength = len(runes)
		}

		content = string(runes[:keepLength])
		if keepLength < len(runes) {
			content += "..."
		}
		fallback.WriteString(fmt.Sprintf("%s: %s", msg.Role, content))
	}
	return fallback.String(), nil
}

// focusInstruction renders the user's /compact focus as a prompt sentence
// (empty when no focus was given).
func focusInstruction(focus string) string {
	if focus == "" {
		return ""
	}
	return " Pay particular attention to preserving details about: " + focus + "."
}
