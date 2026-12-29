// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

const (
	// preparedCompactionBandPercent is how far below the summarize threshold
	// the prompt may sit before a background summary is prepared. It gives the
	// summarization call time to finish during tool execution or between turns
	// instead of blocking the next reply.
	preparedCompactionBandPercent = 12
	// preparedCompactionTimeout bounds one background summary pass. It matches
	// the synchronous summarization timeout.
	preparedCompactionTimeout = 120 * time.Second
	// maxPreparedCompactions bounds the per-manager prepared-summary map.
	maxPreparedCompactions = 256
)

// preparedCompaction is a summary generated off the live session snapshot. It
// is spliced only when the covered prefix and baseline summary are unchanged.
type preparedCompaction struct {
	headEnd           int
	cutEnd            int
	prefixHash        [sha256.Size]byte
	baseSummaryHash   [sha256.Size]byte
	summary           string
	baseSummaryTokens int
	replacedTokens    int
}

// preparedCompactionEntry tracks one session's prepared pass. done is closed
// once the background pass has finished; result is set before the close when a
// usable summary was produced.
type preparedCompactionEntry struct {
	sessionKey string
	agentID    string
	startedAt  time.Time
	done       chan struct{}
	cancel     context.CancelFunc
	result     *preparedCompaction
}

// preparedCompactionBandFloor is the prompt size at which background
// preparation begins below threshold.
func preparedCompactionBandFloor(threshold int) int {
	if threshold <= 0 {
		return 0
	}
	floor := threshold * (100 - preparedCompactionBandPercent) / 100
	if floor < 1 {
		return 1
	}
	return floor
}

// StartPreparedCompaction snapshots the session and starts at most one
// background summary pass. The live session, summary, compaction health and
// failure cooldowns are not modified by the pass; only ApplyPreparedCompaction
// splices its result.
func (m *legacyContextManager) StartPreparedCompaction(
	ctx context.Context,
	req *PrepareCompactionRequest,
) bool {
	if m == nil || req == nil || m.al == nil || req.SessionKey == "" {
		return false
	}
	agent := m.al.agentForSession(req.SessionKey)
	if agent == nil || agent.Sessions == nil {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return false
	}

	key := compactionHealthKey(agent, req.SessionKey)
	m.preparedMu.Lock()
	existing := m.prepared[key]
	m.preparedMu.Unlock()
	if existing != nil {
		return false
	}

	history, err := agent.Sessions.GetHistory(ctx, req.SessionKey)
	if err != nil {
		warnSessionStoreError(req.SessionKey, "get history for prepared compaction", err)
		return false
	}
	summary, err := agent.Sessions.GetSummary(ctx, req.SessionKey)
	if err != nil {
		warnSessionStoreError(req.SessionKey, "get summary for prepared compaction", err)
		summary = ""
	}
	activeSnapshot := append([]providers.Message(nil), req.ActiveTurnMessages...)
	var protectionOverride *ContextProtection
	if req.Protection != nil {
		copied := *req.Protection
		protectionOverride = &copied
	}

	m.preparedMu.Lock()
	if m.prepared == nil {
		m.prepared = make(map[string]*preparedCompactionEntry)
	}
	if existing := m.prepared[key]; existing != nil {
		m.preparedMu.Unlock()
		return false
	}
	m.prunePreparedLocked()
	passCtx, cancel := context.WithTimeout(context.Background(), preparedCompactionTimeout)
	entry := &preparedCompactionEntry{
		sessionKey: req.SessionKey,
		agentID:    agent.ID,
		startedAt:  time.Now(),
		done:       make(chan struct{}),
		cancel:     cancel,
	}
	m.prepared[key] = entry
	m.preparedMu.Unlock()

	go m.runPreparedCompaction(
		passCtx,
		cancel,
		key,
		agent,
		req.SessionKey,
		history,
		summary,
		activeSnapshot,
		protectionOverride,
		entry,
	)
	return true
}

