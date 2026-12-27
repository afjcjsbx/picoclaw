// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"container/list"
	"context"
	"fmt"
	"strings"
	"time"

	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
)

// maxTrackedHookSessions bounds the in-memory session lifecycle map. Evicting
// the least recently used entry only means a later turn may emit session_start
// again.
const (
	maxTrackedHookSessions = 4096
	// sessionShutdownHookBudget bounds the total time Close spends emitting
	// session_end/shutdown across all tracked sessions.
	sessionShutdownHookBudget = 5 * time.Second
)

type activeSessionHookState struct {
	agentID    string
	sessionKey string
	context    *TurnContext
	orderElem  *list.Element
}

type compactionHookRun struct {
	meta          HookMeta
	tokensBefore  int
	observeTokens bool
}

func sessionHookKey(agentID, sessionKey string) string {
	return agentID + "\x00" + sessionKey
}

// startSessionHooks fires session_start once when a session is first activated
// in this runtime. Later turns of the same session update the stored turn
// context without re-running the hook.
func (al *AgentLoop) startSessionHooks(
	ctx context.Context,
	agent *AgentInstance,
	sessionKey string,
	scope turnEventScope,
) error {
	if al == nil || agent == nil || sessionKey == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !al.hasSessionLifecycleConsumers() {
		return nil
	}

	key := sessionHookKey(agent.ID, sessionKey)
	al.sessionHooksMu.Lock()
	if al.activeSessionHooks == nil {
		al.activeSessionHooks = make(map[string]*activeSessionHookState)
	}
	if al.sessionHookOrder == nil {
		al.sessionHookOrder = list.New()
	}
	if state, exists := al.activeSessionHooks[key]; exists {
		state.context = scope.context
		al.touchSessionHookLocked(state)
		al.sessionHooksMu.Unlock()
		return nil
	}
	if len(al.activeSessionHooks) >= maxTrackedHookSessions {
		al.evictOldestSessionHookLocked()
	}
	state := &activeSessionHookState{
		agentID:    agent.ID,
		sessionKey: sessionKey,
		context:    scope.context,
	}
	al.activeSessionHooks[key] = state
	al.touchSessionHookLocked(state)
	al.sessionHooksMu.Unlock()

	reason := SessionStartReasonNew
	if agent.Sessions != nil {
		if history, err := agent.Sessions.GetHistory(ctx, sessionKey); err == nil && len(history) > 0 {
			reason = SessionStartReasonResume
		} else if summary, err := agent.Sessions.GetSummary(ctx, sessionKey); err == nil &&
			strings.TrimSpace(summary) != "" {
			reason = SessionStartReasonResume
		}
	}

	meta := scope.meta(0, "session_start", "session.start")
	if al.hooks == nil {
		al.emitEvent(runtimeevents.KindAgentSessionStart, meta, SessionStartPayload{Reason: reason})
		return nil
	}

	req := &SessionHookRequest{
		Meta:       meta,
		Context:    cloneTurnContext(meta.turnContext),
		SessionKey: sessionKey,
		Reason:     reason,
	}
	decision := al.hooks.SessionStart(ctx, req)
	switch decision.normalizedAction() {
	case HookActionAbortTurn, HookActionHardAbort:
		al.sessionHooksMu.Lock()
		if al.activeSessionHooks[key] == state {
			al.forgetSessionHookStateLocked(key)
		}
		al.sessionHooksMu.Unlock()
		reasonText := decision.Reason
		if reasonText == "" {
			reasonText = string(decision.Action)
		}
		return fmt.Errorf("session_start hook aborted session: %s", reasonText)
	}
	al.emitEvent(runtimeevents.KindAgentSessionStart, meta, SessionStartPayload{Reason: reason})
	return nil
}

func (al *AgentLoop) touchSessionHookLocked(state *activeSessionHookState) {
	if state == nil {
		return
	}
	if al.sessionHookOrder == nil {
		al.sessionHookOrder = list.New()
	}
	if state.orderElem == nil {
		state.orderElem = al.sessionHookOrder.PushBack(sessionHookKey(state.agentID, state.sessionKey))
		return
	}
	al.sessionHookOrder.MoveToBack(state.orderElem)
}

func (al *AgentLoop) evictOldestSessionHookLocked() {
	if al == nil || al.sessionHookOrder == nil {
		return
	}
	front := al.sessionHookOrder.Front()
	if front == nil {
		return
	}
	key, _ := front.Value.(string)
	al.sessionHookOrder.Remove(front)
	state := al.activeSessionHooks[key]
	if state != nil {
		state.orderElem = nil
	}
	delete(al.activeSessionHooks, key)
}

