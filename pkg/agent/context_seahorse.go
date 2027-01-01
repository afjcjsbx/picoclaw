//go:build !no_seahorse && !mipsle && !netbsd && !(freebsd && arm)

package agent

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/commands"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/providers/protocoltypes"
	"github.com/afjcjsbx/picoclaw/pkg/seahorse"
	"github.com/afjcjsbx/picoclaw/pkg/session"
	"github.com/afjcjsbx/picoclaw/pkg/session/pruner"
)

// ContextManagerKind reports which context manager is active on this loop.
// It is used by tools/tests that must distinguish the real Seahorse manager
// from the legacy fallback that resolveContextManager installs on failure.
func (al *AgentLoop) ContextManagerKind() string {
	if al == nil {
		return ""
	}
	al.mu.RLock()
	cm := al.contextManager
	al.mu.RUnlock()
	if _, ok := cm.(*seahorseContextManager); ok {
		return "seahorse"
	}
	return "legacy"
}

// seahorseContextManager adapts seahorse.Engine to agent.ContextManager.
type seahorseContextManager struct {
	engine   *seahorse.Engine
	sessions session.SessionStore // for startup bootstrap
	al       *AgentLoop           // for resolving the agent that owns a session

	warnUnprunable sync.Once // log once when a session store cannot be pruned

	pruneMu   sync.Mutex         // guards stopPrune and pruneDone
	stopPrune context.CancelFunc // stops the background prune loop on Close
	pruneDone chan struct{}      // closed when the prune loop has exited
	closeOnce sync.Once
	closeErr  error
}

// newSeahorseContextManager creates a seahorse-backed ContextManager.
func newSeahorseContextManager(al *AgentLoop) (ContextManager, error) {
	if al == nil {
		return nil, fmt.Errorf("seahorse: AgentLoop is required")
	}

	// Resolve workspace for DB path
	// DB stores session data, so it goes in sessions/ directory
	agent := al.registry.GetDefaultAgent()
	dbPath := agent.Workspace + "/sessions/seahorse.db"

	// Create a completion function that resolves the current default agent's
	// compaction target on every call. Reading the live registry and config
	// means a hot reload swaps the summarizer provider/model immediately
	// instead of leaving Seahorse pinned to the objects captured at startup.
	completeFn := newSeahorseCompleteFn(al)

	// Create engine
	engine, err := seahorse.NewEngine(seahorse.Config{
		DBPath: dbPath,
	}, completeFn)
	if err != nil {
		return nil, fmt.Errorf("seahorse: create engine: %w", err)
	}

	mgr := &seahorseContextManager{
		engine:   engine,
		sessions: agent.Sessions,
		al:       al,
	}

	// Prune old sessions before the (expensive) startup bootstrap so the
	// gateway becomes ready faster once history has grown large. Pruning is
	// opt-in and disabled by default.
	if al.cfg != nil {
		pruneCfg := al.cfg.Session.Prune
		if pruneCfg.Enabled && pruneCfg.IsActive() {
			if stores, ok := mgr.pruneStores(); ok {
				pruner.Run(context.Background(), engine, stores, pruneCfg)

				mgr.startPruneLoop(pruneCfg, time.Duration(pruneCfg.EffectiveCheckIntervalMinutes())*time.Minute)
			}
		}
	}

	// Register seahorse tools with the agent's tool registry
	retrieval := mgr.engine.GetRetrieval()
	promptInjection := config.PromptInjectionConfig{}
	if cfg := al.GetConfig(); cfg != nil {
		promptInjection = cfg.Tools.PromptInjection
	}
	grepTool := seahorse.NewGrepTool(retrieval)
	grepTool.SetPromptInjectionConfig(promptInjection)
	al.RegisterTool(grepTool)
	expandTool := seahorse.NewExpandTool(retrieval)
	expandTool.SetPromptInjectionConfig(promptInjection)
	al.RegisterTool(expandTool)

	// Bootstrap all existing sessions at startup
	if agent.Sessions != nil {
		ctx := context.Background()
		for _, sessionKey := range agent.Sessions.ListSessions() {
			mgr.bootstrapSession(ctx, sessionKey)
		}
	}

	return mgr, nil
}

