package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	runtimeevents "github.com/sipeed/picoclaw/pkg/events"
	"github.com/sipeed/picoclaw/pkg/logger"
	"github.com/sipeed/picoclaw/pkg/providers"
	"github.com/sipeed/picoclaw/pkg/providers/messageutil"
	"github.com/sipeed/picoclaw/pkg/tools"
	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

// ====================== Config & Constants ======================
const (
	// defaultMaxSubTurnDepth is the default nesting limit. One level allows a
	// root turn to spawn direct children while preventing grandchildren; raise
	// it via agents.defaults.subturn.max_depth when deeper nesting is needed.
	defaultMaxSubTurnDepth = 1
	// defaultMaxConcurrentSubTurns is the default number of SubTurns a single
	// parent turn may run at once. It is intentionally small: each concurrent
	// SubTurn runs an in-process agent loop with its own context and history, so
	// concurrency multiplies memory use. On the low-RAM devices PicoClaw targets
	// a high default is counterproductive; deployments that can afford more can
	// raise it via agents.defaults.subturn.max_concurrent.
	defaultMaxConcurrentSubTurns = 3
	// maxSubTurnConcurrency is a hard upper bound on the configured per-parent
	// limit, so a misconfiguration cannot let one turn fan out without bound.
	// It is not a global cap: every turn owns its own semaphore, so nested
	// SubTurns each get their own limit (bounded by the max depth).
	maxSubTurnConcurrency     = 32
	defaultConcurrencyTimeout = 30 * time.Second
	defaultSubTurnTimeout     = 5 * time.Minute
	// maxEphemeralHistorySize limits the number of messages stored in ephemeral sessions.
	// This prevents memory accumulation in long-running sub-turns.
	maxEphemeralHistorySize = 50
	// subTurnPendingResultsBuffer is the buffer size of the per-turn SubTurn
	// result channel used to deliver async SubTurn results back to their parent.
	subTurnPendingResultsBuffer = 16
	// subTurnInlineResultRunes bounds one child result inline. Larger output is
	// written to a workspace artifact and summarized, so a single subagent cannot
	// flood the parent context.
	subTurnInlineResultRunes = 12000
	// subTurnArtifactMaxRunes caps the spill artifact itself; a runaway child
	// cannot fill the workspace with an unbounded file.
	subTurnArtifactMaxRunes = 250_000
	// seedHistoryMaxMessages bounds the history replayed into a continuation.
	// The ephemeral store keeps 50 messages for retention; only the recent tail
	// is needed to resume and keeps the prompt small on low-RAM devices.
	seedHistoryMaxMessages = 20
)

var (
	ErrDepthLimitExceeded = errors.New("sub-turn depth limit exceeded")
	ErrConcurrencyTimeout = errors.New("timeout waiting for concurrency slot")
)

// getSubTurnConfig returns the effective SubTurn configuration with defaults applied.
func (al *AgentLoop) getSubTurnConfig() subTurnRuntimeConfig {
	cfg := al.cfg.Agents.Defaults.SubTurn

	maxDepth := cfg.MaxDepth
	if maxDepth <= 0 {
		maxDepth = defaultMaxSubTurnDepth
	}

	maxConcurrent := cfg.MaxConcurrent
	if maxConcurrent <= 0 {
		maxConcurrent = defaultMaxConcurrentSubTurns
	}
	if maxConcurrent > maxSubTurnConcurrency {
		maxConcurrent = maxSubTurnConcurrency
	}

	concurrencyTimeout := time.Duration(cfg.ConcurrencyTimeoutSec) * time.Second
	if concurrencyTimeout <= 0 {
		concurrencyTimeout = defaultConcurrencyTimeout
	}

	defaultTimeout := time.Duration(cfg.DefaultTimeoutMinutes) * time.Minute
	if defaultTimeout <= 0 {
		defaultTimeout = defaultSubTurnTimeout
	}

	return subTurnRuntimeConfig{
		maxDepth:           maxDepth,
		maxConcurrent:      maxConcurrent,
		concurrencyTimeout: concurrencyTimeout,
		defaultTimeout:     defaultTimeout,
		defaultTokenBudget: cfg.DefaultTokenBudget,
	}
}