func (al *AgentLoop) forgetSessionHookStateLocked(key string) {
	state := al.activeSessionHooks[key]
	if state == nil {
		return
	}
	if state.orderElem != nil && al.sessionHookOrder != nil {
		al.sessionHookOrder.Remove(state.orderElem)
		state.orderElem = nil
	}
	delete(al.activeSessionHooks, key)
}

// endSessionHooks fires session_end for one active session without forgetting
// its tracking state. Callers that actually end the session (for example a
// successful /clear) call forgetSessionHookState afterwards, so a failed clear
// leaves the session active without a rollback path.
func (al *AgentLoop) endSessionHooks(
	ctx context.Context,
	agentID, sessionKey, reason string,
	turnCtx *TurnContext,
) bool {
	if al == nil || sessionKey == "" {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}

	key := sessionHookKey(agentID, sessionKey)
	al.sessionHooksMu.Lock()
	state := al.activeSessionHooks[key]
	if state == nil {
		al.sessionHooksMu.Unlock()
		return false
	}
	if agentID == "" {
		agentID = state.agentID
	}
	if turnCtx == nil {
		turnCtx = state.context
	}
	al.sessionHooksMu.Unlock()

	al.runSessionEndHooks(ctx, agentID, sessionKey, reason, turnCtx)
	return true
}

// forgetSessionHookState removes active-session tracking after the session has
// actually ended.
func (al *AgentLoop) forgetSessionHookState(agentID, sessionKey string) {
	if al == nil || sessionKey == "" {
		return
	}
	al.sessionHooksMu.Lock()
	al.forgetSessionHookStateLocked(sessionHookKey(agentID, sessionKey))
	al.sessionHooksMu.Unlock()
}

func (al *AgentLoop) runSessionEndHooks(
	ctx context.Context,
	agentID, sessionKey, reason string,
	turnCtx *TurnContext,
) {
	if ctx == nil {
		ctx = context.Background()
	}
	scope := al.newTurnEventScope(agentID, sessionKey, turnCtx)
	meta := scope.meta(0, "session_end", "session.end")
	al.emitEvent(runtimeevents.KindAgentSessionEnd, meta, SessionEndPayload{Reason: reason})
	if al.hooks == nil || ctx.Err() != nil {
		return
	}
	req := &SessionHookRequest{
		Meta:       meta,
		Context:    cloneTurnContext(turnCtx),
		SessionKey: sessionKey,
		Reason:     reason,
	}
	al.hooks.SessionEnd(ctx, req)
}

// endAllSessionHooks emits session_end/shutdown for every session still active
// in this runtime. It runs before HookManager.Close so process hooks can reply.
func (al *AgentLoop) endAllSessionHooks() {
	if al == nil {
		return
	}
	if !al.hasSessionLifecycleConsumers() {
		al.sessionHooksMu.Lock()
		al.activeSessionHooks = make(map[string]*activeSessionHookState)
		al.sessionHookOrder = list.New()
		al.sessionHooksMu.Unlock()
		return
	}
	al.sessionHooksMu.Lock()
	states := make([]*activeSessionHookState, 0, len(al.activeSessionHooks))
	for _, state := range al.activeSessionHooks {
		states = append(states, state)
	}
	al.activeSessionHooks = make(map[string]*activeSessionHookState)
	al.sessionHookOrder = list.New()
	al.sessionHooksMu.Unlock()
	if len(states) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), sessionShutdownHookBudget)
	defer cancel()
	for _, state := range states {
		al.runSessionEndHooks(
			ctx,
			state.agentID,
			state.sessionKey,
			SessionEndReasonShutdown,
			state.context,
		)
	}
}

func (al *AgentLoop) compactionHookMeta(ctx context.Context, sessionKey string) HookMeta {
	if ctx == nil {
		ctx = context.Background()
	}
	if ts := turnStateFromContext(ctx); ts != nil && ts.sessionKey == sessionKey {
		return ts.eventMeta("compact", "compact")
	}
	if ts := al.getActiveTurnState(sessionKey); ts != nil {
		return ts.eventMeta("compact", "compact")
	}
	agentID := al.eventAgentIDForSession(ctx, sessionKey)
	return al.newTurnEventScope(agentID, sessionKey, nil).meta(0, "compact", "compact")
}