// pruneStores returns the session store of every agent. The seahorse database
// is shared, but each agent keeps its own JSONL store, so pruning must reach
// all of them or routed agents would lose their seahorse context while their
// JSONL history stays behind. The registry is re-read on every call so agents
// added after startup are covered.
//
// ok is false when some agent's store cannot delete sessions. Pruning is then
// skipped altogether: removing only the seahorse side would not shrink the
// history (the next startup bootstrap re-imports it from the JSONL files) and
// would throw away the retrieval context of the sessions concerned.
func (m *seahorseContextManager) pruneStores() (stores []pruner.Store, ok bool) {
	ok = true
	add := func(store session.SessionStore) {
		if store == nil {
			return
		}
		ps := asPruneStore(store)
		if ps == nil {
			ok = false
			return
		}
		stores = append(stores, ps)
	}
	add(m.sessions)
	if m.al != nil {
		if registry := m.al.GetRegistry(); registry != nil {
			ids := registry.ListAgentIDs()
			sort.Strings(ids)
			for _, id := range ids {
				if agent, found := registry.GetAgent(id); found && agent != nil {
					add(agent.Sessions)
				}
			}
		}
	}
	if !ok {
		m.warnUnprunable.Do(func() {
			logger.WarnCF("session-prune",
				"Session pruning is enabled but a session store cannot delete sessions; pruning skipped",
				nil)
		})
		return nil, false
	}
	return stores, true
}

// asPruneStore returns the session store as a pruning store when its dynamic
// type supports deletion (JSONLBackend does).
func asPruneStore(store session.SessionStore) pruner.Store {
	if store == nil {
		return nil
	}
	if s, ok := store.(pruner.Store); ok {
		return s
	}
	return nil
}

// startPruneLoop runs a prune pass every interval in the background until Close.
func (m *seahorseContextManager) startPruneLoop(cfg config.SessionPruneConfig, interval time.Duration) {
	if interval <= 0 {
		interval = time.Hour
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	m.pruneMu.Lock()
	m.stopPrune = cancel
	m.pruneDone = done
	m.pruneMu.Unlock()

	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if stores, ok := m.pruneStores(); ok {
					pruner.Run(ctx, m.engine, stores, cfg)
				}
			}
		}
	}()
}

// Close stops the background prune loop, waits for a pass that is already
// running to unwind (so it never touches a closed database) and releases the
// seahorse engine. It is safe to call more than once.
func (m *seahorseContextManager) Close() error {
	m.pruneMu.Lock()
	stop, done := m.stopPrune, m.pruneDone
	m.stopPrune, m.pruneDone = nil, nil
	m.pruneMu.Unlock()

	if stop != nil {
		stop()
	}
	if done != nil {
		<-done
	}

	m.closeOnce.Do(func() {
		if m.engine != nil {
			m.closeErr = m.engine.Close()
		}
	})
	return m.closeErr
}

