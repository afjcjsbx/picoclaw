// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package agent

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/goal"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/session"
)

type goalRoute struct {
	Context    bus.InboundContext
	Channel    string
	ChatID     string
	SessionKey string
	AgentID    string
}

type goalTurnEvent struct {
	Workspace string
	Route     goalRoute
	UserText  string
	Response  string
	// Gen is the goal state the event was scheduled against.
	Gen goal.State
}

type goalEntry struct {
	running bool
	pending *goalTurnEvent
}

// goalRuntime serializes goal evaluation per session and owns pending
// continuation turns. Idle sessions have no entry and no goroutine.
type goalRuntime struct {
	al *AgentLoop

	mu       sync.Mutex
	entries  map[string]*goalEntry
	deferred map[string]bus.InboundMessage

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	closed bool
}

func newGoalRuntime(al *AgentLoop) *goalRuntime {
	ctx, cancel := context.WithCancel(context.Background())
	return &goalRuntime{
		al:       al,
		entries:  make(map[string]*goalEntry),
		deferred: make(map[string]bus.InboundMessage),
		ctx:      ctx,
		cancel:   cancel,
	}
}

func (rt *goalRuntime) Close() {
	rt.mu.Lock()
	if !rt.closed {
		rt.closed = true
		rt.cancel()
	}
	rt.mu.Unlock()
	rt.wg.Wait()
}

// lock takes rt.mu. It reports false, with the lock already released, once
// the runtime is closed.
func (rt *goalRuntime) lock() bool {
	rt.mu.Lock()
	if rt.closed {
		rt.mu.Unlock()
		return false
	}
	return true
}

// forgetLocked drops the deferred continuation and pending evaluation of key.
func (rt *goalRuntime) forgetLocked(key string) {
	delete(rt.deferred, key)
	if entry := rt.entries[key]; entry != nil {
		entry.pending = nil
	}
}

func canonicalGoalKey(agent *AgentInstance, sessionKey string) string {
	sessionKey = strings.TrimSpace(sessionKey)
	if agent != nil && sessionKey != "" {
		if ms, ok := agent.Sessions.(session.MetadataAwareSessionStore); ok {
			if resolved := strings.TrimSpace(ms.ResolveSessionKey(sessionKey)); resolved != "" {
				return resolved
			}
		}
	}
	return sessionKey
}

// goalStore returns the goal store of workspace and the goal settings. ok is
// false when /goal is disabled; the store is nil only without a config.
func (al *AgentLoop) goalStore(workspace string) (store *goal.FileStore, gc config.GoalConfig, ok bool) {
	cfg := al.GetConfig()
	if cfg == nil {
		return nil, gc, false
	}
	gc = cfg.Agents.Defaults.Goal
	return goal.NewFileStore(workspace, cfg.Session.DurableWritesEnabled()), gc, gc.GoalEnabled()
}

func (rt *goalRuntime) agentForID(agentID string) *AgentInstance {
	registry := rt.al.GetRegistry()
	if registry == nil {
		return nil
	}
	if strings.TrimSpace(agentID) != "" {
		if agent, ok := registry.GetAgent(agentID); ok && agent != nil {
			return agent
		}
	}
	return registry.GetDefaultAgent()
}

func (rt *goalRuntime) loadLocked(store *goal.FileStore, sessionKey string) *goal.State {
	st, err := store.Load(sessionKey)
	if err != nil {
		logger.WarnCF("goal", "Failed to load goal state", map[string]any{
			"session_key": sessionKey,
			"error":       err.Error(),
		})
		return nil
	}
	return st
}