func (m *legacyContextManager) runPreparedCompaction(
	passCtx context.Context,
	cancel context.CancelFunc,
	key string,
	agent *AgentInstance,
	sessionKey string,
	history []providers.Message,
	baseSummary string,
	activeMessages []providers.Message,
	protectionOverride *ContextProtection,
	entry *preparedCompactionEntry,
) {
	ready := false
	defer func() {
		cancel()
		if !ready {
			m.forgetPreparedEntry(key, entry)
		}
		close(entry.done)
	}()

	compactableEnd := len(history)
	if len(activeMessages) > 0 {
		activeLen := matchingTurnMessageTail(history, activeMessages)
		compactableEnd -= activeLen
	}
	if compactableEnd < 0 {
		compactableEnd = 0
	}
	protection := computeHistoryProtectionWith(history, compactableEnd, agent, protectionOverride)
	if !protection.ok {
		return
	}
	safeCut := protection.snappedTailStart
	if safeCut <= protection.headEnd || safeCut > compactableEnd {
		return
	}
	toSummarize := history[protection.headEnd:safeCut]
	transcript := m.turnTranscript(toSummarize)
	if len(transcript) == 0 {
		return
	}
	replacedTokens := 0
	for _, msg := range toSummarize {
		replacedTokens += estimateMessageTokensForProvider(agent.Provider, msg)
	}
	baseSummaryTokens := summaryTokensForProvider(agent.Provider, baseSummary)
	prefixHash := preparedPrefixHash(history, safeCut)
	baseSummaryHash := sha256.Sum256([]byte(baseSummary))

	logger.InfoCF("agent", "Preparing compaction summary in background", map[string]any{
		"session_key": sessionKey,
		"agent_id":    agent.ID,
		"head_end":    protection.headEnd,
		"cut_end":     safeCut,
		"messages":    len(toSummarize),
	})

	finalSummary := m.summarizeTranscript(passCtx, agent, transcript, baseSummary, "")
	if passCtx.Err() != nil || finalSummary == "" {
		return
	}
	newSummaryTokens := summaryTokensForProvider(agent.Provider, finalSummary)
	if newSummaryTokens >= replacedTokens+baseSummaryTokens {
		logger.DebugCF("agent", "Discarding prepared compaction that would not shrink context", map[string]any{
			"session_key":       sessionKey,
			"summary_tokens":    newSummaryTokens,
			"replaced_tokens":   replacedTokens,
			"base_summary_toks": baseSummaryTokens,
		})
		return
	}

	result := &preparedCompaction{
		headEnd:           protection.headEnd,
		cutEnd:            safeCut,
		prefixHash:        prefixHash,
		baseSummaryHash:   baseSummaryHash,
		summary:           finalSummary,
		baseSummaryTokens: baseSummaryTokens,
		replacedTokens:    replacedTokens,
	}
	m.preparedMu.Lock()
	if m.prepared[key] != entry {
		m.preparedMu.Unlock()
		return
	}
	entry.result = result
	ready = true
	m.preparedMu.Unlock()

	logger.InfoCF("agent", "Prepared compaction summary is ready", map[string]any{
		"session_key": sessionKey,
		"agent_id":    agent.ID,
		"messages":    len(toSummarize),
		"summary_len": len(finalSummary),
		"duration_ms": time.Since(entry.startedAt).Milliseconds(),
	})
}

// ApplyPreparedCompaction checks the current session against a prepared
// summary and splices it when the covered prefix, baseline summary and
// protection policy still match. Newer messages remain in the unprotected tail.
func (m *legacyContextManager) ApplyPreparedCompaction(
	ctx context.Context,
	req *CompactRequest,
) (PreparedCompactionStatus, error) {
	if m == nil || req == nil || req.SessionKey == "" || m.al == nil {
		return PreparedCompactionNone, nil
	}
	agent := m.al.agentForSession(req.SessionKey)
	if agent == nil || agent.Sessions == nil {
		return PreparedCompactionNone, nil
	}
	key := compactionHealthKey(agent, req.SessionKey)

	m.preparedMu.Lock()
	entry := m.prepared[key]
	if entry == nil {
		m.preparedMu.Unlock()
		return PreparedCompactionNone, nil
	}
	select {
	case <-entry.done:
		result := entry.result
		m.preparedMu.Unlock()
		if result == nil {
			m.forgetPreparedEntry(key, entry)
			return PreparedCompactionNone, nil
		}
		return m.splicePreparedCompaction(ctx, agent, req, key, entry, result)
	default:
		m.preparedMu.Unlock()
		return PreparedCompactionRunning, nil
	}
}

