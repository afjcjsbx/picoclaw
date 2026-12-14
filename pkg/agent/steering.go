package agent

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/sipeed/picoclaw/pkg/bus"
	runtimeevents "github.com/sipeed/picoclaw/pkg/events"
	"github.com/sipeed/picoclaw/pkg/logger"
	"github.com/sipeed/picoclaw/pkg/providers"
	"github.com/sipeed/picoclaw/pkg/session"
)

// SteeringMode controls how queued steering messages are dequeued.
type SteeringMode string

const (
	// SteeringOneAtATime dequeues only the first queued message per poll.
	SteeringOneAtATime SteeringMode = "one-at-a-time"
	// SteeringAll drains the entire queue in a single poll.
	SteeringAll SteeringMode = "all"
	// MaxQueueSize number of possible messages in the Steering Queue
	MaxQueueSize = 10
	// manualSteeringScope is the legacy fallback queue used when no active
	// turn/session scope is available.
	manualSteeringScope = "__manual__"
)

// parseSteeringMode normalizes a config string into a SteeringMode.
func parseSteeringMode(s string) SteeringMode {
	switch s {
	case "all":
		return SteeringAll
	default:
		return SteeringOneAtATime
	}
}

// steeringEntry is a queued steering message plus the sender identity that
// admitted it. The identity is carried through to continuation turns so a
// sender cannot escape the daily token budget by writing while a turn is
// already running.
type steeringEntry struct {
	message  providers.Message
	senderID string
}

// steeringQueue is a thread-safe queue of user messages that can be injected
// into a running agent loop to interrupt it between tool calls.
type steeringQueue struct {
	mu     sync.Mutex
	queues map[string][]steeringEntry
	// waiters holds one channel per scope that a blocking tool is watching. A
	// push closes and drops it, so an idle queue costs nothing.
	waiters map[string]chan struct{}
	mode    SteeringMode
}

func newSteeringQueue(mode SteeringMode) *steeringQueue {
	return &steeringQueue{
		queues:  make(map[string][]steeringEntry),
		waiters: make(map[string]chan struct{}),
		mode:    mode,
	}
}

// closedSignal is the shared channel handed out when a message is already queued.
var closedSignal = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

// readyScope returns a channel closed once the scope holds a queued message:
// closed already if it holds one now.
func (sq *steeringQueue) readyScope(scope string) <-chan struct{} {
	sq.mu.Lock()
	defer sq.mu.Unlock()

	scope = normalizeSteeringScope(scope)
	if len(sq.queues[scope]) > 0 {
		return closedSignal
	}
	ch := sq.waiters[scope]
	if ch == nil {
		ch = make(chan struct{})
		sq.waiters[scope] = ch
	}
	return ch
}

func normalizeSteeringScope(scope string) string {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return manualSteeringScope
	}
	return scope
}

// An authenticated workbench turn may consume only steering queued from the
// same class of ingress. Scope keys are in-memory only.
func steeringScopeForOrigin(sessionKey string, inbound *bus.InboundContext) string {
	if inbound.IsLocalWorkbench() {
		return "\x00workbench:" + sessionKey
	}
	return sessionKey
}

func (ts *turnState) steeringScope() string {
	return steeringScopeForOrigin(ts.sessionKey, ts.opts.Dispatch.InboundContext)
}

func (al *AgentLoop) dequeueInitialSteering(sessionKey string, inbound *bus.InboundContext) []providers.Message {
	msgs, _ := al.dequeueInitialSteeringWithSender(sessionKey, inbound)
	return msgs
}

// dequeueInitialSteeringWithSender also reports the sender identity to charge
// for the resulting continuation turn. A local workbench turn drains only its
// own scope; ordinary ingress keeps the legacy manual-scope fallback.
func (al *AgentLoop) dequeueInitialSteeringWithSender(
	sessionKey string,
	inbound *bus.InboundContext,
) ([]providers.Message, string) {
	if inbound.IsLocalWorkbench() {
		return al.dequeueSteeringMessagesForScopeWithSender(
			steeringScopeForOrigin(sessionKey, inbound),
		)
	}
	return al.dequeueSteeringMessagesForScopeWithFallbackSender(sessionKey)
}