// newSeahorseCompleteFn builds the completion function used by Seahorse
// summarization. It resolves the default agent's compaction target from the
// live registry and config on each call, so config reloads that change the
// primary model or auxiliary.compaction take effect without a restart.
func newSeahorseCompleteFn(al *AgentLoop) seahorse.CompleteFn {
	return func(ctx context.Context, prompt string, opts seahorse.CompleteOptions) (string, string, error) {
		if al == nil {
			return "", "", fmt.Errorf("seahorse: AgentLoop is required")
		}
		agent, cfg := al.seahorseCompactionSource()
		if agent == nil {
			return "", "", fmt.Errorf("seahorse: no default agent available")
		}
		target := agent.compactionTarget(cfg)
		if target.provider == nil {
			return "", "", fmt.Errorf("seahorse: no summarizer provider for model %q", target.model)
		}
		// seahorse chooses its own output budget per call, so only thinking applies.
		extraOpts := map[string]any{}
		target.applyThinking(extraOpts, agent.ID)
		if target.cfg != nil && target.cfg.MaxTokens > 0 &&
			(opts.MaxTokens <= 0 || target.cfg.MaxTokens < opts.MaxTokens) {
			opts.MaxTokens = target.cfg.MaxTokens
		}
		if summarizer := agent.SummarizerOptions; summarizer.SummarizerMaxTokens > 0 {
			opts.MaxTokens = summarizer.SummarizerMaxTokens
		}
		if summarizer := agent.SummarizerOptions; summarizer.SummarizerTemperature != nil {
			opts.Temperature = *summarizer.SummarizerTemperature
		}
		complete := providerToCompleteFnWithOptions(
			target.provider,
			target.model,
			llmRetryFromConfig(cfg),
			extraOpts,
		)
		if al.activeReqCond != nil {
			al.activeRequestsInc()
			defer al.activeRequestsDec()
		}
		return complete(ctx, prompt, opts)
	}
}

// seahorseCompactionSource returns the current default agent and config under
// one read lock so they cannot come from opposite sides of a reload.
func (al *AgentLoop) seahorseCompactionSource() (*AgentInstance, *config.Config) {
	if al == nil {
		return nil, nil
	}
	al.mu.RLock()
	defer al.mu.RUnlock()
	if al.registry == nil {
		return nil, al.cfg
	}
	return al.registry.GetDefaultAgent(), al.cfg
}

// logSummarizerReloadTarget reports the compaction target that the next
// Seahorse compaction will resolve after ReloadProviderAndConfig. The
// completion function itself reads the live registry/config; this is only an
// operator-visible confirmation that the reload took effect.
func logSummarizerReloadTarget(contextManager ContextManager, registry *AgentRegistry, cfg *config.Config) {
	if _, ok := contextManager.(*seahorseContextManager); !ok {
		return
	}
	if registry == nil {
		logger.WarnCF("seahorse", "Summarizer target unavailable after config reload",
			map[string]any{"reason": "no default agent"})
		return
	}
	agent := registry.GetDefaultAgent()
	if agent == nil {
		logger.WarnCF("seahorse", "Summarizer target unavailable after config reload",
			map[string]any{"reason": "no default agent"})
		return
	}
	target := agent.compactionTarget(cfg)
	if target.provider == nil {
		logger.WarnCF("seahorse", "Summarizer target unavailable after config reload",
			map[string]any{"agent_id": agent.ID, "model": target.model, "reason": "no provider"})
		return
	}
	logger.InfoCF("seahorse", "Summarizer target refreshed after config reload",
		map[string]any{"agent_id": agent.ID, "model": target.model})
}

// providerToCompleteFnWithOptions is providerToCompleteFn with extra request
// options (for example thinking_level) merged into every call.
func providerToCompleteFnWithOptions(
	provider providers.LLMProvider,
	model string,
	retry llmRetry,
	extra map[string]any,
) seahorse.CompleteFn {
	return func(ctx context.Context, prompt string, opts seahorse.CompleteOptions) (string, string, error) {
		callOpts := map[string]any{
			"max_tokens":       opts.MaxTokens,
			"temperature":      opts.Temperature,
			"prompt_cache_key": "seahorse",
		}
		for k, v := range extra {
			callOpts[k] = v
		}
		resp, err := chatRetryingTransient(
			ctx,
			provider,
			[]providers.Message{{Role: "user", Content: prompt}},
			nil, // no tools for summarization
			model,
			callOpts,
			retry,
		)
		if err != nil {
			return "", "", err
		}
		return resp.Content, model, nil
	}
}

