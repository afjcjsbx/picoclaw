// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/session"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
	"github.com/afjcjsbx/picoclaw/pkg/usage"
)

// =============================================================================
// TurnPhase - represents the current phase of a turn
// =============================================================================

type TurnPhase string

const (
	TurnPhaseSetup      TurnPhase = "setup"
	TurnPhaseRunning    TurnPhase = "running"
	TurnPhaseTools      TurnPhase = "tools"
	TurnPhaseFinalizing TurnPhase = "finalizing"
	TurnPhaseCompleted  TurnPhase = "completed"
	TurnPhaseAborted    TurnPhase = "aborted"
)

// =============================================================================
// Control signals - returned from Pipeline methods to drive runTurn's coordinator loop
// =============================================================================

type Control int

const (
	// ControlContinue tells the coordinator to jump back to the top of the turn loop
	// (equivalent to the original "goto turnLoop").
	ControlContinue Control = iota
	// ControlBreak tells the coordinator to exit the turn loop and proceed to Finalize.
	ControlBreak
	// ControlToolLoop tells the coordinator to execute the tool loop.
	ControlToolLoop
)

// ToolControl signals returned from ExecuteTools to drive tool loop iteration.
type ToolControl int

const (
	// ToolControlContinue tells the tool loop to jump to the next iteration
	// (pendingMessages arrived, SubTurn results, etc.).
	ToolControlContinue ToolControl = iota
	// ToolControlBreak tells the tool loop to exit and return to the coordinator.
	ToolControlBreak
	// ToolControlFinalize tells the coordinator that all tool responses were
	// handled and the turn should finalize without another LLM call.
	ToolControlFinalize
)

// LLMPhase indicates which phase the turn is executing in.
type LLMPhase int

const (
	LLMPhaseSetup LLMPhase = iota
	LLMPhasePreLLM
	LLMPhaseLLMCall
	LLMPhaseProcessing
	LLMPhaseToolLoop
	LLMPhaseTools
	LLMPhaseFinalizing
	LLMPhaseCompleted
	LLMPhaseAborted
)

// =============================================================================
// turnResult - returned from runTurn
// =============================================================================

type turnResult struct {
	finalContent string
	modelName    string
	status       TurnEndStatus
	followUps    []bus.InboundMessage
	// messages is the final model-visible conversation for a SubTurn. It is
	// captured only for child turns so a finished child can be continued.
	messages []providers.Message
}

// =============================================================================
// ActiveTurnInfo - public info about an active turn
// =============================================================================

type ActiveTurnInfo struct {
	TurnID        string
	ChildID       string
	Label         string
	Goal          string
	Model         string
	ThinkingLevel string
	TotalTokens   int
	AgentID       string
	SessionKey    string
	Channel       string
	ChatID        string
	UserMessage   string
	Phase         TurnPhase
	Iteration     int
	StartedAt     time.Time
	Depth         int
	ParentTurnID  string
	ChildTurnIDs  []string
}

// =============================================================================
// turnExecution - mutable state that persists across turn loop iterations
// =============================================================================

type turnExecution struct {
	// Core message state (accumulates throughout the turn)
	messages         []providers.Message // built from ContextBuilder, grows per-iteration
	loopWarnings     []providers.Message // turn-local warnings restored after context compaction
	pendingMessages  []providers.Message // steering/SubTurn messages awaiting injection
	history          []providers.Message // from ContextManager.Assemble
	summary          string
	currentTurnStart int

	// Turn output
	finalContent string

	// Iteration tracking
	iteration       int
	budgetWarned    bool // the iteration-budget checkpoint was already sent this turn
	runBudgetWarned bool // the run-budget wrap-up notice was already sent this turn

	// Per-iteration state set by Pipeline.PreLLM
	activeCandidates  []providers.FallbackCandidate
	activeModel       string
	activeModelConfig *config.ModelConfig
	activeProvider    providers.LLMProvider
	usedLight         bool

	// Active-model context and tool-result budgets. They follow the model that
	// actually serves the turn, including a routing light model or a fallback
	// candidate, so a smaller window never inherits the primary's limits.
	contextWindow         int
	contextWindowKnown    bool
	maxTokens             int
	toolResultBudgetRunes int
	toolTurnBudgetRunes   int

	// Mid-turn routing guards. toolIterationStreak counts consecutive
	// light-model responses that requested tools.
	toolIterationStreak int
	escalatedToPrimary  bool
	// imageRouteDisabled is set once the image model failed and the turn fell
	// back to the base model, so later iterations do not route to it again.
	imageRouteDisabled bool
	// textToolCallRetries counts correction retries after a tool call written as text.
	textToolCallRetries int

	// LLM call per-iteration state
	response            *providers.LLMResponse
	normalizedToolCalls []providers.ToolCall
	allResponsesHandled bool
	streamingPublisher  *streamingChunkPublisher
	streamingFallback   bool
	suppressReasoning   bool
	callMessages        []providers.Message
	providerToolDefs    []providers.ToolDefinition
	llmModel            string
	llmModelName        string
	llmOpts             map[string]any
	gracefulTerminal    bool
	useNativeSearch     bool
	ownedProviders      []providers.LLMProvider
	// lastContextUsageNotified deduplicates live context-window updates so a
	// retried request with an unchanged prompt does not resend the event.
	lastContextUsageNotified *bus.ContextUsage
	// preparedCompactionAttempted is set when a background summary pass was
	// actually started in this turn. It prevents repeated starts during a long
	// tool loop when no older turns are eligible to summarize, and is cleared
	// after a successful compaction so a later band crossing can prepare again.
	preparedCompactionAttempted bool

	// Phase tracking
	phase LLMPhase

	// Abort signaling for coordinator (set by Pipeline methods)
	abortedByHardAbort bool // true when hard abort triggered during LLM/tools
	abortedByHook      bool // true when HookActionAbortTurn triggered
}