func compactHookRequestFromCompact(req *CompactRequest, meta HookMeta) *CompactHookRequest {
	if req == nil {
		return nil
	}
	budget := req.Budget
	activeTurnMessages := req.ActiveTurnMessages
	instructions := req.Instructions
	force := req.Force
	out := &CompactHookRequest{
		Meta:               meta,
		Context:            cloneTurnContext(meta.turnContext),
		SessionKey:         req.SessionKey,
		Reason:             req.Reason,
		Budget:             &budget,
		ActiveTurnMessages: &activeTurnMessages,
		Instructions:       &instructions,
		Force:              &force,
	}
	if req.Protection != nil {
		protection := *req.Protection
		out.Protection = &protection
	}
	return out
}

func applyCompactHookPatch(dst *CompactRequest, patch *CompactHookRequest) {
	if dst == nil || patch == nil {
		return
	}
	if patch.Budget != nil {
		dst.Budget = *patch.Budget
	}
	if patch.ActiveTurnMessages != nil {
		dst.ActiveTurnMessages = *patch.ActiveTurnMessages
	}
	if patch.Instructions != nil {
		dst.Instructions = *patch.Instructions
	}
	if patch.Force != nil {
		dst.Force = *patch.Force
	}
	if patch.Protection != nil {
		protection := *patch.Protection
		dst.Protection = &protection
	}
}

// beginCompactionHooks emits the before-compaction event and runs
// before_compact interceptors. The returned request reflects any hook
// modifications and must be passed to finishCompactionHooks after a successful
// compaction.
func (al *AgentLoop) beginCompactionHooks(
	ctx context.Context,
	req *CompactRequest,
) (*CompactRequest, *compactionHookRun, error) {
	if req == nil {
		return nil, nil, nil
	}
	run := &compactionHookRun{}
	if al == nil {
		return req, run, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	meta := al.compactionHookMeta(ctx, req.SessionKey)
	meta.Source = "before_compact"
	meta.TracePath = "compact.before"
	run.meta = meta
	run.observeTokens = al.hasCompactionHookObservers()
	if req.Outcome != nil && req.Outcome.TokensBefore > 0 {
		// /compact computes the pre-compaction count before calling Compact.
		run.tokensBefore = req.Outcome.TokensBefore
	} else if run.observeTokens {
		run.tokensBefore = al.compactionHookHistoryTokens(req.SessionKey)
		if req.Outcome != nil && run.tokensBefore > 0 {
			req.Outcome.TokensBefore = run.tokensBefore
		}
	}
	al.emitEvent(runtimeevents.KindAgentCompactBefore, meta, CompactBeforePayload{
		Reason:             req.Reason,
		Budget:             req.Budget,
		ActiveTurnMessages: req.ActiveTurnMessages,
		Instructions:       req.Instructions,
	})

	if al.hooks != nil {
		nextReq, decision := al.hooks.BeforeCompact(ctx, req, meta)
		if nextReq != nil {
			req = nextReq
		}
		switch decision.normalizedAction() {
		case HookActionAbortTurn, HookActionHardAbort:
			reason := decision.Reason
			if reason == "" {
				reason = string(decision.Action)
			}
			return nil, run, fmt.Errorf("%w: %s", ErrCompactionAborted, reason)
		}
	}
	return req, run, nil
}

// finishCompactionHooks emits the after-compaction event and runs after_compact
// interceptors for a compaction that actually completed.
func (al *AgentLoop) finishCompactionHooks(
	ctx context.Context,
	req *CompactRequest,
	run *compactionHookRun,
) {
	if al == nil || run == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}

	if req == nil {
		return
	}
	meta := run.meta
	meta.Source = "after_compact"
	meta.TracePath = "compact.after"

	// Fill the response outcome without mutating req.Outcome: the /compact
	// adapter fills TokensBefore and TokensAfter after Compact returns. Only
	// pay for a post-compaction measurement when a hook or event observer can
	// consume it.
	tokensAfter := 0
	if run.observeTokens || al.hasCompactionHookObservers() {
		tokensAfter = al.compactionHookHistoryTokens(req.SessionKey)
	}

	resp := &CompactHookResponse{
		Meta:       meta,
		Context:    cloneTurnContext(meta.turnContext),
		SessionKey: req.SessionKey,
		Reason:     req.Reason,
	}
	if req.Outcome != nil {
		outcome := *req.Outcome
		if outcome.TokensBefore == 0 && run.tokensBefore > 0 {
			outcome.TokensBefore = run.tokensBefore
		}
		if tokensAfter > 0 {
			outcome.TokensAfter = tokensAfter
		}
		resp.Outcome = &outcome
	}
	outcome := resp.Outcome
	if al.hooks != nil {
		if next := al.hooks.AfterCompact(ctx, resp); next != nil {
			outcome = next
		}
	}

	payload := CompactAfterPayload{
		Reason:       req.Reason,
		Compacted:    true,
		TokensBefore: run.tokensBefore,
		TokensAfter:  tokensAfter,
	}
	if outcome != nil {
		payload.Compacted = outcome.Compacted
		if outcome.TokensBefore > 0 {
			payload.TokensBefore = outcome.TokensBefore
		}
		if outcome.TokensAfter > 0 {
			payload.TokensAfter = outcome.TokensAfter
		}
		payload.LeafSummaries = outcome.LeafSummaries
		payload.CondensedSummaries = outcome.CondensedSummaries
	}
	al.emitEvent(runtimeevents.KindAgentCompactAfter, meta, payload)
}