// staticPromptReserveFor estimates the prompt envelope (system prompt and tool
// definitions) that is added around assembled history. Keeping this out of the
// history budget prevents an assembly that is within budget only until the
// system prompt is prepended.
func (m *seahorseContextManager) staticPromptReserveFor(agent *AgentInstance) int {
	if m == nil || agent == nil {
		return 0
	}
	reserve := 0
	if agent.Tools != nil {
		reserve += EstimateToolDefsTokens(agent.Tools.ToProviderDefs())
	}
	if agent.ContextBuilder != nil {
		// Active skills are deliberately omitted: this is the stable envelope.
		reserve += agent.ContextBuilder.EstimateSystemTokens("", nil)
	}
	return reserve
}

// sessionAgent resolves the agent that owns a session once, so callers that
// need both the prompt reserve and the token calibration pay for one lookup.
func (m *seahorseContextManager) sessionAgent(sessionKey string) *AgentInstance {
	if m == nil || m.al == nil {
		return nil
	}
	return m.al.agentForSession(sessionKey)
}

// ContextTokens reports the token size of the stored context, if the manager
// can expose it. It lets the agent decide to compact based on storage rather
// than only on the prompt after assembly eviction. The count is calibrated with
// the session's real/heuristic token ratio when a provider-reported prompt
// size exists, so code, JSON and tool output are not systematically
// undercounted.
func (m *seahorseContextManager) ContextTokens(ctx context.Context, sessionKey string) (int, error) {
	if m == nil || m.engine == nil {
		return 0, nil
	}
	tokens, err := m.engine.ContextTokens(ctx, sessionKey)
	if err != nil {
		return 0, err
	}
	ratio := 1.0
	if m.al != nil {
		ratio = m.al.usageAnchorRatioForSession(sessionKey)
	}
	return calibrateHeuristicTokens(tokens, ratio), nil
}

// tokenCalibrationFor returns the real/heuristic token ratio observed for the
// session's last LLM call, or 1 when no usable anchor exists.
func (m *seahorseContextManager) tokenCalibrationFor(
	agent *AgentInstance,
	sessionKey string,
) float64 {
	if m == nil || m.al == nil || agent == nil {
		return 1
	}
	return m.al.usageAnchorRatio(agent.ID, sessionKey)
}

// Assemble builds budget-aware context from seahorse SQLite.
func (m *seahorseContextManager) Assemble(ctx context.Context, req *AssembleRequest) (*AssembleResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("seahorse assemble: nil request")
	}

	budget := req.Budget
	if budget <= 0 {
		budget = 100000
	}

	// Reserve space for model response (spec lines 1400-1410)
	historyBudget := budget - req.MaxTokens
	if historyBudget <= 0 {
		// MaxTokens >= budget is a configuration problem
		// Use 50% as minimum to avoid guaranteed overflow
		logger.WarnCF("agent", "MaxTokens >= budget, using 50% fallback",
			map[string]any{"budget": budget, "max_tokens": req.MaxTokens})
		historyBudget = budget / 2
	}

	// Seahorse budgets are in heuristic token units, while the window and the
	// output reserve are real tokens. Convert first, then subtract the static
	// prompt envelope (itself a heuristic estimate).
	agent := m.sessionAgent(req.SessionKey)
	effectiveBudget := scaleHeuristicBudget(
		historyBudget,
		m.tokenCalibrationFor(agent, req.SessionKey),
	)

	// The assembly budget is for history only. Subtract the static system
	// prompt and tool definitions here so the assembler does not fill the
	// entire window with history and leave no room for the prompt envelope.
	if reserve := m.staticPromptReserveFor(agent); reserve > 0 {
		effectiveBudget -= reserve
		if effectiveBudget < 1 {
			effectiveBudget = 1
		}
	}

	result, err := m.engine.Assemble(ctx, req.SessionKey, seahorse.AssembleInput{
		Budget: effectiveBudget,
	})
	if err != nil {
		return nil, fmt.Errorf("seahorse assemble: %w", err)
	}
	if result == nil {
		// The engine returns nil for ignored session patterns (heartbeat).
		return &AssembleResponse{}, nil
	}

	history := seahorseToProviderMessages(result)

	// Summary is already formatted as XML with system prompt addition by assembler
	return &AssembleResponse{
		History: history,
		Summary: result.Summary,
	}, nil
}