func (exec *turnExecution) closeOwnedProviders() {
	if exec == nil {
		return
	}
	closeUniqueStatefulProviders(exec.ownedProviders...)
	exec.ownedProviders = nil
}

// newTurnExecution creates a turnExecution initialized from turnState and options.
func newTurnExecution(
	agent *AgentInstance,
	opts processOptions,
	history []providers.Message,
	summary string,
	messages []providers.Message,
) *turnExecution {
	return &turnExecution{
		history:               history,
		summary:               summary,
		messages:              messages,
		pendingMessages:       append([]providers.Message(nil), opts.InitialSteeringMessages...),
		currentTurnStart:      len(messages),
		iteration:             0,
		phase:                 LLMPhaseSetup,
		contextWindow:         agent.ContextWindow,
		contextWindowKnown:    agent.ContextWindowKnown,
		maxTokens:             agent.MaxTokens,
		toolResultBudgetRunes: agent.MaxInlineResultRunes,
		toolTurnBudgetRunes:   agent.ToolTurnBudgetRunes,
	}
}

// turnTiming holds wall-clock metrics that belong to the whole turn rather
// than any individual provider response.
type turnTiming struct {
	toolDuration time.Duration
	toolCalls    int
	ttftTotal    time.Duration
	ttftSamples  int
	elapsed      time.Duration
	sealed       bool
}

// =============================================================================
// turnState - the full state for a turn, constructed once per turn
// =============================================================================

type turnState struct {
	mu sync.RWMutex

	agent   *AgentInstance
	opts    processOptions
	profile config.EffectiveTurnProfile
	scope   turnEventScope

	turnID            string
	childID           string // registry handle for sub-turns; empty for root turns
	label             string // display label supplied by the spawning tool
	goal              string // goal supplied by the spawning tool
	agentID           string
	sessionKey        string
	activeSkills      []string
	attemptedSkills   []string
	skillContextTrace []SkillContextSnapshot
	toolKinds         []string
	toolExecutions    []ToolExecutionRecord
	turnCtx           *TurnContext

	channel     string
	chatID      string
	workspace   string
	userMessage string
	media       []string

	phase        TurnPhase
	iteration    int
	startedAt    time.Time
	lastActivity time.Time
	finalContent string

	// Timeout metadata. timedOut is set by the inactivity watchdog or when the
	// wall-clock deadline fires during finalization, so the outcome can report
	// the phase and how long the child had been idle.
	timedOut            bool
	timeoutReason       string
	timeoutPhase        string
	timeoutLastEventAge time.Duration

	followUps []bus.InboundMessage

	gracefulInterrupt     bool
	gracefulInterruptHint string
	gracefulTerminalUsed  bool
	gracefulPrompt        string // overrides the default interrupt hint text
	hardAbort             bool
	providerCancel        context.CancelFunc
	turnCancel            context.CancelFunc

	restorePointHistory []providers.Message
	restorePointSummary string
	// restoreSummaryPinned freezes restorePointSummary once the session summary
	// holds part of this turn, so a rollback does not keep the aborted work.
	restoreSummaryPinned bool
	persistedMessages    []providers.Message
	// liveTranscript is the current model-visible transcript for active child
	// turns. Sub-turns skip session persistence (NoHistory), so this snapshot
	// lets dashboards inspect their conversation while they are still running.
	liveTranscript []providers.Message

	// SubTurn support (from HEAD)
	depth                int                         // SubTurn depth (0 for root turn)
	parentTurnID         string                      // Parent turn ID (empty for root turn)
	childTurnIDs         []string                    // Child turn IDs
	pendingResults       chan *toolshared.ToolResult // Channel for SubTurn results
	concurrencySem       chan struct{}               // Semaphore for limiting concurrent SubTurns
	children             sync.WaitGroup              // Async children a SubTurn must join before finishing
	joinSubTurns         bool                        // Root turns in CLI mode join spawned children
	isFinished           atomic.Bool                 // Whether this turn has finished
	session              session.SessionStore        // Session store reference
	initialHistoryLength int                         // Snapshot of history length at turn start

	// Additional SubTurn fields
	ctx        context.Context    // Context for this turn
	cancelFunc context.CancelFunc // Cancel function for this turn's context
	critical   bool               // Whether this SubTurn should continue after parent ends
	// suppressResultDelivery is set when the parent explicitly stops this
	// child. The stop acknowledgement is the only result the parent needs; the
	// canceled child remains visible in spawn_status.
	suppressResultDelivery atomic.Bool
	parentTurnState        *turnState    // Reference to parent turnState
	parentEnded            atomic.Bool   // Whether parent has ended
	closeOnce              sync.Once     // Ensures pendingResults channel is closed once
	finishedChan           chan struct{} // Closed when turn finishes

	// Token budget tracking
	tokenBudget      *atomic.Int64        // Shared token budget counter
	lastFinishReason string               // Last LLM finish_reason
	turnUsage        *providers.UsageInfo // Aggregated usage across all LLM calls in the turn
	timing           turnTiming

	// Back-reference to the owning AgentLoop (set on every turn, used for hard abort cascade)
	al *AgentLoop

	// Tool-loop detection is scoped to a single turn.
	loopDetectionHistory []uint64
	loopDetectionNext    int
	loopDetectionConfig  config.LoopDetectionConfig
	// Periodic 2-4 call cycles use their own short history so a period-4
	// cycle can still trigger the critical threshold when window_size is small.
	loopCycleHistory []uint64
	loopCycleRuns    [loopCycleMaxPeriod + 1]int
	loopFailureTool  string // tool of the current run of failed calls
	loopFailureCount int
	deniedToolCounts map[string]int // denied calls per tool this turn
	loopWebSearches  int            // web_search calls let through this turn
	loopSubagents    int            // spawn, subagent and delegate calls let through this turn

	// Latest explanation shown in compact tool feedback (channels that cannot
	// edit messages), used to avoid repeating it on every tool call.
	lastToolFeedbackExplanation string

	// modelFailoverNotified deduplicates per-turn model failure notices shown
	// in the Web UI activity panel. The key ignores volatile fields such as the
	// remaining cooldown or duration so one broken candidate is reported once.
	modelFailoverNotified map[string]struct{}
}