// pushScope enqueues a steering message for the provided scope.
func (sq *steeringQueue) pushScope(scope string, msg providers.Message) error {
	return sq.pushScopeFrom(scope, msg, "")
}

// pushScopeFrom enqueues a steering message together with the sender identity
// that admitted it.
func (sq *steeringQueue) pushScopeFrom(scope string, msg providers.Message, senderID string) error {
	sq.mu.Lock()
	defer sq.mu.Unlock()

	scope = normalizeSteeringScope(scope)
	queue := sq.queues[scope]
	if len(queue) >= MaxQueueSize {
		return fmt.Errorf("steering queue is full")
	}
	sq.queues[scope] = append(queue, steeringEntry{message: msg, senderID: senderID})
	if ch, ok := sq.waiters[scope]; ok {
		close(ch)
		delete(sq.waiters, scope)
	}
	return nil
}

// requeueScopeFrom puts already-dequeued messages back at the front of the
// scope's queue, ahead of anything queued since, charging them to senderID if
// they run as a continuation. They were admitted once, so the size cap is not
// applied again.
func (sq *steeringQueue) requeueScopeFrom(scope string, msgs []providers.Message, senderID string) {
	sq.mu.Lock()
	defer sq.mu.Unlock()

	scope = normalizeSteeringScope(scope)
	existing := sq.queues[scope]
	entries := make([]steeringEntry, 0, len(msgs)+len(existing))
	for _, msg := range msgs {
		entries = append(entries, steeringEntry{message: msg, senderID: senderID})
	}
	entries = append(entries, existing...)
	sq.queues[scope] = entries
}

// dequeueScope removes and returns pending steering messages for the provided
// scope according to the configured mode.
func (sq *steeringQueue) dequeueScope(scope string) []providers.Message {
	msgs, _ := sq.dequeueScopeWithSender(scope)
	return msgs
}

// dequeueScopeWithSender drains a specific scope without the legacy fallback
// and reports the sender identity admitted with the batch.
func (sq *steeringQueue) dequeueScopeWithSender(scope string) ([]providers.Message, string) {
	sq.mu.Lock()
	defer sq.mu.Unlock()

	entries := sq.dequeueLocked(normalizeSteeringScope(scope))
	return steeringMessages(entries), steeringSender(entries)
}

// dequeueScopeWithFallbackSender drains the scoped queue first and falls back
// to the legacy manual scope for backwards compatibility. It also returns the
// sender identity to charge for the dequeued batch. When a batch mixes senders
// (a shared group chat), the most recently admitted sender is used.
func (sq *steeringQueue) dequeueScopeWithFallbackSender(scope string) ([]providers.Message, string) {
	sq.mu.Lock()
	defer sq.mu.Unlock()

	scope = strings.TrimSpace(scope)
	if scope != "" {
		if entries := sq.dequeueLocked(scope); len(entries) > 0 {
			return steeringMessages(entries), steeringSender(entries)
		}
	}

	entries := sq.dequeueLocked(manualSteeringScope)
	return steeringMessages(entries), steeringSender(entries)
}

func (sq *steeringQueue) dequeueLocked(scope string) []steeringEntry {
	queue := sq.queues[scope]
	if len(queue) == 0 {
		return nil
	}

	switch sq.mode {
	case SteeringAll:
		entries := append([]steeringEntry(nil), queue...)
		delete(sq.queues, scope)
		return entries
	default:
		entry := queue[0]
		queue[0] = steeringEntry{} // Clear reference for GC
		queue = queue[1:]
		if len(queue) == 0 {
			delete(sq.queues, scope)
		} else {
			sq.queues[scope] = queue
		}
		return []steeringEntry{entry}
	}
}

// steeringMessages extracts the provider messages from queue entries.
func steeringMessages(entries []steeringEntry) []providers.Message {
	if len(entries) == 0 {
		return nil
	}
	msgs := make([]providers.Message, len(entries))
	for i, entry := range entries {
		msgs[i] = entry.message
	}
	return msgs
}

// steeringSender returns the sender identity to charge for a dequeued batch.
// Later messages win so a sender cannot append a system message (empty
// identity) to escape the budget.
func steeringSender(entries []steeringEntry) string {
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].senderID != "" {
			return entries[i].senderID
		}
	}
	return ""
}