// compactBudget returns the target available to compaction. Assembly reserves
// the static system/tool prompt on top of the output reserve, so compaction
// must use the same history-only budget or it will settle above what assembly
// can actually keep. Real-token budgets are converted to seahorse's heuristic
// units with the session's observed calibration.
func (m *seahorseContextManager) compactBudget(sessionKey string, budget int) int {
	if budget <= 0 {
		return budget
	}
	agent := m.sessionAgent(sessionKey)
	budget = scaleHeuristicBudget(budget, m.tokenCalibrationFor(agent, sessionKey))
	if reserve := m.staticPromptReserveFor(agent); reserve > 0 && reserve < budget {
		budget -= reserve
		if budget < 1 {
			budget = 1
		}
	}
	return budget
}

// manualCompactNoopReason classifies a manual compaction that created no
// summary. It reads the stored context after the leaf pass so a request that
// was brought under the target is reported as such, not as a generic failure.
func (m *seahorseContextManager) manualCompactNoopReason(
	ctx context.Context,
	req *CompactRequest,
	result *seahorse.CompactResult,
	budget int,
) commands.CompactReason {
	if result != nil && result.CondensedInProgress {
		return commands.CompactReasonInProgress
	}
	tokens, err := m.engine.ContextTokens(ctx, req.SessionKey)
	if err != nil {
		return commands.CompactReasonNoCandidates
	}
	if tokens == 0 {
		return commands.CompactReasonTooShort
	}
	if budget > 0 && tokens <= budget {
		return commands.CompactReasonBelowTarget
	}
	return commands.CompactReasonNoCandidates
}

// Compact compresses conversation history via seahorse summarization.
func (m *seahorseContextManager) Compact(ctx context.Context, req *CompactRequest) error {
	if req == nil {
		return nil
	}
	completed := false
	if m != nil && m.al != nil && req.Reason != ContextCompressReasonManual {
		m.al.notifyCompactionStateFromCtx(ctx, req.SessionKey, channels.CompactionStateRunning)
		defer func() {
			state := channels.CompactionStateIdle
			if completed {
				state = channels.CompactionStateCompleted
			}
			m.al.notifyCompactionStateFromCtx(ctx, req.SessionKey, state)
		}()
	}
	budget := m.compactBudget(req.SessionKey, req.Budget)
	if req.Outcome != nil {
		req.Outcome.Target = budget
	}

	if req.Reason == ContextCompressReasonManual {
		var (
			result *seahorse.CompactResult
			err    error
		)
		if req.Force {
			result, err = m.engine.CompactNow(
				ctx,
				req.SessionKey,
				req.Instructions,
				req.ActiveTurnMessages,
			)
		} else {
			result, err = m.engine.CompactNowWithBudget(
				ctx,
				req.SessionKey,
				req.Instructions,
				budget,
				req.ActiveTurnMessages,
			)
		}
		if err != nil {
			return err
		}
		created := result.LeafSummaries + result.CondensedSummaries
		completed = created > 0
		if req.Outcome != nil {
			req.Outcome.LeafSummaries = result.LeafSummaries
			req.Outcome.CondensedSummaries = result.CondensedSummaries
			if created > 0 {
				req.Outcome.Compacted = true
				req.Outcome.Reason = commands.CompactReasonCompacted
			} else {
				req.Outcome.Reason = m.manualCompactNoopReason(ctx, req, result, budget)
			}
		}
		if created == 0 {
			return ErrNothingToCompact
		}
		m.notifyCompaction(ctx, req, result)
		return nil
	}

	// For retry (LLM overflow), use aggressive CompactUntilUnder to guarantee
	// context shrinks below budget (spec lines ~1410).
	var (
		result *seahorse.CompactResult
		err    error
	)
	if req.Reason == ContextCompressReasonRetry && budget > 0 {
		result, err = m.engine.CompactUntilUnder(ctx, req.SessionKey, budget, req.ActiveTurnMessages)
	} else {
		result, err = m.engine.Compact(ctx, req.SessionKey, seahorse.CompactInput{
			Force:               req.Reason == ContextCompressReasonRetry,
			Budget:              &budget,
			ProtectTailMessages: req.ActiveTurnMessages,
		})
	}
	if err != nil {
		return err
	}
	completed = result != nil && result.LeafSummaries+result.CondensedSummaries > 0
	m.notifyCompaction(ctx, req, result)
	if req.Reason == ContextCompressReasonThreshold &&
		(result == nil || result.LeafSummaries+result.CondensedSummaries == 0) {
		return ErrNothingToCompact
	}
	return nil
}