func (al *AgentLoop) handleGoalCommand(
	ctx context.Context,
	agent *AgentInstance,
	opts *processOptions,
	arg string,
) (string, error) {
	if al.goals == nil || agent == nil || opts == nil {
		return "", fmt.Errorf("goals unavailable")
	}
	store, gc, ok := al.goalStore(agent.Workspace)
	if !ok {
		return "Goals are disabled in config.", nil
	}
	if strings.TrimSpace(agent.Workspace) == "" {
		return "", fmt.Errorf("agent workspace is not configured")
	}
	key := canonicalGoalKey(agent, opts.Dispatch.SessionKey)
	if key == "" {
		return "", fmt.Errorf("session key is required")
	}
	cmd, err := goal.ParseCommand(arg)
	if err != nil {
		return "", err
	}

	rt := al.goals
	if !rt.lock() {
		return "", fmt.Errorf("agent loop is closed")
	}
	defer rt.mu.Unlock()

	st := rt.loadLocked(store, key)
	now := time.Now()
	var (
		reply, kickoff string
		keepMedia      bool
		dirty          bool
	)
	switch cmd.Action {
	case goal.ActionStatus:
		reply = goal.StatusLine(st)
	case goal.ActionSet:
		round := 0
		if st != nil {
			round = st.Round
		}
		st = goal.NewState(cmd.Goal, now, gc.EffectiveMaxTurns(), round)
		kickoff, keepMedia, dirty = st.Goal, true, true
		reply = goal.SetNotice(st.Goal, st.MaxTurns)
	case goal.ActionPause:
		switch {
		case st == nil:
			reply = "No goal set."
		case st.Status == goal.StatusDone:
			reply = "Goal is already done."
		default:
			st.SetStatus(goal.StatusPaused, goal.PauseUser, "")
			st.UpdatedAt, dirty = now.Unix(), true
			reply = "⏸ Goal paused: " + st.Goal
		}
	case goal.ActionResume:
		switch {
		case st == nil:
			reply = "No goal to resume."
		case st.Status == goal.StatusDone:
			reply = "Goal is already done. Set a new one with /goal <text>."
		default:
			st.Resume(cmd.MaxTurns)
			st.UpdatedAt, dirty = now.Unix(), true
			kickoff = goal.ContinuationPrompt(st.Goal)
			reply = fmt.Sprintf("▶ Goal resumed: %s\n%d more turns before it pauses again.", st.Goal, st.MaxTurns)
		}
	case goal.ActionClear:
		if err := store.Delete(key); err != nil {
			return "", fmt.Errorf("clear goal: %w", err)
		}
		reply = "No active goal."
		if st != nil {
			reply = "✓ Goal cleared."
		}
	}
	if dirty {
		if err := store.Save(key, st); err != nil {
			return "", fmt.Errorf("save goal: %w", err)
		}
	}
	if cmd.Action != goal.ActionStatus {
		rt.forgetLocked(key)
	}

	opts.goalKickoff, opts.goalKickoffKeepMedia = kickoff, keepMedia
	return goal.AppendIgnoredNote(reply, cmd.Ignored), nil
}

// afterGoalTurn runs after a root turn: it pauses the goal when the turn was
// stopped, otherwise it schedules the judge for an active goal.
func (al *AgentLoop) afterGoalTurn(outcome agentTurnOutcome, finalResponse string) {
	rt := al.goals
	if rt == nil || !outcome.ranLLM {
		return
	}
	if outcome.status == TurnEndStatusAborted {
		rt.abortTurn(outcome.agentID, outcome.workspace, outcome.sessionKey)
		return
	}
	if outcome.status != TurnEndStatusCompleted || strings.TrimSpace(finalResponse) == "" {
		return
	}
	agent := rt.agentForID(outcome.agentID)
	if agent == nil {
		return
	}
	workspace := cmp.Or(outcome.workspace, agent.Workspace)
	key := canonicalGoalKey(agent, outcome.sessionKey)
	store, _, ok := al.goalStore(workspace)
	if !ok || workspace == "" || key == "" || !store.Has(key) {
		return
	}

	if !rt.lock() {
		return
	}
	st := rt.loadLocked(store, key)
	if st == nil || (!st.IsActive() && !st.AwaitingBlockerCheck()) {
		rt.mu.Unlock()
		return
	}
	ev := goalTurnEvent{
		Workspace: workspace,
		Route: goalRoute{
			Context:    outcome.routeContext,
			Channel:    outcome.channel,
			ChatID:     outcome.chatID,
			SessionKey: key,
			AgentID:    agent.ID,
		},
		UserText: outcome.userMessage,
		Response: finalResponse,
		Gen:      *st,
	}
	entry := rt.entries[key]
	if entry == nil {
		entry = &goalEntry{}
		rt.entries[key] = entry
	}
	if entry.running {
		entry.pending = &ev
		rt.mu.Unlock()
		return
	}
	entry.running = true
	rt.wg.Add(1)
	rt.mu.Unlock()

	go rt.runEntry(key, entry, ev)
}