// lenScope returns the number of queued messages for a specific scope.
func (sq *steeringQueue) lenScope(scope string) int {
	sq.mu.Lock()
	defer sq.mu.Unlock()
	return len(sq.queues[normalizeSteeringScope(scope)])
}

func (sq *steeringQueue) clearScope(scope string) int {
	sq.mu.Lock()
	defer sq.mu.Unlock()

	scope = normalizeSteeringScope(scope)
	count := len(sq.queues[scope])
	if count > 0 {
		delete(sq.queues, scope)
	}
	return count
}

func (al *AgentLoop) enqueueSteeringMessage(scope, agentID string, msg providers.Message) error {
	return al.enqueueSteeringMessageFrom(scope, agentID, msg, "")
}

// enqueueSteeringMessageFrom enqueues a message together with the sender that
// will be charged if it runs as a continuation turn.
func (al *AgentLoop) enqueueSteeringMessageFrom(scope, agentID string, msg providers.Message, senderID string) error {
	if al.steering == nil {
		return fmt.Errorf("steering queue is not initialized")
	}

	msg = steeringPromptMessage(msg)
	if err := al.steering.pushScopeFrom(scope, msg, senderID); err != nil {
		logger.WarnCF("agent", "Failed to enqueue steering message", map[string]any{
			"error": err.Error(),
			"role":  msg.Role,
			"scope": normalizeSteeringScope(scope),
		})
		return err
	}

	queueDepth := al.steering.lenScope(scope)
	logger.DebugCF("agent", "Steering message enqueued", map[string]any{
		"role":        msg.Role,
		"content_len": len(msg.Content),
		"media_count": len(msg.Media),
		"queue_len":   queueDepth,
		"scope":       normalizeSteeringScope(scope),
	})

	meta := HookMeta{
		Source:    "Steer",
		TracePath: "turn.interrupt.received",
	}
	if ts := al.getAnyActiveTurnState(); ts != nil {
		meta = ts.eventMeta("Steer", "turn.interrupt.received")
	} else {
		if strings.TrimSpace(agentID) != "" {
			meta.AgentID = agentID
		}
		normalizedScope := normalizeSteeringScope(scope)
		if normalizedScope != manualSteeringScope {
			meta.SessionKey = normalizedScope
		}
		if meta.AgentID == "" {
			if registry := al.GetRegistry(); registry != nil {
				if agent := registry.GetDefaultAgent(); agent != nil {
					meta.AgentID = agent.ID
				}
			}
		}
	}

	al.emitEvent(
		runtimeevents.KindAgentInterruptReceived,
		meta,
		InterruptReceivedPayload{
			Kind:       InterruptKindSteering,
			Role:       msg.Role,
			ContentLen: len(msg.Content),
			QueueDepth: queueDepth,
		},
	)

	return nil
}

func (al *AgentLoop) dequeueSteeringMessagesForScope(scope string) []providers.Message {
	if al.steering == nil {
		return nil
	}
	return al.steering.dequeueScope(scope)
}

func (al *AgentLoop) dequeueSteeringMessagesForScopeWithSender(
	scope string,
) ([]providers.Message, string) {
	if al.steering == nil {
		return nil, ""
	}
	return al.steering.dequeueScopeWithSender(scope)
}

// dequeueSteeringMessagesForScopeWithFallbackSender drains the queue and also
// reports the sender to charge for the resulting continuation turn.
func (al *AgentLoop) dequeueSteeringMessagesForScopeWithFallbackSender(
	scope string,
) ([]providers.Message, string) {
	if al.steering == nil {
		return nil, ""
	}
	return al.steering.dequeueScopeWithFallbackSender(scope)
}

func (al *AgentLoop) requeueSteeringMessagesForScopeFrom(
	scope string,
	msgs []providers.Message,
	senderID string,
) {
	if al.steering == nil || len(msgs) == 0 {
		return
	}
	al.steering.requeueScopeFrom(scope, msgs, senderID)
}

func (al *AgentLoop) pendingSteeringCountForScope(scope string) int {
	if al.steering == nil {
		return 0
	}
	return al.steering.lenScope(scope)
}

func (al *AgentLoop) clearSteeringMessagesForScope(scope string) int {
	if al.steering == nil {
		return 0
	}
	return al.steering.clearScope(scope)
}