// subTurnRuntimeConfig holds the effective runtime configuration for SubTurn execution.
type subTurnRuntimeConfig struct {
	maxDepth           int
	maxConcurrent      int
	concurrencyTimeout time.Duration
	defaultTimeout     time.Duration
	defaultTokenBudget int
}

// ====================== SubTurn Config ======================

// SubTurnConfig is an alias for tools.SubTurnConfig.
// Using an alias removes the field-by-field copy that was needed when both
// packages defined the struct independently.
type SubTurnConfig = tools.SubTurnConfig

// ====================== Context Keys ======================
type agentLoopKeyType struct{}

var agentLoopKey = agentLoopKeyType{}

// WithAgentLoop injects AgentLoop into context for tool access
func WithAgentLoop(ctx context.Context, al *AgentLoop) context.Context {
	return context.WithValue(ctx, agentLoopKey, al)
}

// AgentLoopFromContext retrieves AgentLoop from context
func AgentLoopFromContext(ctx context.Context) *AgentLoop {
	al, _ := ctx.Value(agentLoopKey).(*AgentLoop)
	return al
}

// ====================== Helper Functions ======================

func (al *AgentLoop) generateSubTurnID() string {
	return fmt.Sprintf("subturn-%d", al.subTurnCounter.Add(1))
}

// ====================== Core Function: spawnSubTurn ======================

// AgentLoopSpawner implements tools.SubTurnSpawner interface.
// This allows tools to spawn sub-turns without circular dependency.
type AgentLoopSpawner struct {
	al *AgentLoop
}

// SpawnSubTurn implements tools.SubTurnSpawner interface.
func (s *AgentLoopSpawner) SpawnSubTurn(
	ctx context.Context,
	cfg tools.SubTurnConfig,
) (*toolshared.ToolResult, error) {
	parentTS := turnStateFromContext(ctx)
	if parentTS == nil {
		return nil, errors.New(
			"parent turnState not found in context - cannot spawn sub-turn outside of a turn",
		)
	}

	return spawnSubTurn(ctx, s.al, parentTS, cfg)
}

// NextSubTurnID implements tools.SubTurnIDAllocator. Async spawn tools call it
// before acknowledging so the tool result can carry the child handle.
func (s *AgentLoopSpawner) NextSubTurnID() string {
	return s.al.generateSubTurnID()
}

// MaxSubTurnsPerCall implements tools.SubTurnConcurrencyLimiter. spawn caps a
// batch tasks[] at the configured per-parent max_concurrent.
func (s *AgentLoopSpawner) MaxSubTurnsPerCall() int {
	return s.al.getSubTurnConfig().maxConcurrent
}

// WaitForSubTurnSlot implements tools.SubTurnSlotWaiter. It reserves one
// concurrency slot synchronously, bounded by concurrency_timeout_sec, so the
// spawn tool can acknowledge only after admission is guaranteed.
func (s *AgentLoopSpawner) WaitForSubTurnSlot(ctx context.Context) (func(), error) {
	parentTS := turnStateFromContext(ctx)
	if parentTS == nil {
		return nil, errors.New(
			"parent turnState not found in context - cannot spawn sub-turn outside of a turn",
		)
	}
	if parentTS.concurrencySem == nil {
		return func() {}, nil
	}

	// A free slot wins over a canceled parent context: the tool call was
	// already accepted by the model, so an acknowledged spawn still starts.
	select {
	case parentTS.concurrencySem <- struct{}{}:
		return parentTS.releaseSubTurnSlotOnce(), nil
	default:
	}

	rtCfg := s.al.getSubTurnConfig()
	timeoutCtx, cancel := context.WithTimeout(ctx, rtCfg.concurrencyTimeout)
	defer cancel()
	select {
	case parentTS.concurrencySem <- struct{}{}:
		return parentTS.releaseSubTurnSlotOnce(), nil
	case <-timeoutCtx.Done():
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: all %d slots occupied for %v",
			ErrConcurrencyTimeout, rtCfg.maxConcurrent, rtCfg.concurrencyTimeout)
	}
}