// notifyCompaction emits the summarization runtime event and reports a notice
// to the session's channel when seahorse actually created summaries.
func (m *seahorseContextManager) notifyCompaction(
	ctx context.Context,
	req *CompactRequest,
	result *seahorse.CompactResult,
) {
	if m.al == nil || result == nil {
		return
	}
	if result.LeafSummaries+result.CondensedSummaries <= 0 {
		return
	}
	m.al.emitEvent(
		runtimeevents.KindAgentSessionSummarize,
		m.al.newTurnEventScope(
			m.al.eventAgentIDForSession(ctx, req.SessionKey),
			req.SessionKey,
			nil,
		).meta(0, "seahorseCompact", "turn.session.summarize"),
		SessionSummarizePayload{
			SummarizedMessages: result.LeafSummaries + result.CondensedSummaries,
		},
	)
	content := formatContextSummaryCounts(result.LeafSummaries, result.CondensedSummaries)
	m.al.notifyContextFeedbackFromCtx(ctx, req.SessionKey, content)
}

// Ingest records a message into seahorse SQLite.
// All existing sessions are bootstrapped at startup, so this only ingests new messages.
func (m *seahorseContextManager) Ingest(ctx context.Context, req *IngestRequest) error {
	if req == nil {
		return nil
	}

	msg := providerToSeahorseMessageWithProvider(m.providerForSession(req.SessionKey), req.Message)
	_, err := m.engine.Ingest(ctx, req.SessionKey, []seahorse.Message{msg})
	return err
}

// providerForSession resolves the provider that will send the session's next
// prompt, so seahorse token counts match what the provider actually receives.
func (m *seahorseContextManager) providerForSession(sessionKey string) providers.LLMProvider {
	if m == nil || m.al == nil {
		return nil
	}
	if agent := m.al.agentForSession(sessionKey); agent != nil {
		return agent.Provider
	}
	return nil
}

// Clear removes all stored context for a session (seahorse DB + JSONL).
func (m *seahorseContextManager) Clear(ctx context.Context, sessionKey string) error {
	if err := m.engine.ClearSession(ctx, sessionKey); err != nil {
		return err
	}
	// The session may belong to a routed (non-default) agent whose JSONL
	// store differs from the bootstrap store, so clear the owner's store.
	sessions := m.sessions
	if m.al != nil {
		if agent := m.al.agentForSession(sessionKey); agent != nil && agent.Sessions != nil {
			sessions = agent.Sessions
		}
	}
	if sessions != nil {
		warnSessionStoreError(sessionKey, "set history", sessions.SetHistory(ctx, sessionKey, []providers.Message{}))
		warnSessionStoreError(sessionKey, "set summary", sessions.SetSummary(ctx, sessionKey, ""))
		return sessions.Save(ctx, sessionKey)
	}
	return nil
}