func (al *AgentLoop) continueWithSteeringMessages(
	ctx context.Context,
	agent *AgentInstance,
	target continuationTarget,
	scope *session.SessionScope,
	senderID string,
	steeringMsgs []providers.Message,
) (string, error) {
	dispatch := DispatchRequest{
		SessionKey:   target.SessionKey,
		SessionScope: session.CloneScope(scope),
	}
	if target.Inbound.IsLocalWorkbench() {
		dispatch.InboundContext = cloneInboundContext(target.Inbound)
		if senderID != "" {
			dispatch.InboundContext.SenderID = senderID
		}
	} else if target.Channel != "" || target.ChatID != "" || senderID != "" {
		dispatch.InboundContext = &bus.InboundContext{
			Channel:  target.Channel,
			ChatID:   target.ChatID,
			ChatType: inferChatTypeFromSessionScope(scope),
			SenderID: senderID,
		}
	}
	return al.runAgentLoop(ctx, agent, processOptions{
		Dispatch:                dispatch,
		DefaultResponse:         defaultResponse,
		EnableSummary:           true,
		SendResponse:            false,
		InitialSteeringMessages: steeringMsgs,
		SkipInitialSteeringPoll: true,
	})
}

func (al *AgentLoop) agentForSession(sessionKey string) *AgentInstance {
	registry := al.GetRegistry()
	if registry == nil {
		return nil
	}

	agentIDs := registry.ListAgentIDs()
	sort.Strings(agentIDs)
	for _, agentID := range agentIDs {
		agent, ok := registry.GetAgent(agentID)
		if !ok || agent == nil {
			continue
		}
		resolvedAgentID := session.ResolveAgentID(agent.Sessions, sessionKey)
		if resolvedAgentID == "" {
			continue
		}
		if scopedAgent, ok := registry.GetAgent(resolvedAgentID); ok {
			return scopedAgent
		}
	}

	return registry.GetDefaultAgent()
}

// Continue resumes an idle agent by dequeuing any pending steering messages
// and running them through the agent loop. This is used when the agent's last
// message was from the assistant (i.e., it has stopped processing) and the
// user has since enqueued steering messages.
//
// If no steering messages are pending, it returns an empty string.
func (al *AgentLoop) Continue(ctx context.Context, sessionKey, channel, chatID string) (string, error) {
	return al.continueSteering(ctx, continuationTarget{SessionKey: sessionKey, Channel: channel, ChatID: chatID})
}