// NewSubTurnSpawner creates a SubTurnSpawner for the given AgentLoop.
func NewSubTurnSpawner(al *AgentLoop) *AgentLoopSpawner {
	return &AgentLoopSpawner{al: al}
}

// SpawnSubTurn is the exported entry point for tools to spawn sub-turns.
// It retrieves AgentLoop and parent turnState from context and delegates to spawnSubTurn.
func SpawnSubTurn(ctx context.Context, cfg SubTurnConfig) (*toolshared.ToolResult, error) {
	al := AgentLoopFromContext(ctx)
	if al == nil {
		return nil, errors.New(
			"AgentLoop not found in context - ensure context is properly initialized",
		)
	}

	parentTS := turnStateFromContext(ctx)
	if parentTS == nil {
		return nil, errors.New(
			"parent turnState not found in context - cannot spawn sub-turn outside of a turn",
		)
	}

	return spawnSubTurn(ctx, al, parentTS, cfg)
}

func spawnSubTurn(
	ctx context.Context,
	al *AgentLoop,
	parentTS *turnState,
	cfg SubTurnConfig,
) (result *toolshared.ToolResult, err error) {
	start := time.Now()
	childID := cfg.ChildID
	var childTS *turnState
	var finalStatus TurnEndStatus
	defer func() {
		finalizeSubTurnOutcome(cfg.Outcome, start, childID, err, finalStatus, childTS)
	}()

	// Get effective SubTurn configuration
	rtCfg := al.getSubTurnConfig()

	// 0. Acquire concurrency semaphore FIRST to ensure it's released even if early validation fails.
	// Blocks if parent already has maxConcurrentSubTurns running, with a timeout to prevent indefinite blocking.
	// Also respects context cancellation so we don't block forever if parent is aborted.
	// NOTE: The semaphore is released immediately after runTurn completes (not in a defer) to
	// ensure it is freed before the cleanup phase (async result delivery), which may block on
	// a full pendingResults channel. Holding the semaphore through cleanup would allow the
	// parent's goroutine to be blocked waiting for a semaphore slot while child turns are
	// blocked delivering results — a deadlock.
	var semAcquired bool
	var releaseSlot func()
	if cfg.SlotHeld {
		// The spawn tool reserved the slot synchronously before acknowledging.
		semAcquired = true
		releaseSlot = cfg.SlotRelease
		if releaseSlot == nil {
			releaseSlot = func() {}
		}
	} else if parentTS.concurrencySem != nil {
		// A free slot wins over cancellation: once a spawn is acknowledged it
		// must start even if the parent turn ended in the meantime.
		select {
		case parentTS.concurrencySem <- struct{}{}:
			semAcquired = true
		default:
		}

		if !semAcquired {
			// Create a timeout context for semaphore acquisition
			timeoutCtx, cancel := context.WithTimeout(ctx, rtCfg.concurrencyTimeout)
			defer cancel()

			select {
			case parentTS.concurrencySem <- struct{}{}:
				semAcquired = true
			case <-timeoutCtx.Done():
				// Check parent context first - if it was canceled, propagate that error
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				// Otherwise it's our timeout
				return nil, fmt.Errorf("%w: all %d slots occupied for %v",
					ErrConcurrencyTimeout, rtCfg.maxConcurrent, rtCfg.concurrencyTimeout)
			}
		}
		releaseSlot = parentTS.releaseSubTurnSlotOnce()
	}
	if semAcquired && releaseSlot != nil {
		defer func() {
			if semAcquired {
				releaseSlot()
			}
		}()
	}

	// 1. Depth limit check
	if parentTS.depth >= rtCfg.maxDepth {
		logger.WarnCF("subturn", "Depth limit exceeded", map[string]any{
			"parent_id": parentTS.turnID,
			"depth":     parentTS.depth,
			"max_depth": rtCfg.maxDepth,
		})
		return nil, ErrDepthLimitExceeded
	}

	// 2. Determine timeout for child SubTurn
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = rtCfg.defaultTimeout
	}

	// 3. Create INDEPENDENT child context (not derived from parent ctx).
	// This allows the child to continue running after parent finishes gracefully.
	// The child has its own timeout for self-protection.
	childCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	if childID == "" {
		childID = al.generateSubTurnID()
	}

	// Resolve the agent instance for the child turn.
	// When TargetAgentID is set, look up that agent from the registry so the
	// child runs with the target's workspace, model, tools, and system prompt.
	// Otherwise fall back to the parent's agent (existing behavior).
	var baseAgent *AgentInstance
	if cfg.TargetAgentID != "" {
		var ok bool
		baseAgent, ok = al.registry.GetAgent(cfg.TargetAgentID)
		if !ok {
			return nil, fmt.Errorf("target agent %q not found in registry", cfg.TargetAgentID)
		}
	} else {
		baseAgent = parentTS.agent
		if baseAgent == nil {
			baseAgent = al.registry.GetDefaultAgent()
		}
	}
	if baseAgent == nil {
		return nil, errors.New("parent turnState has no agent instance")
	}
	ephemeralStore := cfg.Session
	if ephemeralStore == nil {
		ephemeralStore = newEphemeralSession()
	}
	agent := *baseAgent // shallow copy
	agent.Sessions = ephemeralStore
	// Clone the tool registry so child turn's tool registrations
	// don't pollute the parent's registry.
	if baseAgent.Tools != nil {
		agent.Tools = baseAgent.Tools.Clone()
		if tool, ok := agent.Tools.Get("todo"); ok {
			if todo, ok := tool.(*tools.TodoTool); ok {
				defer todo.ClearSession(agent.ID, childID)
			}
		}
	}

	// A child at the depth limit is a leaf: it cannot call spawn, so the
	// "when to delegate" prompt block would only advertise a dead tool.
	childCanSpawn := parentTS.depth+1 < rtCfg.maxDepth && agent.Tools != nil
	if childCanSpawn {
		_, childCanSpawn = agent.Tools.Get("spawn")
	}

	// Create processOptions for the child turn
	userMessage := cfg.SystemPrompt
	if strings.TrimSpace(cfg.Goal) != "" {
		userMessage = tools.SubagentGoalMessage(cfg.Context, cfg.Goal)
	}
	dispatch := DispatchRequest{
		SessionKey:     childID,
		UserMessage:    userMessage,
		Media:          nil,
		InboundContext: cloneInboundContext(parentTS.opts.Dispatch.InboundContext),
	}
	opts := processOptions{
		Dispatch:                 dispatch,
		SenderDisplayName:        parentTS.opts.SenderDisplayName,
		TurnProfile:              parentTS.profile,
		SystemPromptOverride:     cfg.ActualSystemPrompt,
		DefaultResponse:          "",
		EnableSummary:            false,
		SendResponse:             false,
		SuppressToolFeedback:     true, // child inherits the parent's chat context; don't leak its tool calls there
		SuppressSubagentGuidance: !childCanSpawn,
		NoHistory:                true, // SubTurns don't use session history
		SkipInitialSteeringPoll:  true,
	}
	if !opts.TurnProfile.Enabled {
		opts.TurnProfile = parentTS.opts.TurnProfile
	}
	if cfg.Session != nil {
		if history, historyErr := cfg.Session.GetHistory(ctx, childID); historyErr == nil {
			if len(history) > seedHistoryMaxMessages {
				history = history[len(history)-seedHistoryMaxMessages:]
			}
			opts.SeedHistory = messageutil.FilterInvalidHistoryMessages(history)
		} else {
			logger.WarnCF("subturn", "Failed to load continuation history",
				map[string]any{"child_id": childID, "error": historyErr.Error()})
		}
	}

	// Create event scope for the child turn
	scope := al.newTurnEventScope(
		agent.ID,
		childID,
		newTurnContext(opts.Dispatch.InboundContext, opts.Dispatch.RouteResult, opts.Dispatch.SessionScope),
	)

	// Create child turnState using the new API
	childTS = newTurnState(&agent, opts, scope)

	// Set SubTurn-specific fields
	childTS.childID = childID
	childTS.label = cfg.Label
	childTS.goal = cfg.Goal
	childTS.cancelFunc = cancel
	childTS.critical = cfg.Critical
	childTS.depth = parentTS.depth + 1
	childTS.parentTurnID = parentTS.turnID
	childTS.parentTurnState = parentTS
	childTS.pendingResults = make(chan *toolshared.ToolResult, subTurnPendingResultsBuffer)
	childTS.concurrencySem = make(chan struct{}, rtCfg.maxConcurrent)
	childTS.al = al                  // back-ref for hard abort cascade
	childTS.session = ephemeralStore // same store as agent.Sessions

	// Token budget initialization/inheritance
	if parentTS.tokenBudget != nil {
		childTS.tokenBudget = parentTS.tokenBudget
	} else if rtCfg.defaultTokenBudget > 0 {
		// Apply default token budget from config if no budget is set
		budget := &atomic.Int64{}
		budget.Store(int64(rtCfg.defaultTokenBudget))
		childTS.tokenBudget = budget
	}

	// IMPORTANT: Put childTS into childCtx so that code inside runTurn can retrieve it
	childCtx = withTurnState(childCtx, childTS)
	childCtx = WithAgentLoop(childCtx, al) // Propagate AgentLoop to child turn

	childTS.ctx = childCtx

	// Capture wall-clock deadline metadata before error finalization updates the
	// phase or the last-activity timestamp.
	go func() {
		<-childCtx.Done()
		if errors.Is(childCtx.Err(), context.DeadlineExceeded) {
			childTS.markTimedOut("deadline_exceeded")
		}
	}()

	if cfg.InactivityTimeout > 0 {
		startSubTurnInactivityWatchdog(childCtx, childTS, cfg.InactivityTimeout, cancel)
	}

	// Register child turn state so GetAllActiveTurns/Subagents can find it
	al.activeTurnStates.Store(childID, childTS)
	defer al.activeTurnStates.Delete(childID)

	// 4. Establish parent-child relationship (thread-safe)
	parentTS.mu.Lock()
	parentTS.childTurnIDs = append(parentTS.childTurnIDs, childID)
	parentTS.mu.Unlock()

	// 5. Emit Spawn event
	al.emitEvent(runtimeevents.KindAgentSubTurnSpawn,
		childTS.eventMeta("spawnSubTurn", "subturn.spawn"),
		SubTurnSpawnPayload{
			AgentID:      childTS.agentID,
			ChildID:      childID,
			Label:        cfg.Label,
			ParentTurnID: parentTS.turnID,
			Goal:         previewSubTurnText(cfg.Goal, 600),
			ContextLen:   len([]rune(cfg.Context)),
			Model:        childTS.agent.Model,
			Depth:        childTS.depth,
		},
	)

	// 6. Defer cleanup: deliver result (for async), emit End event, and recover from panics
	defer func() {
		if r := recover(); r != nil {
			logger.RecoverPanicNoExit(r)
			err = fmt.Errorf("subturn panicked: %v", r)
			result = nil
			logger.ErrorCF("subturn", "SubTurn panicked", map[string]any{
				"child_id":  childID,
				"parent_id": parentTS.turnID,
				"panic":     r,
			})
		}

		finalizeSubTurnOutcome(cfg.Outcome, start, childID, err, finalStatus, childTS)

		// An explicitly stopped child must not queue a second "canceled"
		// follow-up after the stop acknowledgement. The canceled outcome is
		// still recorded in the recent roster.
		if suppressSubTurnDelivery(childTS) {
			if result == nil {
				result = &toolshared.ToolResult{}
			}
			result.SuppressDelivery = true
		}

		// Result Delivery Strategy (Async vs Sync)
		if cfg.Async && !suppressSubTurnDelivery(childTS) {
			deliverSubTurnResult(al, parentTS, childID, result)
		}

		status := tools.SubTurnStatusCompleted
		reason := ""
		resultLen := 0
		truncated := false
		timeoutPhase := ""
		lastEventAgeMS := int64(0)
		durationMS := time.Since(start).Milliseconds()
		if cfg.Outcome != nil {
			status = cfg.Outcome.Status
			reason = cfg.Outcome.Reason
			resultLen = cfg.Outcome.ResultLen
			truncated = cfg.Outcome.Truncated
			timeoutPhase = cfg.Outcome.TimeoutPhase
			lastEventAgeMS = cfg.Outcome.LastEventAge.Milliseconds()
			durationMS = cfg.Outcome.Duration.Milliseconds()
		} else if err != nil {
			status = tools.SubTurnStatusFailed
			reason = err.Error()
		}
		if result != nil && resultLen == 0 {
			resultLen = len(result.ForLLM)
		}
		al.emitEvent(runtimeevents.KindAgentSubTurnEnd,
			childTS.eventMeta("spawnSubTurn", "subturn.end"),
			SubTurnEndPayload{
				AgentID:        childTS.agentID,
				ChildID:        childID,
				Label:          cfg.Label,
				Status:         status,
				Reason:         reason,
				DurationMS:     durationMS,
				ResultLen:      resultLen,
				Truncated:      truncated,
				TimeoutPhase:   timeoutPhase,
				LastEventAgeMS: lastEventAgeMS,
			},
		)
	}()

	// 7. Execute sub-turn via the real agent loop.
	pipeline := NewPipeline(al)
	turnRes, turnErr := al.runTurn(childCtx, childTS, pipeline)
	finalStatus = turnRes.status

	// Release the concurrency semaphore immediately after runTurn completes,
	// before the cleanup defer runs. This prevents a deadlock where:
	// - All semaphore slots are held by sub-turns in their cleanup phase
	// - Cleanup blocks on a full pendingResults channel
	// - The parent goroutine is blocked waiting for a semaphore slot
	// - The parent cannot consume pendingResults because it is blocked on the semaphore
	if semAcquired {
		releaseSlot()
		semAcquired = false // prevent the defer from double-releasing
	}

	if cfg.Outcome != nil {
		// Finalize before the recent roster snapshot: a canceled or timed-out
		// child must not be remembered as "completed" just because the cleanup
		// defer runs after rememberRecentSubTurn.
		finalizeSubTurnOutcome(cfg.Outcome, start, childID, turnErr, finalStatus, childTS)
		cfg.Outcome.Outstanding = al.collectOutstandingWork(childID)
	}

	// Convert turnResult to a tool result, keeping partial output on failure so
	// a timeout or cancel still returns the work the child completed.
	if turnErr != nil {
		err = turnErr
		result = &toolshared.ToolResult{
			Err:     turnErr,
			IsError: true,
		}
		partial := strings.TrimSpace(turnRes.finalContent)
		if partial != "" {
			result.ForLLM = fmt.Sprintf("SubTurn failed: %v\n\nPartial output:\n%s", turnErr, partial)
			result.ForUser = partial
		} else {
			result.ForLLM = fmt.Sprintf("SubTurn failed: %v", turnErr)
		}
	} else {
		result = &toolshared.ToolResult{
			ForLLM:  turnRes.finalContent,
			ForUser: turnRes.finalContent,
		}
	}

	spillSubTurnResult(childTS.workspace, childID, result, cfg.Outcome)
	if childTS.session != nil && len(turnRes.messages) > 0 {
		if storeErr := childTS.session.SetHistory(
			context.Background(),
			childID,
			nonSystemMessages(turnRes.messages),
		); storeErr != nil {
			logger.WarnCF("subturn", "Failed to retain continuation history",
				map[string]any{"child_id": childID, "error": storeErr.Error()})
		}
	}
	al.rememberRecentSubTurn(parentTS, childTS, cfg.Outcome, result)
	return result, err
}