func (rt *goalRuntime) runEntry(key string, entry *goalEntry, ev goalTurnEvent) {
	defer rt.wg.Done()
	for {
		rt.evaluateOne(ev)

		rt.mu.Lock()
		next := entry.pending
		entry.pending = nil
		if next == nil {
			delete(rt.entries, key)
		}
		rt.mu.Unlock()
		if next == nil {
			return
		}
		ev = *next
	}
}

func (rt *goalRuntime) evaluateOne(ev goalTurnEvent) {
	al := rt.al
	key := ev.Route.SessionKey
	store, gc, ok := al.goalStore(ev.Workspace)
	if !ok || !rt.lock() {
		return
	}
	st := rt.loadLocked(store, key)
	if st == nil || !st.SameGeneration(&ev.Gen) {
		rt.mu.Unlock()
		return
	}
	// The blocker-check budget can run out while this event waits its turn.
	awaiting := st.AwaitingBlockerCheck()
	if !awaiting && !st.IsActive() {
		rt.mu.Unlock()
		return
	}
	goalText, blocker := st.Goal, st.PauseReason
	rt.mu.Unlock()

	provider, model := goalJudgeTarget(rt.agentForID(ev.Route.AgentID))
	var jr goal.JudgeResult
	if awaiting {
		jr = goal.Judge(rt.ctx, provider, model,
			goal.BlockerGoal(goalText, blocker), goal.BlockerEvidence(ev.UserText, ev.Response))
	} else {
		jr = goal.Judge(rt.ctx, provider, model, goalText, ev.Response)
	}
	if rt.ctx.Err() != nil || !rt.lock() {
		return
	}
	cur := rt.loadLocked(store, key)
	if cur == nil || !cur.SameGeneration(&ev.Gen) {
		rt.mu.Unlock()
		return
	}

	notice, next := cur.Apply(jr, time.Now().Unix(), awaiting, gc.NotifyContinuations)
	if entry := rt.entries[key]; entry != nil && entry.pending != nil {
		// A newer turn already finished: its own evaluation decides what runs next.
		if next {
			notice = ""
		}
		next = false
	}
	if cur.Status != goal.StatusActive || cur.PauseKind != "" {
		delete(rt.deferred, key)
	}
	if err := store.Save(key, cur); err != nil {
		rt.mu.Unlock()
		logger.WarnCF("goal", "Failed to save goal state", map[string]any{
			"session_key": key,
			"error":       err.Error(),
		})
		return
	}
	round, prompt := cur.Round, ""
	if next {
		prompt = goal.ContinuationPrompt(cur.Goal)
	}
	rt.mu.Unlock()

	al.publishGoalText(context.Background(), ev.Route, notice, true)
	if next {
		rt.publishContinuation(ev.Route, prompt, round)
	}
}

func (rt *goalRuntime) publishContinuation(r goalRoute, prompt string, round int) {
	in := r.Context
	in.Channel = cmp.Or(in.Channel, r.Channel)
	in.ChatID = cmp.Or(in.ChatID, r.ChatID)
	// A continuation is not a reply to the message that set the goal.
	in.MessageID, in.ReplyToMessageID, in.ReplyToSenderID = "", "", ""
	in.ReplyHandles, in.Mentioned, in.Raw = nil, false, nil
	rt.al.publishGoalInbound(bus.InboundMessage{
		Context:          in,
		SessionKey:       r.SessionKey,
		AgentID:          r.AgentID,
		Content:          prompt,
		Channel:          in.Channel,
		ChatID:           in.ChatID,
		SenderID:         in.SenderID,
		GoalContinuation: true,
		GoalRound:        round,
	})
}

func (al *AgentLoop) publishGoalInbound(msg bus.InboundMessage) {
	if al.bus == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := al.bus.PublishInbound(ctx, msg); err != nil {
		logger.WarnCF("goal", "Failed to enqueue goal continuation", map[string]any{
			"session_key": msg.SessionKey,
			"error":       err.Error(),
		})
	}
}