func (al *AgentLoop) continueSteering(ctx context.Context, target continuationTarget) (string, error) {
	sessionKey := target.SessionKey
	// Claim the session with a unique placeholder to prevent a TOCTOU race where two
	// concurrent Continue calls for the same session both pass the active-turn
	// check and create parallel turns. The placeholder is replaced by the real
	// turnState inside continueWithSteeringMessages → runAgentLoop → registerActiveTurn.
	placeholder := &turnState{
		turnID: "pending-continue-" + sessionKey + "-" + fmt.Sprintf("%d", al.turnSeq.Add(1)),
		phase:  TurnPhaseSetup,
		opts:   processOptions{Dispatch: DispatchRequest{InboundContext: target.Inbound}},
	}
	if _, loaded := al.activeTurnStates.LoadOrStore(sessionKey, placeholder); loaded {
		if active := al.GetActiveTurnBySession(sessionKey); active != nil {
			return "", fmt.Errorf("turn %s is still active for session %q", active.TurnID, sessionKey)
		}
		// Another Continue just claimed the slot; let it handle the steering.
		return "", nil
	}

	if err := al.ensureHooksInitialized(ctx); err != nil {
		al.activeTurnStates.Delete(sessionKey)
		return "", err
	}
	if err := al.ensureMCPInitialized(ctx); err != nil {
		al.warnMCPInitFailure(err)
	}

	steeringMsgs, senderID := al.dequeueInitialSteeringWithSender(sessionKey, target.Inbound)
	if len(steeringMsgs) == 0 {
		al.activeTurnStates.Delete(sessionKey)
		return "", nil
	}

	agent := al.agentForSession(sessionKey)
	if agent == nil {
		al.activeTurnStates.Delete(sessionKey)
		return "", fmt.Errorf("no agent available for session %q", sessionKey)
	}

	var scope *session.SessionScope
	if metaStore, ok := agent.Sessions.(session.MetadataAwareSessionStore); ok {
		scope = metaStore.GetSessionScope(sessionKey)
	}

	// Continuation turns skip processMessage, so enforce the daily budgets here
	// with the sender admitted by the queue. Without this check a queued
	// message could spend tokens after the sender budget was exhausted.
	budgetInbound := &bus.InboundContext{
		Channel:  target.Channel,
		ChatID:   target.ChatID,
		SenderID: senderID,
	}
	if target.Inbound.IsLocalWorkbench() {
		budgetInbound = cloneInboundContext(target.Inbound)
		if senderID != "" {
			budgetInbound.SenderID = senderID
		}
	}
	if notice, exceeded := al.tokenBudgetBlockedNotice(
		sessionKey,
		target.Channel,
		senderID,
	); notice != "" {
		meta := HookMeta{
			AgentID:     agent.ID,
			SessionKey:  sessionKey,
			Source:      "token_budget",
			turnContext: newTurnContext(budgetInbound, nil, scope),
		}
		al.emitTokenBudgetExceeded(meta, exceeded)
		// The queue is drained as a batch; clear the remainder so the drain
		// loop does not retry the same blocked batch forever.
		if dropped := al.clearSteeringMessagesForScope(
			steeringScopeForOrigin(sessionKey, target.Inbound),
		); dropped > 0 {
			logger.WarnCF("agent", "Dropped steering messages after token budget block", map[string]any{
				"session_key": sessionKey,
				"dropped":     dropped,
			})
		}
		al.activeTurnStates.Delete(sessionKey)
		return notice, nil
	}

	if tool, ok := agent.Tools.Get("message"); ok {
		if resetter, ok := tool.(interface{ ResetSentInRound(sessionKey string) }); ok {
			resetter.ResetSentInRound(sessionKey)
		}
	}

	return al.continueWithSteeringMessages(ctx, agent, target, scope, senderID, steeringMsgs)
}

// ====================== Hard Abort ======================

// HardAbort immediately cancels the running agent loop for the given session,
// cascading the cancellation to all child SubTurns. This is a destructive operation
// that terminates execution without waiting for graceful cleanup.
//
// Use this when the user explicitly requests immediate termination (e.g., "stop now", "abort").
// For graceful interruption that allows the agent to finish the current tool and summarize,
// use enqueueSteeringMessage with a session scope instead.
func (al *AgentLoop) HardAbort(sessionKey string) error {
	tsInterface, ok := al.activeTurnStates.Load(sessionKey)
	if !ok {
		return fmt.Errorf("no active turn state found for session %s", sessionKey)
	}

	ts, ok := tsInterface.(*turnState)
	if !ok {
		return fmt.Errorf("invalid turn state type for session %s", sessionKey)
	}
	return abortTurn(sessionKey, ts)
}

func abortTurn(sessionKey string, ts *turnState) error {
	if strings.HasPrefix(ts.turnID, "pending-") {
		return fmt.Errorf("turn is still initializing for session %s", sessionKey)
	}

	logger.InfoCF("agent", "Hard abort triggered", map[string]any{
		"session_key":            sessionKey,
		"turn_id":                ts.turnID,
		"depth":                  ts.depth,
		"initial_history_length": ts.initialHistoryLen(),
	})

	// Cancel the active provider/tool turn contexts immediately so long-running
	// execution stops as soon as possible on the root turn.
	_ = ts.requestHardAbort()

	// IMPORTANT: Trigger cascading cancellation FIRST to stop all child SubTurns
	// from adding more messages to the session. This prevents race conditions
	// where rollback happens while children are still writing.
	// Use isHardAbort=true for hard abort to immediately cancel all children.
	ts.Finish(true)

	// Roll back session history to the state before the turn started.
	if ts.session != nil {
		// HardAbort has no context of its own; the rollback only touches the
		// local session store, so a background context is used.
		history, err := ts.session.GetHistory(context.Background(), sessionKey)
		if err != nil {
			return fmt.Errorf("hard abort: get history: %w", err)
		}
		if initialLen := ts.initialHistoryLen(); initialLen < len(history) {
			warnSessionStoreError(sessionKey, "set history",
				ts.session.SetHistory(context.Background(), sessionKey, history[:initialLen]))
		}
	}

	return nil
}