func (m *legacyContextManager) splicePreparedCompaction(
	ctx context.Context,
	agent *AgentInstance,
	req *CompactRequest,
	key string,
	entry *preparedCompactionEntry,
	result *preparedCompaction,
) (PreparedCompactionStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var (
		status   PreparedCompactionStatus
		consumed bool
		err      error
	)
	lockErr := m.withSummarizeLock(agent, req.SessionKey, func() error {
		status, consumed, err = m.splicePreparedCompactionLocked(ctx, agent, req, result)
		return err
	})
	if lockErr != nil {
		return PreparedCompactionNone, lockErr
	}
	if consumed {
		m.forgetPreparedEntry(key, entry)
	}
	return status, err
}

func (m *legacyContextManager) splicePreparedCompactionLocked(
	ctx context.Context,
	agent *AgentInstance,
	req *CompactRequest,
	result *preparedCompaction,
) (PreparedCompactionStatus, bool, error) {
	history, err := agent.Sessions.GetHistory(ctx, req.SessionKey)
	if err != nil {
		warnSessionStoreError(req.SessionKey, "get history for prepared compaction", err)
		return PreparedCompactionNone, false, err
	}
	summary, err := agent.Sessions.GetSummary(ctx, req.SessionKey)
	if err != nil {
		warnSessionStoreError(req.SessionKey, "get summary for prepared compaction", err)
		return PreparedCompactionNone, false, err
	}
	if result.cutEnd > len(history) ||
		result.headEnd < 0 ||
		result.cutEnd <= result.headEnd ||
		preparedPrefixHash(history, result.cutEnd) != result.prefixHash {
		logger.InfoCF("agent", "Discarding prepared compaction: covered history changed", map[string]any{
			"session_key": req.SessionKey,
			"cut_end":     result.cutEnd,
			"history_len": len(history),
		})
		return PreparedCompactionNone, true, nil
	}
	if sha256.Sum256([]byte(summary)) != result.baseSummaryHash {
		logger.InfoCF("agent", "Discarding prepared compaction: summary baseline changed", map[string]any{
			"session_key": req.SessionKey,
		})
		return PreparedCompactionNone, true, nil
	}

	ts := m.turnForSession(ctx, req.SessionKey)
	compactableEnd := len(history)
	if ts != nil {
		compactableEnd, _ = historyLimitForTurn(history, ts)
	} else if req.ActiveTurnMessages > 0 {
		compactableEnd -= req.ActiveTurnMessages
		if compactableEnd < 0 {
			compactableEnd = 0
		}
	}
	if result.cutEnd > compactableEnd {
		logger.InfoCF("agent", "Discarding prepared compaction: cut would include active turn", map[string]any{
			"session_key": req.SessionKey,
			"cut_end":     result.cutEnd,
			"compactable": compactableEnd,
		})
		return PreparedCompactionNone, true, nil
	}
	protection := computeHistoryProtectionWith(history, compactableEnd, agent, req.Protection)
	if protection.headEnd > result.headEnd {
		logger.InfoCF("agent", "Discarding prepared compaction: head protection increased", map[string]any{
			"session_key":   req.SessionKey,
			"prepared_head": result.headEnd,
			"current_head":  protection.headEnd,
		})
		return PreparedCompactionNone, true, nil
	}
	newSummaryTokens := summaryTokensForProvider(agent.Provider, result.summary)
	if newSummaryTokens >= result.replacedTokens+result.baseSummaryTokens {
		logger.InfoCF("agent", "Discarding prepared compaction: summary would not shrink context", map[string]any{
			"session_key": req.SessionKey,
		})
		return PreparedCompactionNone, true, nil
	}

	keptHistory := make([]providers.Message, 0, result.headEnd+len(history)-result.cutEnd)
	keptHistory = append(keptHistory, history[:result.headEnd]...)
	keptHistory = append(keptHistory, history[result.cutEnd:]...)
	summarizedCount := result.cutEnd - result.headEnd

	if err := agent.Sessions.SetSummary(ctx, req.SessionKey, result.summary); err != nil {
		warnSessionStoreError(req.SessionKey, "set summary", err)
		return PreparedCompactionNone, false, err
	}
	if err := agent.Sessions.SetHistory(ctx, req.SessionKey, keptHistory); err != nil {
		warnSessionStoreError(req.SessionKey, "set history", err)
		warnSessionStoreError(
			req.SessionKey,
			"restore summary",
			agent.Sessions.SetSummary(context.WithoutCancel(ctx), req.SessionKey, summary),
		)
		return PreparedCompactionNone, false, err
	}
	warnSessionStoreError(req.SessionKey, "save", agent.Sessions.Save(ctx, req.SessionKey))

	if m.al != nil {
		m.al.emitEvent(
			runtimeevents.KindAgentSessionSummarize,
			m.al.newTurnEventScope(agent.ID, req.SessionKey, nil).
				meta(0, "preparedCompaction", "turn.session.summarize"),
			SessionSummarizePayload{
				SummarizedMessages: summarizedCount,
				KeptMessages:       len(keptHistory),
				SummaryLen:         len(result.summary),
			},
		)
		m.al.notifyContextFeedback(
			ts,
			formatContextSummarizeFeedback(summarizedCount, len(keptHistory)),
		)
	}
	return PreparedCompactionApplied, true, nil
}