// publishGoalText sends text to the chat of r. A standalone notice drops the
// reply context so it is not threaded under the message that set the goal.
func (al *AgentLoop) publishGoalText(ctx context.Context, r goalRoute, text string, standalone bool) {
	if al.bus == nil || strings.TrimSpace(text) == "" {
		return
	}
	out := outboundContextFromInbound(&r.Context, r.Channel, r.ChatID, "")
	if standalone {
		out.MessageID, out.ReplyToMessageID, out.ReplyToSenderID = "", "", ""
		out.ReplyHandles, out.Mentioned = nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := al.bus.PublishOutbound(ctx, bus.OutboundMessage{
		Channel:    r.Channel,
		ChatID:     r.ChatID,
		Context:    out,
		AgentID:    r.AgentID,
		SessionKey: r.SessionKey,
		Content:    text,
	}); err != nil {
		logger.WarnCF("goal", "Failed to publish goal message", map[string]any{
			"session_key": r.SessionKey,
			"error":       err.Error(),
		})
	}
}

func (rt *goalRuntime) deferContinuation(sessionKey string, msg bus.InboundMessage) {
	if rt.lock() {
		rt.deferred[sessionKey] = msg
		rt.mu.Unlock()
	}
}

func (rt *goalRuntime) clearDeferred(sessionKey string) {
	rt.mu.Lock()
	delete(rt.deferred, sessionKey)
	rt.mu.Unlock()
}

func (rt *goalRuntime) flushDeferred(sessionKey string) {
	if !rt.lock() {
		return
	}
	msg, ok := rt.deferred[sessionKey]
	delete(rt.deferred, sessionKey)
	rt.mu.Unlock()
	if ok {
		rt.al.publishGoalInbound(msg)
	}
}

func (rt *goalRuntime) abortTurn(agentID, workspace, sessionKey string) {
	agent := rt.agentForID(agentID)
	if workspace == "" && agent != nil {
		workspace = agent.Workspace
	}
	store, _, ok := rt.al.goalStore(workspace)
	key := canonicalGoalKey(agent, sessionKey)
	if !ok || workspace == "" || key == "" || !rt.lock() {
		return
	}
	defer rt.mu.Unlock()

	st := rt.loadLocked(store, key)
	if !st.IsActive() {
		return
	}
	st.SetStatus(goal.StatusPaused, goal.PauseStopped, "")
	st.UpdatedAt = time.Now().Unix()
	if err := store.Save(key, st); err != nil {
		logger.WarnCF("goal", "Failed to pause goal after stop", map[string]any{
			"session_key": key,
			"error":       err.Error(),
		})
		return
	}
	rt.forgetLocked(key)
}

// clearGoalForSession drops the goal of a session even when /goal is disabled,
// so a cleared history never revives a stale goal.
func (al *AgentLoop) clearGoalForSession(agent *AgentInstance, sessionKey string) {
	if al.goals == nil || agent == nil {
		return
	}
	key := canonicalGoalKey(agent, sessionKey)
	store, _, _ := al.goalStore(agent.Workspace)
	if key == "" || !al.goals.lock() {
		return
	}
	defer al.goals.mu.Unlock()
	al.goals.forgetLocked(key)
	if err := store.Delete(key); err != nil {
		logger.WarnCF("goal", "Failed to clear goal on /clear", map[string]any{
			"session_key": key,
			"error":       err.Error(),
		})
	}
}

func (al *AgentLoop) goalContinuationValid(msg bus.InboundMessage) bool {
	if al.goals == nil || !msg.GoalContinuation {
		return true
	}
	agent := al.goals.agentForID(msg.AgentID)
	if agent == nil {
		agent = al.agentForSession(msg.SessionKey)
	}
	if agent == nil {
		return false
	}
	store, _, ok := al.goalStore(agent.Workspace)
	key := canonicalGoalKey(agent, msg.SessionKey)
	if !ok || key == "" || !al.goals.lock() {
		return false
	}
	defer al.goals.mu.Unlock()
	st := al.goals.loadLocked(store, key)
	return st.IsActive() && (msg.GoalRound == 0 || st.Round == msg.GoalRound)
}

func goalJudgeTarget(agent *AgentInstance) (providers.LLMProvider, string) {
	if agent == nil {
		return nil, ""
	}
	if len(agent.GoalJudgeCandidates) > 0 {
		candidate := agent.GoalJudgeCandidates[0]
		provider, err := providerForFallbackCandidate(agent, agent.Provider, agent.Candidates, candidate)
		if err == nil && provider != nil {
			return provider, candidate.Model
		}
		logger.WarnCF("agent", "auxiliary goal_judge model unavailable; using the agent's own model", map[string]any{
			"agent_id": agent.ID,
			"model":    candidate.Model,
			"error":    fmt.Sprint(err),
		})
	}
	return agent.Provider, resolvedCandidateModel(agent.Candidates, agent.Model)
}