// bootstrapSession reconciles JSONL session history into seahorse SQLite.
func (m *seahorseContextManager) bootstrapSession(ctx context.Context, sessionKey string) {
	if m.sessions == nil {
		return
	}

	history, err := m.sessions.GetHistory(ctx, sessionKey)
	if err != nil {
		// Do not treat a read failure as an empty history: that would delete
		// SQLite state while the canonical JSONL may still exist.
		warnSessionStoreError(sessionKey, "get history", err)
		return
	}

	// Convert provider messages to seahorse messages. An empty history is
	// passed through on purpose: Bootstrap treats it as a cleared session and
	// invalidates stale SQLite rows.
	provider := m.providerForSession(sessionKey)
	msgs := make([]seahorse.Message, len(history))
	for i, h := range history {
		msgs[i] = providerToSeahorseMessageWithProvider(provider, h)
	}

	if err := m.engine.Bootstrap(ctx, sessionKey, msgs); err != nil {
		logger.WarnCF("seahorse", "bootstrap", map[string]any{
			"session": sessionKey,
			"error":   err.Error(),
		})
	}
}

// providerToSeahorseMessageWithProvider counts only what the provider will
// send, so reasoning that is stripped on replay does not inflate seahorse's
// budgets or make compaction run earlier than necessary. ReasoningContent is
// always stored: DeepSeek/MiMo replay it for tool rounds and it is part of the
// audit trail. Only TokenCount is provider-dependent.
func providerToSeahorseMessageWithProvider(
	provider providers.LLMProvider,
	msg protocoltypes.Message,
) seahorse.Message {
	result := seahorse.Message{
		Role:             msg.Role,
		Content:          msg.Content,
		ModelName:        msg.ModelName,
		ReasoningContent: msg.ReasoningContent,
		TokenCount:       estimateMessageTokensForProvider(provider, msg),
		CreatedAt:        normalizeSeahorseMessageCreatedAt(msg.CreatedAt),
	}

	// Convert ToolCalls → MessageParts
	for _, tc := range msg.ToolCalls {
		part := seahorse.MessagePart{
			Type:       "tool_use",
			Name:       tc.Function.Name,
			Arguments:  tc.Function.Arguments,
			ToolCallID: tc.ID,
		}
		result.Parts = append(result.Parts, part)
	}

	// Convert tool result
	if msg.ToolCallID != "" {
		part := seahorse.MessagePart{
			Type:       "tool_result",
			ToolCallID: msg.ToolCallID,
			Text:       msg.Content,
		}
		result.Parts = append(result.Parts, part)
	}

	// Convert media attachments
	for _, mediaURI := range msg.Media {
		part := seahorse.MessagePart{
			Type:     "media",
			MediaURI: mediaURI,
		}
		result.Parts = append(result.Parts, part)
	}

	return result
}

func normalizeSeahorseMessageCreatedAt(createdAt *time.Time) time.Time {
	if createdAt == nil || createdAt.IsZero() {
		return time.Time{}
	}
	return createdAt.UTC().Truncate(time.Second)
}

// seahorseToProviderMessages converts a seahorse.AssembleResult to []providers.Message.
func seahorseToProviderMessages(result *seahorse.AssembleResult) []protocoltypes.Message {
	messages := make([]protocoltypes.Message, 0, len(result.Messages))

	// Convert assembled messages (which already include summary XML messages)
	for _, msg := range result.Messages {
		pm := protocoltypes.Message{
			Role:             msg.Role,
			Content:          msg.Content,
			ModelName:        msg.ModelName,
			ReasoningContent: msg.ReasoningContent,
		}

		// Reconstruct ToolCalls from parts
		for _, part := range msg.Parts {
			if part.Type == "tool_use" {
				pm.ToolCalls = append(pm.ToolCalls, protocoltypes.ToolCall{
					ID:   part.ToolCallID,
					Type: "function", // Required by OpenAI-compatible APIs (GLM, etc.)
					Function: &protocoltypes.FunctionCall{
						Name:      part.Name,
						Arguments: part.Arguments,
					},
				})
			}
			if part.Type == "tool_result" {
				pm.ToolCallID = part.ToolCallID
				if pm.Content == "" && part.Text != "" {
					pm.Content = part.Text
				}
			}
			if part.Type == "media" && part.MediaURI != "" {
				pm.Media = append(pm.Media, part.MediaURI)
			}
		}

		messages = append(messages, pm)
	}

	return messages
}