// =============================================================================
// turnState constructors and active turn management
// =============================================================================

func newTurnState(agent *AgentInstance, opts processOptions, scope turnEventScope) *turnState {
	// Cron origin survives in SenderID when a scheduled turn spawns a subturn.
	// The session key also identifies a scheduled root turn if sender metadata is absent;
	// with a real sender it is a user continuing a cron session, who keeps the tool.
	senderID := opts.Dispatch.SenderID()
	if agent != nil && agent.Tools != nil &&
		(senderID == "cron" || (senderID == "" && strings.HasPrefix(opts.Dispatch.SessionKey, cronSessionKeyPrefix))) {
		cronAgent := *agent
		cronAgent.Tools = agent.Tools.CloneWithout("cron")
		agent = &cronAgent
	}

	ts := &turnState{
		agent:               agent,
		opts:                opts,
		profile:             opts.TurnProfile,
		scope:               scope,
		turnID:              scope.turnID,
		agentID:             agent.ID,
		sessionKey:          opts.Dispatch.SessionKey,
		activeSkills:        activeSkillNames(agent, opts),
		turnCtx:             cloneTurnContext(scope.context),
		channel:             opts.Dispatch.Channel(),
		chatID:              opts.Dispatch.ChatID(),
		workspace:           agent.Workspace,
		userMessage:         opts.Dispatch.UserMessage,
		media:               append([]string(nil), opts.Dispatch.Media...),
		phase:               TurnPhaseSetup,
		startedAt:           time.Now(),
		lastActivity:        time.Now(),
		loopDetectionConfig: agent.LoopDetection.Normalized(),
	}

	// Bind session store and capture initial history length for rollback logic
	if agent != nil && agent.Sessions != nil {
		ts.session = agent.Sessions
		// newTurnState has no context of its own; the snapshot it takes only
		// touches the local session store, so a background context is used.
		history, err := agent.Sessions.GetHistory(context.Background(), opts.Dispatch.SessionKey)
		if err != nil {
			warnSessionStoreError(opts.Dispatch.SessionKey, "get history", err)
			history = []providers.Message{}
		}
		ts.initialHistoryLength = len(history)
		ts.restorePointHistory = append([]providers.Message(nil), history...)
		summary, err := agent.Sessions.GetSummary(context.Background(), opts.Dispatch.SessionKey)
		if err != nil {
			warnSessionStoreError(opts.Dispatch.SessionKey, "get summary", err)
			summary = ""
		}
		ts.restorePointSummary = summary
	}

	return ts
}

func (al *AgentLoop) registerActiveTurn(ts *turnState) {
	al.activeTurnStates.Store(ts.sessionKey, ts)
}

func (al *AgentLoop) clearActiveTurn(ts *turnState) {
	al.releaseSessionTurnState(ts.sessionKey, ts)
}

func (al *AgentLoop) releaseSessionTurnState(sessionKey string, expected *turnState) {
	if expected == nil {
		al.activeTurnStates.Delete(sessionKey)
		return
	}
	if actual, ok := al.activeTurnStates.Load(sessionKey); ok && actual == expected {
		al.activeTurnStates.Delete(sessionKey)
	}
}

func (al *AgentLoop) getActiveTurnState(sessionKey string) *turnState {
	if val, ok := al.activeTurnStates.Load(sessionKey); ok {
		if ts, ok := val.(*turnState); ok {
			return ts
		}
		// Unexpected non-*turnState value — treat as "no active turn" to avoid
		// panics. This should not happen under normal operation.
	}
	return nil
}

// activeTurnMessageCountForSession returns the active turn's protected message
// count for a session, or zero when no turn is running.
func (al *AgentLoop) activeTurnMessageCountForSession(sessionKey string) int {
	if al == nil {
		return 0
	}
	ts := al.getActiveTurnState(sessionKey)
	if ts == nil {
		return 0
	}
	return activeTurnMessageCount(ts, nil)
}