// ====================== Child Join ======================

// releaseSubTurnSlotOnce returns an idempotent release function for one
// concurrency slot. Both the spawn tool and spawnSubTurn may call it.
func (ts *turnState) releaseSubTurnSlotOnce() func() {
	if ts == nil || ts.concurrencySem == nil {
		return func() {}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			<-ts.concurrencySem
		})
	}
}

// Begin implements tools.ChildTracker. The returned func delivers the child's
// result to this turn and releases the join, so a result is never lost between
// "child done" and "parent finished".
func (ts *turnState) Begin() func(*toolshared.ToolResult) {
	ts.children.Add(1)
	return func(result *toolshared.ToolResult) {
		defer ts.children.Done()
		deliverSubTurnResult(ts.al, ts, "", result)
	}
}

// joinChildren blocks until every tracked async child has delivered (or ctx
// ends) and returns their results as prompt messages. It drains pendingResults
// while waiting, so more than subTurnPendingResultsBuffer children cannot
// block on a full channel.
func (ts *turnState) joinChildren(ctx context.Context, filter func(string) string) []providers.Message {
	done := make(chan struct{})
	go func() {
		ts.children.Wait()
		close(done)
	}()

	var msgs []providers.Message
	collect := func(r *toolshared.ToolResult) {
		if r != nil && r.ForLLM != "" {
			msgs = append(msgs, subTurnResultPromptMessage(filter(r.ForLLM)))
		}
	}
	for {
		select {
		case r := <-ts.pendingResults:
			collect(r)
		case <-done:
			for {
				select {
				case r := <-ts.pendingResults:
					collect(r)
				default:
					return msgs
				}
			}
		case <-ctx.Done():
			return msgs
		}
	}
}