// CancelPreparedCompaction discards a ready or running prepared pass for a
// session. The in-flight summary call is canceled through its context.
func (m *legacyContextManager) CancelPreparedCompaction(sessionKey string) {
	if m == nil || sessionKey == "" {
		return
	}
	var canceled []context.CancelFunc
	m.preparedMu.Lock()
	for key, entry := range m.prepared {
		if entry.sessionKey != sessionKey {
			continue
		}
		if entry.cancel != nil {
			canceled = append(canceled, entry.cancel)
		}
		delete(m.prepared, key)
	}
	m.preparedMu.Unlock()
	for _, cancel := range canceled {
		cancel()
	}
}

// Close cancels any background prepared compactions owned by the manager.
func (m *legacyContextManager) Close() error {
	if m == nil {
		return nil
	}
	var canceled []context.CancelFunc
	m.preparedMu.Lock()
	for key, entry := range m.prepared {
		if entry.cancel != nil {
			canceled = append(canceled, entry.cancel)
		}
		delete(m.prepared, key)
	}
	m.preparedMu.Unlock()
	for _, cancel := range canceled {
		cancel()
	}
	return nil
}

func (m *legacyContextManager) forgetPreparedEntry(key string, entry *preparedCompactionEntry) {
	if m == nil || entry == nil {
		return
	}
	m.preparedMu.Lock()
	if m.prepared[key] == entry {
		delete(m.prepared, key)
	}
	m.preparedMu.Unlock()
}

func (m *legacyContextManager) prunePreparedLocked() {
	if len(m.prepared) < maxPreparedCompactions {
		return
	}
	var (
		oldestKey string
		oldest    *preparedCompactionEntry
	)
	for key, entry := range m.prepared {
		if oldest == nil || entry.startedAt.Before(oldest.startedAt) {
			oldestKey, oldest = key, entry
		}
	}
	if oldest == nil {
		return
	}
	if oldest.cancel != nil {
		oldest.cancel()
	}
	delete(m.prepared, oldestKey)
}

func summaryTokensForProvider(provider providers.LLMProvider, summary string) int {
	if summary == "" {
		return 0
	}
	return estimateMessageTokensForProvider(provider, providers.Message{
		Role:    "system",
		Content: summary,
	})
}