// getAnyActiveTurnState returns any active turn state (for backward compatibility)
func (al *AgentLoop) getAnyActiveTurnState() *turnState {
	var firstTS *turnState
	al.activeTurnStates.Range(func(key, value any) bool {
		if ts, ok := value.(*turnState); ok {
			firstTS = ts
			return false
		}
		return true
	})
	return firstTS
}

func (al *AgentLoop) GetActiveTurnBySession(sessionKey string) *ActiveTurnInfo {
	ts := al.getActiveTurnState(sessionKey)
	if ts == nil {
		return nil
	}
	info := ts.snapshot()
	return &info
}

// =============================================================================
// turnState - getters and setters
// =============================================================================

// GetActiveTurnTree returns the active root turn of sessionKey followed by its
// still-running descendant SubTurns (subagents), depth-first. The root is always
// the first element. Children that already finished are skipped. Returns nil when
// the session has no active turn.
func (al *AgentLoop) GetActiveTurnTree(sessionKey string) []ActiveTurnInfo {
	root := al.getActiveTurnState(sessionKey)
	if root == nil {
		return nil
	}

	var tree []ActiveTurnInfo
	var walk func(ts *turnState)
	walk = func(ts *turnState) {
		info := ts.snapshot()
		tree = append(tree, info)
		for _, childID := range info.ChildTurnIDs {
			// SubTurns are registered under their own turn ID, not the session key.
			val, ok := al.activeTurnStates.Load(childID)
			if !ok {
				continue
			}
			if child, ok := val.(*turnState); ok {
				walk(child)
			}
		}
	}
	walk(root)

	// Async spawns outlive the turn that started them, so a later root (e.g. the
	// /subagents command itself) no longer lists them in childTurnIDs. Attach
	// them to the current root.
	al.activeTurnStates.Range(func(_, val any) bool {
		child, ok := val.(*turnState)
		if !ok || child.parentTurnState == nil {
			return true
		}
		prev := child.parentTurnState
		if prev == root || prev.parentTurnState != nil || prev.sessionKey != sessionKey {
			return true
		}
		start := len(tree)
		walk(child)
		tree[start].ParentTurnID = tree[0].TurnID
		return true
	})
	return tree
}

// ListActiveTurns returns snapshots of every registered active turn, including
// root turns and nested SubTurns. Callers that only care about subagents should
// filter on Depth > 0. The result is ordered by start time, then turn ID, so a
// status endpoint can render a stable list while polling.
func (al *AgentLoop) ListActiveTurns() []ActiveTurnInfo {
	turns := make([]ActiveTurnInfo, 0)
	al.activeTurnStates.Range(func(_, value any) bool {
		ts, ok := value.(*turnState)
		if !ok {
			return true
		}
		turns = append(turns, ts.snapshot())
		return true
	})
	sort.Slice(turns, func(i, j int) bool {
		if !turns[i].StartedAt.Equal(turns[j].StartedAt) {
			return turns[i].StartedAt.Before(turns[j].StartedAt)
		}
		return turns[i].TurnID < turns[j].TurnID
	})
	return turns
}

func (ts *turnState) snapshot() ActiveTurnInfo {
	ts.mu.RLock()
	defer ts.mu.RUnlock()

	model := ""
	thinkingLevel := ""
	if ts.agent != nil {
		model = ts.agent.Model
		if ts.agent.ThinkingLevelConfigured {
			thinkingLevel = string(ts.agent.ThinkingLevel)
		}
	}
	totalTokens := 0
	if ts.turnUsage != nil {
		totalTokens = ts.turnUsage.TotalOrSum()
	}

	return ActiveTurnInfo{
		TurnID:        ts.turnID,
		ChildID:       ts.childID,
		Label:         ts.label,
		Goal:          ts.goal,
		Model:         model,
		ThinkingLevel: thinkingLevel,
		TotalTokens:   totalTokens,
		AgentID:       ts.agentID,
		SessionKey:    ts.sessionKey,
		Channel:       ts.channel,
		ChatID:        ts.chatID,
		UserMessage:   ts.userMessage,
		Phase:         ts.phase,
		Iteration:     ts.iteration,
		StartedAt:     ts.startedAt,
		Depth:         ts.depth,
		ParentTurnID:  ts.parentTurnID,
		ChildTurnIDs:  append([]string(nil), ts.childTurnIDs...),
	}
}

func (ts *turnState) setPhase(phase TurnPhase) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.phase = phase
	ts.lastActivity = time.Now()
}

func (ts *turnState) setIteration(iteration int) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.iteration = iteration
	ts.lastActivity = time.Now()
}

func (ts *turnState) lastActivityAge() time.Duration {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	if ts.lastActivity.IsZero() {
		return 0
	}
	return time.Since(ts.lastActivity)
}

func (ts *turnState) markTimedOut(reason string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.timedOut {
		return
	}
	ts.timedOut = true
	ts.timeoutReason = reason
	ts.timeoutPhase = string(ts.phase)
	if !ts.lastActivity.IsZero() {
		ts.timeoutLastEventAge = time.Since(ts.lastActivity)
	}
}

func (ts *turnState) timeoutDetails() (phase string, lastEventAge time.Duration, reason string, ok bool) {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	return ts.timeoutPhase, ts.timeoutLastEventAge, ts.timeoutReason, ts.timedOut
}