// hasSessionLifecycleConsumers reports whether session_start/session_end hooks
// or runtime event observers need active-session tracking.
func (al *AgentLoop) hasSessionLifecycleConsumers() bool {
	if al == nil {
		return false
	}
	if al.hooks != nil {
		for _, reg := range al.hooks.snapshotHooks() {
			if _, ok := reg.Hook.(SessionInterceptor); ok {
				return true
			}
			if observer, ok := reg.Hook.(RuntimeEventObserver); ok {
				if scoped, ok := observer.(interface{ observesRuntimeKinds(kinds ...string) bool }); ok &&
					!scoped.observesRuntimeKinds(
						runtimeevents.KindAgentSessionStart.String(),
						runtimeevents.KindAgentSessionEnd.String(),
					) {
					continue
				}
				return true
			}
		}
	}
	return al.hasRuntimeEventObservers(
		runtimeevents.KindAgentSessionStart,
		runtimeevents.KindAgentSessionEnd,
	)
}

// hasCompactionHookObservers reports whether any configured hook can consume
// compaction hook data or runtime events.
func (al *AgentLoop) hasCompactionHookObservers() bool {
	if al == nil {
		return false
	}
	if al.hooks != nil {
		for _, reg := range al.hooks.snapshotHooks() {
			if _, ok := reg.Hook.(CompactInterceptor); ok {
				return true
			}
			if observer, ok := reg.Hook.(RuntimeEventObserver); ok {
				if scoped, ok := observer.(interface{ observesRuntimeKinds(kinds ...string) bool }); ok &&
					!scoped.observesRuntimeKinds(
						runtimeevents.KindAgentCompactBefore.String(),
						runtimeevents.KindAgentCompactAfter.String(),
					) {
					continue
				}
				return true
			}
		}
	}
	return al.hasRuntimeEventObservers(
		runtimeevents.KindAgentCompactBefore,
		runtimeevents.KindAgentCompactAfter,
	)
}

func (al *AgentLoop) hasRuntimeEventObservers(kinds ...runtimeevents.Kind) bool {
	if al == nil || al.runtimeEvents == nil {
		return false
	}
	if matcher, ok := al.runtimeEvents.(interface {
		HasMatchingSubscribers(evt runtimeevents.Event, ignoreNames ...string) bool
	}); ok {
		for _, kind := range kinds {
			evt := runtimeevents.Event{
				Kind:   kind,
				Source: runtimeevents.Source{Component: "agent"},
			}
			if matcher.HasMatchingSubscribers(evt, hookManagerObserverName) {
				return true
			}
		}
		return false
	}
	for _, sub := range al.runtimeEvents.Stats().SubscriberStats {
		if sub.Name != hookManagerObserverName {
			return true
		}
	}
	return false
}

// compactionHookHistoryTokens returns the assembled history token count for a
// session. It is best effort: an unavailable agent or context manager yields 0.
func (al *AgentLoop) compactionHookHistoryTokens(sessionKey string) int {
	if al == nil || sessionKey == "" {
		return 0
	}
	agent := al.agentForSession(sessionKey)
	if agent == nil {
		return 0
	}
	usage, _ := al.currentContextUsage(agent, sessionKey)
	if usage == nil {
		return 0
	}
	return usage.HistoryTokens
}