// ====================== Result Delivery ======================

// deliverSubTurnResult delivers a sub-turn result to the parent turn's pendingResults channel.
//
// IMPORTANT: This function is ONLY called for asynchronous sub-turns (Async=true).
// For synchronous sub-turns (Async=false), results are returned directly via the function
// return value to avoid double delivery.
//
// Delivery behavior:
//   - If parent turn is still running: attempts to deliver to pendingResults channel
//   - If channel is full: blocks until space is available or the parent finishes
//   - If parent turn has finished: emits agent.subturn.orphan (late arrival)
//
// Thread safety:
//   - Reads parent state under lock, then releases lock before channel send
//   - A send can race with the parent finishing; results that land after the
//     finish are reported as orphans instead of being silently dropped
//
// Event emissions:
//   - agent.subturn.result_delivered: successful delivery to channel
//   - agent.subturn.orphan: delivery failed (parent finished or delivery raced
//     with the parent finishing)
func deliverSubTurnResult(al *AgentLoop, parentTS *turnState, childID string, result *toolshared.ToolResult) {
	if result != nil && result.SuppressDelivery {
		return
	}

	// pendingResults is never closed (Finish only closes finishedChan), so
	// send-on-closed-channel panics should not happen. The recover remains as
	// a safety net for unexpected nil/closed channel states.
	defer func() {
		if r := recover(); r != nil {
			logger.RecoverPanicNoExit(r)
			logger.WarnCF("subturn", "recovered panic sending to pendingResults", map[string]any{
				"parent_id": parentTS.turnID,
				"child_id":  childID,
				"recover":   r,
			})
			if result != nil && al != nil {
				al.emitEvent(runtimeevents.KindAgentSubTurnOrphan,
					parentTS.eventMeta("deliverSubTurnResult", "subturn.orphan"),
					SubTurnOrphanPayload{ParentTurnID: parentTS.turnID, ChildTurnID: childID, Reason: "panic"},
				)
			}
		}
	}()
	parentTS.mu.Lock()
	isFinished := parentTS.isFinished.Load()
	resultChan := parentTS.pendingResults
	parentTS.mu.Unlock()

	// If parent turn has already finished, treat this as an orphan result
	if isFinished || resultChan == nil {
		if result != nil && al != nil {
			al.emitEvent(runtimeevents.KindAgentSubTurnOrphan,
				parentTS.eventMeta("deliverSubTurnResult", "subturn.orphan"),
				SubTurnOrphanPayload{ParentTurnID: parentTS.turnID, ChildTurnID: childID, Reason: "parent_finished"},
			)
		}
		return
	}

	// Parent Turn is still running → attempt to deliver result
	// We use a select statement with parentTS.Finished() to ensure that if the
	// parent turn finishes while we are waiting to send the result (e.g. channel
	// is full), we don't leak this goroutine by blocking forever.
	select {
	case resultChan <- result:
		// The parent may have finished between the isFinished check above and
		// this send. Such results are no longer consumed by the parent loop, so
		// report them as orphans instead of silently dropping them.
		if parentTS.isFinished.Load() {
			logger.WarnCF("subturn", "parent finished while result was being delivered", map[string]any{
				"parent_id": parentTS.turnID,
				"child_id":  childID,
			})
			if result != nil && al != nil {
				al.emitEvent(
					runtimeevents.KindAgentSubTurnOrphan,
					parentTS.eventMeta("deliverSubTurnResult", "subturn.orphan"),
					SubTurnOrphanPayload{
						ParentTurnID: parentTS.turnID,
						ChildTurnID:  childID,
						Reason:       "parent_finished",
					},
				)
			}
			return
		}
		// Successfully delivered
		if al != nil && result != nil {
			al.emitEvent(runtimeevents.KindAgentSubTurnResultDelivered,
				parentTS.eventMeta("deliverSubTurnResult", "subturn.result_delivered"),
				SubTurnResultDeliveredPayload{ContentLen: len(result.ForLLM)},
			)
		}
	case <-parentTS.Finished():
		// Parent finished while we were waiting to deliver.
		// The result cannot be delivered to the LLM, so it becomes an orphan.
		logger.WarnCF("subturn", "parent finished before result could be delivered", map[string]any{
			"parent_id": parentTS.turnID,
			"child_id":  childID,
		})
		if result != nil && al != nil {
			al.emitEvent(
				runtimeevents.KindAgentSubTurnOrphan,
				parentTS.eventMeta("deliverSubTurnResult", "subturn.orphan"),
				SubTurnOrphanPayload{
					ParentTurnID: parentTS.turnID,
					ChildTurnID:  childID,
					Reason:       "parent_finished_waiting",
				},
			)
		}
	}
}