func (ts *turnState) currentIteration() int {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	return ts.iteration
}

func (ts *turnState) setFinalContent(content string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.finalContent = content
}

func (ts *turnState) finalContentLen() int {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	return len(ts.finalContent)
}

func (ts *turnState) finalContentSnapshot() string {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	return ts.finalContent
}

func (ts *turnState) recordToolKind(tool string) {
	tool = strings.TrimSpace(tool)
	if tool == "" {
		return
	}

	ts.mu.Lock()
	defer ts.mu.Unlock()

	for _, existing := range ts.toolKinds {
		if existing == tool {
			return
		}
	}
	ts.toolKinds = append(ts.toolKinds, tool)
}

func (ts *turnState) toolKindsSnapshot() []string {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	return append([]string(nil), ts.toolKinds...)
}

func (ts *turnState) recordToolExecution(tool string, success bool, errorSummary string, skillNames []string) {
	tool = strings.TrimSpace(tool)
	if tool == "" {
		return
	}

	ts.recordToolKind(tool)

	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.toolExecutions = append(ts.toolExecutions, ToolExecutionRecord{
		Name:         tool,
		Success:      success,
		ErrorSummary: strings.TrimSpace(errorSummary),
		SkillNames:   append([]string(nil), skillNames...),
	})
}

func (ts *turnState) toolExecutionsSnapshot() []ToolExecutionRecord {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	if len(ts.toolExecutions) == 0 {
		return nil
	}

	out := make([]ToolExecutionRecord, 0, len(ts.toolExecutions))
	for _, exec := range ts.toolExecutions {
		out = append(out, ToolExecutionRecord{
			Name:         exec.Name,
			Success:      exec.Success,
			ErrorSummary: exec.ErrorSummary,
			SkillNames:   append([]string(nil), exec.SkillNames...),
		})
	}
	return out
}

func (ts *turnState) recordAttemptedSkills(skillNames []string) {
	if len(skillNames) == 0 {
		return
	}

	ts.mu.Lock()
	defer ts.mu.Unlock()

	for _, skillName := range skillNames {
		skillName = strings.TrimSpace(skillName)
		if skillName == "" {
			continue
		}
		seen := false
		for _, existing := range ts.attemptedSkills {
			if existing == skillName {
				seen = true
				break
			}
		}
		if seen {
			continue
		}
		ts.attemptedSkills = append(ts.attemptedSkills, skillName)
	}
}

func (ts *turnState) attemptedSkillsSnapshot() []string {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	return append([]string(nil), ts.attemptedSkills...)
}

func (ts *turnState) recordSkillContextSnapshot(trigger string, skillNames []string) {
	if len(skillNames) == 0 {
		return
	}

	filtered := make([]string, 0, len(skillNames))
	for _, skillName := range skillNames {
		skillName = strings.TrimSpace(skillName)
		if skillName == "" {
			continue
		}
		filtered = append(filtered, skillName)
	}
	if len(filtered) == 0 {
		return
	}

	ts.recordAttemptedSkills(filtered)

	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.skillContextTrace = append(ts.skillContextTrace, SkillContextSnapshot{
		Sequence:   len(ts.skillContextTrace) + 1,
		Trigger:    trigger,
		SkillNames: append([]string(nil), filtered...),
	})
}

func (ts *turnState) latestSkillContextSnapshot() []string {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	if len(ts.skillContextTrace) == 0 {
		return nil
	}
	return append([]string(nil), ts.skillContextTrace[len(ts.skillContextTrace)-1].SkillNames...)
}

func (ts *turnState) skillContextSnapshotsSnapshot() []SkillContextSnapshot {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	if len(ts.skillContextTrace) == 0 {
		return nil
	}

	snapshots := make([]SkillContextSnapshot, 0, len(ts.skillContextTrace))
	for _, snapshot := range ts.skillContextTrace {
		snapshots = append(snapshots, SkillContextSnapshot{
			Sequence:   snapshot.Sequence,
			Trigger:    snapshot.Trigger,
			SkillNames: append([]string(nil), snapshot.SkillNames...),
		})
	}
	return snapshots
}

func (ts *turnState) setTurnCancel(cancel context.CancelFunc) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.turnCancel = cancel
}

func (ts *turnState) setProviderCancel(cancel context.CancelFunc) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.providerCancel = cancel
}

func (ts *turnState) clearProviderCancel(_ context.CancelFunc) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.providerCancel = nil
}

// requestIterationLimitSummary arms the one tool-less terminal call used to
// wrap up a turn whose iteration budget is spent.
func (ts *turnState) requestIterationLimitSummary() bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.hardAbort {
		return false
	}
	ts.gracefulInterrupt = true
	ts.gracefulPrompt = maxIterationsSummaryRequest
	return true
}

func (ts *turnState) gracefulInterruptRequested() (bool, string) {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	return ts.gracefulInterrupt && !ts.gracefulTerminalUsed, ts.gracefulInterruptHint
}

func (ts *turnState) markGracefulTerminalUsed() {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.gracefulTerminalUsed = true
}