type preparedBlockIdentity struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type preparedAttachmentIdentity struct {
	Type        string `json:"type,omitempty"`
	Ref         string `json:"ref,omitempty"`
	URL         string `json:"url,omitempty"`
	Filename    string `json:"filename,omitempty"`
	ContentType string `json:"content_type,omitempty"`
}

type preparedToolCallIdentity struct {
	ID        string         `json:"id"`
	Type      string         `json:"type,omitempty"`
	Name      string         `json:"name,omitempty"`
	Function  string         `json:"function,omitempty"`
	Arguments string         `json:"arguments,omitempty"`
	Args      map[string]any `json:"args,omitempty"`
	Extra     any            `json:"extra,omitempty"`
}

type preparedMessageIdentity struct {
	Role             string                       `json:"role"`
	Content          string                       `json:"content"`
	ModelName        string                       `json:"model_name,omitempty"`
	ReasoningContent string                       `json:"reasoning_content,omitempty"`
	ToolCallID       string                       `json:"tool_call_id,omitempty"`
	Media            []string                     `json:"media,omitempty"`
	Attachments      []preparedAttachmentIdentity `json:"attachments,omitempty"`
	SystemParts      []preparedBlockIdentity      `json:"system_parts,omitempty"`
	ToolCalls        []preparedToolCallIdentity   `json:"tool_calls,omitempty"`
}

func canonicalPreparedMessage(msg providers.Message) preparedMessageIdentity {
	out := preparedMessageIdentity{
		Role:             msg.Role,
		Content:          msg.Content,
		ModelName:        msg.ModelName,
		ReasoningContent: msg.ReasoningContent,
		ToolCallID:       msg.ToolCallID,
		Media:            msg.Media,
	}
	if len(msg.Attachments) > 0 {
		out.Attachments = make([]preparedAttachmentIdentity, 0, len(msg.Attachments))
		for _, attachment := range msg.Attachments {
			out.Attachments = append(out.Attachments, preparedAttachmentIdentity{
				Type:        attachment.Type,
				Ref:         attachment.Ref,
				URL:         attachment.URL,
				Filename:    attachment.Filename,
				ContentType: attachment.ContentType,
			})
		}
	}
	if len(msg.SystemParts) > 0 {
		out.SystemParts = make([]preparedBlockIdentity, 0, len(msg.SystemParts))
		for _, part := range msg.SystemParts {
			out.SystemParts = append(out.SystemParts, preparedBlockIdentity{
				Type: part.Type,
				Text: part.Text,
			})
		}
	}
	if len(msg.ToolCalls) > 0 {
		out.ToolCalls = make([]preparedToolCallIdentity, 0, len(msg.ToolCalls))
		for _, call := range msg.ToolCalls {
			identity := preparedToolCallIdentity{
				ID:   call.ID,
				Type: call.Type,
				Name: call.Name,
				Args: call.Arguments,
			}
			if call.Function != nil {
				identity.Function = call.Function.Name
				identity.Arguments = call.Function.Arguments
			}
			if call.ExtraContent != nil {
				identity.Extra = call.ExtraContent
			}
			out.ToolCalls = append(out.ToolCalls, identity)
		}
	}
	return out
}

// preparedPrefixHash fingerprints the exact messages a prepared summary
// covers. Unlike promptPrefixHash (which still only hashes lengths), this
// hashes content so pruning, rewrites or rollbacks invalidate the summary.
func preparedPrefixHash(history []providers.Message, end int) [sha256.Size]byte {
	if end < 0 {
		end = 0
	}
	if end > len(history) {
		end = len(history)
	}
	hash := sha256.New()
	for i := 0; i < end; i++ {
		payload, err := json.Marshal(canonicalPreparedMessage(history[i]))
		if err != nil {
			payload = []byte(fmt.Sprintf("%#v", history[i]))
		}
		_, _ = hash.Write([]byte{0})
		_, _ = hash.Write(payload)
	}
	var out [sha256.Size]byte
	copy(out[:], hash.Sum(nil))
	return out
}