// ====================== Other Types ======================

// ephemeralSessionStore is an in-memory session.SessionStore used by SubTurns.
// It does not persist to disk and auto-truncates history to maxEphemeralHistorySize.
type ephemeralSessionStore struct {
	mu      sync.Mutex
	history []providers.Message
	summary string
}

func newEphemeralSession() *ephemeralSessionStore {
	return &ephemeralSessionStore{}
}

func (e *ephemeralSessionStore) AddMessage(_ context.Context, _, role, content string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.history = append(e.history, providers.Message{Role: role, Content: content})
	e.truncateLocked()
	return nil
}

func (e *ephemeralSessionStore) AddFullMessage(_ context.Context, _ string, msg providers.Message) error {
	if messageutil.IsTransientAssistantThoughtMessage(msg) {
		return nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	e.history = append(e.history, msg)
	e.truncateLocked()
	return nil
}

func (e *ephemeralSessionStore) GetHistory(_ context.Context, _ string) ([]providers.Message, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]providers.Message, len(e.history))
	copy(out, e.history)
	return out, nil
}

func (e *ephemeralSessionStore) GetSummary(_ context.Context, _ string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.summary, nil
}

func (e *ephemeralSessionStore) SetSummary(_ context.Context, _, summary string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.summary = summary
	return nil
}

func (e *ephemeralSessionStore) SetHistory(_ context.Context, _ string, history []providers.Message) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	history = messageutil.FilterInvalidHistoryMessages(history)
	e.history = make([]providers.Message, len(history))
	copy(e.history, history)
	e.truncateLocked()
	return nil
}

func (e *ephemeralSessionStore) TruncateHistory(_ context.Context, _ string, keepLast int) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if keepLast <= 0 {
		e.history = nil
		return nil
	}

	if keepLast >= len(e.history) {
		return nil
	}
	e.history = e.history[len(e.history)-keepLast:]
	return nil
}

func (e *ephemeralSessionStore) Save(_ context.Context, _ string) error { return nil }
func (e *ephemeralSessionStore) Close() error                           { return nil }
func (e *ephemeralSessionStore) ListSessions() []string                 { return nil }

func (e *ephemeralSessionStore) truncateLocked() {
	if len(e.history) > maxEphemeralHistorySize {
		e.history = e.history[len(e.history)-maxEphemeralHistorySize:]
	}
}