func (ts *turnState) requestHardAbort() bool {
	ts.mu.Lock()
	if ts.hardAbort {
		ts.mu.Unlock()
		return false
	}
	ts.hardAbort = true
	turnCancel := ts.turnCancel
	providerCancel := ts.providerCancel
	ts.mu.Unlock()

	if providerCancel != nil {
		providerCancel()
	}
	if turnCancel != nil {
		turnCancel()
	}
	return true
}

func (ts *turnState) hardAbortRequested() bool {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	return ts.hardAbort
}

func (ts *turnState) eventMeta(source, tracePath string) HookMeta {
	snap := ts.snapshot()
	return HookMeta{
		AgentID:              snap.AgentID,
		TurnID:               snap.TurnID,
		SessionKey:           snap.SessionKey,
		Iteration:            snap.Iteration,
		Source:               source,
		TracePath:            tracePath,
		turnContext:          cloneTurnContext(ts.turnCtx),
		suppressToolFeedback: ts.opts.SuppressToolFeedback,
	}
}

func (ts *turnState) captureRestorePoint(history []providers.Message, summary string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.restorePointHistory = append([]providers.Message(nil), history...)
	if !ts.restoreSummaryPinned {
		ts.restorePointSummary = summary
	}
}

// pinRestoreSummary sets the summary a rollback restores to summary, the last
// one free of this turn, and keeps it there for the rest of the turn.
func (ts *turnState) pinRestoreSummary(summary string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if !ts.restoreSummaryPinned {
		ts.restorePointSummary = summary
		ts.restoreSummaryPinned = true
	}
}

func (ts *turnState) recordPersistedMessage(msg providers.Message) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.persistedMessages = append(ts.persistedMessages, msg)
}

// replacePersistedMessages rewrites the turn's persisted-message record after
// compaction replaced part of the turn in the session.
func (ts *turnState) replacePersistedMessages(msgs []providers.Message) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.persistedMessages = append([]providers.Message(nil), msgs...)
}

func (ts *turnState) persistedMessagesSnapshot() []providers.Message {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	return append([]providers.Message(nil), ts.persistedMessages...)
}

// setLiveTranscript stores the non-system messages currently visible to an
// active child turn so the dashboard can render its conversation live.
func (ts *turnState) setLiveTranscript(messages []providers.Message) {
	if ts == nil || ts.depth <= 0 {
		return
	}
	nonSystem := nonSystemMessages(messages)
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.liveTranscript = nonSystem
}

func (ts *turnState) liveTranscriptSnapshot() []providers.Message {
	if ts == nil {
		return nil
	}
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	return append([]providers.Message(nil), ts.liveTranscript...)
}

func (ts *turnState) refreshRestorePointFromSession(agent *AgentInstance) {
	// The helper has no context of its own; refreshing the restore point only
	// touches the local session store, so a background context is used.
	history, err := agent.Sessions.GetHistory(context.Background(), ts.sessionKey)
	if err != nil {
		warnSessionStoreError(ts.sessionKey, "get history", err)
		history = []providers.Message{}
	}
	summary, err := agent.Sessions.GetSummary(context.Background(), ts.sessionKey)
	if err != nil {
		warnSessionStoreError(ts.sessionKey, "get summary", err)
		summary = ""
	}

	persisted := ts.persistedMessagesSnapshot()

	if matched := matchingTurnMessageTail(history, persisted); matched > 0 {
		history = append([]providers.Message(nil), history[:len(history)-matched]...)
	}

	ts.captureRestorePoint(history, summary)
	// Compaction may have shrunk the history that precedes this turn; a hard
	// abort rolls the session back to exactly that length.
	ts.mu.Lock()
	ts.initialHistoryLength = len(history)
	ts.mu.Unlock()
}

func (ts *turnState) initialHistoryLen() int {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	return ts.initialHistoryLength
}

// ingestMessage calls the ContextManager's Ingest method for a persisted message.
// Errors are logged but never block the turn.
func (ts *turnState) ingestMessage(ctx context.Context, al *AgentLoop, msg providers.Message) {
	if al.contextManager == nil {
		return
	}
	if err := al.contextManager.Ingest(ctx, &IngestRequest{
		SessionKey: ts.sessionKey,
		Message:    msg,
	}); err != nil {
		logger.WarnCF("agent", "Context manager ingest failed", map[string]any{
			"session_key": ts.sessionKey,
			"error":       err.Error(),
		})
	}
}

func (ts *turnState) restoreSession(agent *AgentInstance) error {
	ts.mu.RLock()
	history := append([]providers.Message(nil), ts.restorePointHistory...)
	summary := stripSubagentRoster(ts.restorePointSummary)
	ts.mu.RUnlock()

	// restoreSession has no context of its own; restoring only touches the
	// local session store, so a background context is used.
	ctx := context.Background()
	if err := agent.Sessions.SetHistory(ctx, ts.sessionKey, history); err != nil {
		return fmt.Errorf("restore session history: %w", err)
	}
	if err := agent.Sessions.SetSummary(ctx, ts.sessionKey, summary); err != nil {
		return fmt.Errorf("restore session summary: %w", err)
	}
	return agent.Sessions.Save(ctx, ts.sessionKey)
}

func matchingTurnMessageTail(history, persisted []providers.Message) int {
	maxMatch := min(len(history), len(persisted))
	for size := maxMatch; size > 0; size-- {
		if messageSlicesEquivalent(history[len(history)-size:], persisted[len(persisted)-size:]) {
			return size
		}
	}
	return 0
}

func splitHistoryForActiveTurn(
	history []providers.Message,
	persisted []providers.Message,
) ([]providers.Message, []providers.Message) {
	matched := matchingTurnMessageTail(history, persisted)
	if matched <= 0 {
		return append([]providers.Message(nil), history...), nil
	}

	stable := append([]providers.Message(nil), history[:len(history)-matched]...)
	protected := append([]providers.Message(nil), history[len(history)-matched:]...)
	return stable, protected
}

func messageSlicesEquivalent(a, b []providers.Message) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !messagesEquivalent(a[i], b[i]) {
			return false
		}
	}
	return true
}

func messagesEquivalent(a, b providers.Message) bool {
	return reflect.DeepEqual(normalizeMessageForComparison(a), normalizeMessageForComparison(b))
}

func normalizeMessageForComparison(msg providers.Message) providers.Message {
	msg.PromptLayer = ""
	msg.PromptSlot = ""
	msg.PromptSource = ""
	// The session store stamps CreatedAt on what it keeps; the turn's own record
	// of the same message has none.
	msg.CreatedAt = nil

	if len(msg.Media) == 0 {
		msg.Media = nil
	}
	if len(msg.Attachments) == 0 {
		msg.Attachments = nil
	}
	if len(msg.SystemParts) == 0 {
		msg.SystemParts = nil
	} else {
		msg.SystemParts = append([]providers.ContentBlock(nil), msg.SystemParts...)
		for i := range msg.SystemParts {
			msg.SystemParts[i].PromptLayer = ""
			msg.SystemParts[i].PromptSlot = ""
			msg.SystemParts[i].PromptSource = ""
		}
	}
	if len(msg.ToolCalls) == 0 {
		msg.ToolCalls = nil
	} else {
		msg.ToolCalls = append([]providers.ToolCall(nil), msg.ToolCalls...)
		for i := range msg.ToolCalls {
			msg.ToolCalls[i].Name = ""
			msg.ToolCalls[i].Arguments = nil
			msg.ToolCalls[i].ThoughtSignature = ""
			if msg.ToolCalls[i].Function != nil {
				fn := *msg.ToolCalls[i].Function
				fn.ThoughtSignature = ""
				msg.ToolCalls[i].Function = &fn
			}
		}
	}

	return msg
}

func (ts *turnState) interruptHintMessage() providers.Message {
	_, hint := ts.gracefulInterruptRequested()
	ts.mu.RLock()
	prompt := ts.gracefulPrompt
	ts.mu.RUnlock()
	if prompt != "" {
		return interruptPromptMessage(prompt)
	}
	content := "Interrupt requested. Stop scheduling tools and provide a short final summary."
	if hint != "" {
		content += "\n\nInterrupt hint: " + hint
	}
	return interruptPromptMessage(content)
}

// =============================================================================
// SubTurn-related methods
// =============================================================================

// Finish marks the turn as finished, signals waiting SubTurns and cancels the
// turn context.
func (ts *turnState) Finish(isHardAbort bool) {
	ts.isFinished.Store(true)

	// Close the finished signal exactly once. pendingResults is intentionally
	// left open: concurrent SubTurn deliveries may still be sending on it and
	// closing it here would race with deliverSubTurnResult, turning valid
	// deliveries into recovered "send on closed channel" panics. The channel is
	// reclaimed by the GC together with the turn state.
	ts.closeOnce.Do(func() {
		ts.mu.Lock()
		if ts.finishedChan == nil {
			ts.finishedChan = make(chan struct{})
		}
		close(ts.finishedChan)
		ts.mu.Unlock()
	})

	// Any graceful finish must signal direct children so nested SubTurns can
	// observe parent completion and decide whether to stop or continue.
	if !isHardAbort {
		ts.parentEnded.Store(true)
	}

	// Cancel the turn context
	if ts.cancelFunc != nil {
		ts.cancelFunc()
	}

	// Hard abort cascades to all child turns
	if isHardAbort && ts.al != nil {
		ts.mu.RLock()
		children := append([]string(nil), ts.childTurnIDs...)
		ts.mu.RUnlock()
		for _, childID := range children {
			if val, ok := ts.al.activeTurnStates.Load(childID); ok {
				if child, ok := val.(*turnState); ok {
					child.Finish(true)
				}
			}
		}
	}
}

// Finished returns whether the turn has finished
func (ts *turnState) Finished() chan struct{} {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.finishedChan == nil {
		ts.finishedChan = make(chan struct{})
	}
	return ts.finishedChan
}

// IsParentEnded checks if the parent turn has ended
func (ts *turnState) IsParentEnded() bool {
	if ts.parentTurnState == nil {
		return false
	}
	return ts.parentTurnState.parentEnded.Load()
}

// GetLastFinishReason returns the last LLM finish_reason
func (ts *turnState) GetLastFinishReason() string {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	return ts.lastFinishReason
}

// SetLastFinishReason sets the last LLM finish_reason
func (ts *turnState) SetLastFinishReason(reason string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.lastFinishReason = reason
}

// AddUsage accumulates provider-reported usage across the LLM calls that make
// up this turn, including tool-call iterations. model is the model that served
// the call and keys the per-model split kept for multi-model turns.
func (ts *turnState) AddUsage(model string, call *providers.UsageInfo) {
	if ts == nil || call == nil || !call.HasUsage() {
		return
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.turnUsage == nil {
		ts.turnUsage = &providers.UsageInfo{}
	}
	ts.turnUsage.AddCall(call)
	// ContextTokens describes the turn rather than a single provider response:
	// keep the last prompt size so callers can distinguish billed input from
	// the live context window.
	ts.turnUsage.ContextTokens = call.PromptTokens
	ts.turnUsage.ByModel = addModelCall(ts.turnUsage.ByModel, model, call)
}

func (ts *turnState) recordToolDuration(duration time.Duration) {
	if ts == nil || duration <= 0 {
		return
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.timing.toolDuration += duration
}

func (ts *turnState) recordToolCalls(n int) {
	if ts == nil || n <= 0 {
		return
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.timing.toolCalls += n
}

func (ts *turnState) recordTTFT(duration time.Duration) {
	if ts == nil || duration <= 0 {
		return
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.timing.ttftTotal += duration
	ts.timing.ttftSamples++
}

// sealTurnUsage freezes elapsed time before usage is persisted or delivered.
// Session saves and post-turn compaction must not inflate the displayed turn.
func (ts *turnState) sealTurnUsage() {
	if ts == nil {
		return
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.timing.sealed {
		return
	}
	if !ts.startedAt.IsZero() {
		ts.timing.elapsed = max(0, time.Since(ts.startedAt))
	}
	ts.timing.sealed = true
}

// addModelCall adds one call to the per-model split of a turn, creating the
// model's entry on first use. A call without a model name is recorded under
// usage.UnknownModel, as the usage reports label it.
func addModelCall(split []providers.ModelUsage, model string, call *providers.UsageInfo) []providers.ModelUsage {
	model = strings.TrimSpace(model)
	if model == "" {
		model = usage.UnknownModel
	}
	for i := range split {
		if split[i].Model == model {
			split[i].Usage.AddCall(call)
			return split
		}
	}
	entry := providers.ModelUsage{Model: model}
	entry.Usage.AddCall(call)
	return append(split, entry)
}

// GetTurnUsage returns a copy of the aggregated usage for this turn. The
// per-model split is included only when the turn used more than one model.
func (ts *turnState) GetTurnUsage() *providers.UsageInfo {
	if ts == nil {
		return nil
	}
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	if ts.turnUsage == nil {
		return nil
	}
	usage := *ts.turnUsage
	usage.ByModel = nil
	usage.ToolDurationMS = ts.timing.toolDuration.Milliseconds()
	usage.ToolCalls = ts.timing.toolCalls
	if ts.timing.ttftSamples > 0 {
		usage.AverageTTFTMS = (ts.timing.ttftTotal / time.Duration(ts.timing.ttftSamples)).Milliseconds()
	}
	if ts.timing.sealed {
		usage.ElapsedMS = ts.timing.elapsed.Milliseconds()
	}
	if len(ts.turnUsage.ByModel) > 1 {
		usage.ByModel = append([]providers.ModelUsage(nil), ts.turnUsage.ByModel...)
	}
	return &usage
}

// =============================================================================
// Context helper functions for turnState
// =============================================================================

type turnStateKeyType struct{}

var turnStateKey = turnStateKeyType{}

func withTurnState(ctx context.Context, ts *turnState) context.Context {
	return context.WithValue(ctx, turnStateKey, ts)
}

func turnStateFromContext(ctx context.Context) *turnState {
	ts, _ := ctx.Value(turnStateKey).(*turnState)
	return ts
}

// repeatsToolFeedbackExplanation records explanation as the latest tool
// feedback explanation of this turn and reports whether it equals the previous
// one. Empty explanations are ignored.
func (ts *turnState) repeatsToolFeedbackExplanation(explanation string) bool {
	explanation = strings.TrimSpace(explanation)
	if explanation == "" {
		return false
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	repeated := explanation == ts.lastToolFeedbackExplanation
	ts.lastToolFeedbackExplanation = explanation
	return repeated
}

// markModelFailoverNotified records signature as a model failure already shown
// to the user in this turn and reports whether it is the first occurrence.
func (ts *turnState) markModelFailoverNotified(signature string) bool {
	signature = strings.TrimSpace(signature)
	if signature == "" {
		return false
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.modelFailoverNotified == nil {
		ts.modelFailoverNotified = make(map[string]struct{})
	}
	if _, ok := ts.modelFailoverNotified[signature]; ok {
		return false
	}
	ts.modelFailoverNotified[signature] = struct{}{}
	return true
}

// runBudgetMinCall is the shortest implicit model-call timeout under a run
// budget, so a nearly spent budget never starves the final answer.
const runBudgetMinCall = 60 * time.Second

// implicitCallTimeout caps a non-streaming model call at the run budget still
// left (at least runBudgetMinCall) so a hung call cannot eat the rest of it. It
// returns 0 (no cap) without a budget, in sub-turns, or when the model sets its
// own request_timeout: explicit admin timeouts are never touched.
func (ts *turnState) implicitCallTimeout(mc *config.ModelConfig) time.Duration {
	if ts.agent.RunBudget <= 0 || ts.parentTurnState != nil || (mc != nil && mc.RequestTimeout > 0) {
		return 0
	}
	return max(ts.agent.RunBudget-time.Since(ts.startedAt), runBudgetMinCall)
}
