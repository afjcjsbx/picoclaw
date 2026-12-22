// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package agent

import (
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
	AgentID    string
	Workspace  string
	SessionKey string
	Route      goalRoute
	UserText   string
	Response   string

	GoalCreatedAt int64
	GoalRound     int
	GoalStatus    string
	GoalPauseKind string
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
	if rt == nil {
		return
	}
	rt.mu.Lock()
	if !rt.closed {
		rt.closed = true
		rt.cancel()
	}
	rt.mu.Unlock()
	rt.wg.Wait()
}

func canonicalGoalKey(agent *AgentInstance, sessionKey string) string {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return ""
	}
	if agent != nil {
		if ms, ok := agent.Sessions.(session.MetadataAwareSessionStore); ok {
			if resolved := strings.TrimSpace(ms.ResolveSessionKey(sessionKey)); resolved != "" {
				return resolved
			}
		}
	}
	return sessionKey
}

func goalFileStore(workspace string, cfg *config.Config) *goal.FileStore {
	durable := true
	if cfg != nil {
		durable = cfg.Session.DurableWritesEnabled()
	}
	return goal.NewFileStore(workspace, durable)
}

func (rt *goalRuntime) agentForID(agentID string) *AgentInstance {
	if rt == nil || rt.al == nil {
		return nil
	}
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

func (rt *goalRuntime) loadStateLocked(store *goal.FileStore, sessionKey string) *goal.State {
	if store == nil || sessionKey == "" {
		return nil
	}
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
	if al == nil || al.goals == nil || agent == nil || opts == nil {
		return "", fmt.Errorf("goals unavailable")
	}
	cfg := al.GetConfig()
	gc := config.GoalConfig{}
	if cfg != nil {
		gc = cfg.Agents.Defaults.Goal
	}
	if !gc.GoalEnabled() {
		return "Goals are disabled in config.", nil
	}
	if strings.TrimSpace(agent.Workspace) == "" {
		return "", fmt.Errorf("agent workspace is not configured")
	}
	key := canonicalGoalKey(agent, opts.Dispatch.SessionKey)
	if key == "" {
		return "", fmt.Errorf("session key is required")
	}
	cmd, err := goal.ParseCommand(arg, gc.EffectiveMaxGoalChars())
	if err != nil {
		return "", err
	}

	store := goalFileStore(agent.Workspace, cfg)
	rt := al.goals
	now := time.Now()

	rt.mu.Lock()
	if rt.closed {
		rt.mu.Unlock()
		return "", fmt.Errorf("agent loop is closed")
	}
	st := rt.loadStateLocked(store, key)

	var (
		reply     string
		kickoff   string
		keepMedia bool
	)
	switch cmd.Action {
	case goal.ActionStatus:
		reply = goal.StatusLine(st)
	case goal.ActionSet:
		prevRound := 0
		if st != nil {
			prevRound = st.Round
		}
		st = goal.NewState(cmd.Goal, now, gc.EffectiveMaxTurns(), prevRound)
		if err := store.Save(key, st); err != nil {
			rt.mu.Unlock()
			return "", fmt.Errorf("save goal: %w", err)
		}
		kickoff = st.Goal
		keepMedia = true
		reply = goal.SetNotice(st.Goal, st.MaxTurns)
	case goal.ActionPause:
		if st == nil {
			reply = "No goal set."
			break
		}
		if st.Status == goal.StatusDone {
			reply = "Goal is already done."
			break
		}
		st.Status = goal.StatusPaused
		st.PauseKind = goal.PauseUser
		st.PauseReason = ""
		st.BlockerChecks = 0
		st.UpdatedAt = now.Unix()
		if err := store.Save(key, st); err != nil {
			rt.mu.Unlock()
			return "", fmt.Errorf("save goal: %w", err)
		}
		reply = fmt.Sprintf("⏸ Goal paused: %s", st.Goal)
	case goal.ActionResume:
		if st == nil {
			reply = "No goal to resume."
			break
		}
		if st.Status == goal.StatusDone {
			reply = "Goal is already done. Set a new one with /goal <text>."
			break
		}
		if cmd.MaxTurns > 0 {
			st.MaxTurns = cmd.MaxTurns
		}
		st.Status = goal.StatusActive
		st.PauseKind = ""
		st.PauseReason = ""
		st.TurnsUsed = 0
		st.Round++
		st.ParseFailures = 0
		st.TransportFailures = 0
		st.BlockerChecks = 0
		st.LastVerdict = ""
		st.LastReason = ""
		st.UpdatedAt = now.Unix()
		if err := store.Save(key, st); err != nil {
			rt.mu.Unlock()
			return "", fmt.Errorf("save goal: %w", err)
		}
		kickoff = goal.ContinuationPrompt(st.Goal)
		keepMedia = false
		reply = fmt.Sprintf("▶ Goal resumed: %s\n%d more turns before it pauses again.", st.Goal, st.MaxTurns)
	case goal.ActionClear:
		existed := st != nil
		if err := store.Delete(key); err != nil {
			rt.mu.Unlock()
			return "", fmt.Errorf("clear goal: %w", err)
		}
		if existed {
			reply = "✓ Goal cleared."
		} else {
			reply = "No active goal."
		}
	default:
		reply = "Unknown goal command."
	}

	if cmd.Action == goal.ActionSet || cmd.Action == goal.ActionPause ||
		cmd.Action == goal.ActionResume || cmd.Action == goal.ActionClear {
		delete(rt.deferred, key)
		if entry := rt.entries[key]; entry != nil {
			entry.pending = nil
		}
	}
	rt.mu.Unlock()

	opts.goalKickoff = kickoff
	opts.goalKickoffKeepMedia = keepMedia
	return goal.AppendIgnoredNote(reply, cmd.Ignored), nil
}

func (rt *goalRuntime) afterTurn(ev goalTurnEvent) {
	if rt == nil || rt.al == nil {
		return
	}
	cfg := rt.al.GetConfig()
	if cfg == nil || !cfg.Agents.Defaults.Goal.GoalEnabled() {
		return
	}
	if ev.AgentID == "" || ev.Workspace == "" || ev.SessionKey == "" ||
		strings.TrimSpace(ev.Response) == "" {
		return
	}
	store := goalFileStore(ev.Workspace, cfg)
	if !store.Has(ev.SessionKey) {
		return
	}

	rt.mu.Lock()
	if rt.closed {
		rt.mu.Unlock()
		return
	}
	st := rt.loadStateLocked(store, ev.SessionKey)
	if st == nil {
		rt.mu.Unlock()
		return
	}
	if !st.IsActive() && !st.AwaitingBlockerCheck() {
		rt.mu.Unlock()
		return
	}
	ev.GoalCreatedAt = st.CreatedAt
	ev.GoalRound = st.Round
	ev.GoalStatus = st.Status
	ev.GoalPauseKind = st.PauseKind

	entry := rt.entries[ev.SessionKey]
	if entry == nil {
		entry = &goalEntry{}
		rt.entries[ev.SessionKey] = entry
	}
	if entry.running {
		cp := ev
		entry.pending = &cp
		rt.mu.Unlock()
		return
	}
	entry.running = true
	rt.wg.Add(1)
	rt.mu.Unlock()

	go rt.runEntry(ev.SessionKey, entry, ev)
}

func (rt *goalRuntime) runEntry(sessionKey string, entry *goalEntry, ev goalTurnEvent) {
	defer rt.wg.Done()
	cur := ev
	for {
		rt.evaluateOne(cur)

		rt.mu.Lock()
		e := rt.entries[sessionKey]
		if e == nil || e != entry {
			rt.mu.Unlock()
			return
		}
		if entry.pending != nil {
			next := *entry.pending
			entry.pending = nil
			rt.mu.Unlock()
			cur = next
			continue
		}
		delete(rt.entries, sessionKey)
		rt.mu.Unlock()
		return
	}
}

func (rt *goalRuntime) evaluateOne(ev goalTurnEvent) {
	al := rt.al
	if al == nil {
		return
	}
	cfg := al.GetConfig()
	if cfg == nil || !cfg.Agents.Defaults.Goal.GoalEnabled() {
		return
	}
	store := goalFileStore(ev.Workspace, cfg)
	now := time.Now()

	rt.mu.Lock()
	if rt.closed {
		rt.mu.Unlock()
		return
	}
	st := rt.loadStateLocked(store, ev.SessionKey)
	if st == nil || st.CreatedAt != ev.GoalCreatedAt || st.Round != ev.GoalRound ||
		st.Status != ev.GoalStatus || st.PauseKind != ev.GoalPauseKind {
		rt.mu.Unlock()
		return
	}
	active := st.IsActive()
	awaiting := st.AwaitingBlockerCheck()
	if !active && !awaiting {
		rt.mu.Unlock()
		return
	}
	snap := *st
	work := *st
	if active {
		work.TurnsUsed++
		work.UpdatedAt = now.Unix()
	}
	rt.mu.Unlock()

	agent := rt.agentForID(ev.AgentID)
	provider, model := goalJudgeTarget(agent)
	gc := cfg.Agents.Defaults.Goal
	judgeCfg := goal.JudgeConfig{
		Timeout:      time.Duration(gc.EffectiveJudgeTimeoutSeconds()) * time.Second,
		MaxTokens:    gc.EffectiveJudgeMaxTokens(),
		MaxGoalChars: gc.EffectiveMaxGoalChars(),
	}

	var jr goal.JudgeResult
	if active {
		jr = goal.Judge(rt.ctx, provider, model, judgeCfg, work.Goal, ev.Response)
	} else {
		jr = goal.Judge(
			rt.ctx,
			provider,
			model,
			judgeCfg,
			goal.BlockerGoal(work.Goal, work.PauseReason),
			goal.BlockerEvidence(ev.UserText, ev.Response),
		)
	}
	if rt.ctx.Err() != nil {
		return
	}

	rt.mu.Lock()
	if rt.closed {
		rt.mu.Unlock()
		return
	}
	current := rt.loadStateLocked(store, ev.SessionKey)
	if current == nil || !current.SameGeneration(&snap) {
		rt.mu.Unlock()
		return
	}

	var (
		notice             string
		continuation       string
		dispatch           bool
		continuationNotice bool
	)
	if active {
		current.TurnsUsed = work.TurnsUsed
		current.UpdatedAt = work.UpdatedAt
		current.LastVerdict = jr.Verdict
		current.LastReason = jr.Reason

		if jr.ParseFailed {
			current.ParseFailures++
		} else {
			current.ParseFailures = 0
		}
		if jr.TransportFailed {
			current.TransportFailures++
		} else {
			current.TransportFailures = 0
		}

		switch jr.Verdict {
		case goal.VerdictDone:
			current.Status = goal.StatusDone
			current.PauseKind = ""
			current.PauseReason = ""
			current.BlockerChecks = 0
			notice = goal.GoalAchievedMessage(jr.Reason)
		case goal.VerdictBlocked:
			current.Status = goal.StatusPaused
			current.PauseKind = goal.PauseBlocked
			current.PauseReason = jr.Reason
			current.BlockerChecks = 0
			notice = goal.GoalPausedMessage(goal.PauseBlocked, jr.Reason)
		case goal.VerdictNeedsUser:
			current.Status = goal.StatusPaused
			current.PauseKind = goal.PauseNeedsUser
			current.PauseReason = jr.Reason
			current.BlockerChecks = 0
			notice = goal.GoalPausedMessage(goal.PauseNeedsUser, jr.Reason)
		default:
			switch {
			case current.ParseFailures >= goal.MaxParseFailures:
				current.Status = goal.StatusPaused
				current.PauseKind = goal.PauseJudgeError
				current.PauseReason = fmt.Sprintf(
					"judge returned unparseable output %d turns in a row",
					current.ParseFailures,
				)
				notice = goal.GoalPausedMessage(goal.PauseJudgeError, current.PauseReason)
			case current.TransportFailures >= goal.MaxTransportFailures:
				current.Status = goal.StatusPaused
				current.PauseKind = goal.PauseJudgeError
				current.PauseReason = fmt.Sprintf(
					"judge API unreachable %d turns in a row",
					current.TransportFailures,
				)
				notice = goal.GoalPausedMessage(goal.PauseJudgeError, current.PauseReason)
			case current.TurnsUsed >= current.MaxTurns:
				current.Status = goal.StatusPaused
				current.PauseKind = goal.PauseBudget
				current.PauseReason = fmt.Sprintf("turn budget exhausted (%d/%d)", current.TurnsUsed, current.MaxTurns)
				notice = fmt.Sprintf(
					"⏸ Goal paused — %d/%d turns used. Use /goal continue for %d more turns (or /goal continue <N>), or /goal clear to stop.",
					current.TurnsUsed,
					current.MaxTurns,
					current.MaxTurns,
				)
			default:
				continuation = goal.ContinuationPrompt(current.Goal)
				dispatch = true
				continuationNotice = true
				if gc.NotifyContinuations {
					notice = goal.ContinuingMessage(current.TurnsUsed, current.MaxTurns, jr.Reason)
				}
			}
		}
	} else {
		current.LastReason = jr.Reason
		current.UpdatedAt = now.Unix()
		if jr.Verdict == goal.VerdictDone && !jr.ParseFailed && !jr.TransportFailed {
			current.Status = goal.StatusActive
			current.PauseKind = ""
			current.PauseReason = ""
			current.BlockerChecks = 0
			current.LastVerdict = goal.VerdictDone
			if current.TurnsUsed >= current.MaxTurns {
				current.Status = goal.StatusPaused
				current.PauseKind = goal.PauseBudget
				current.PauseReason = fmt.Sprintf("turn budget exhausted (%d/%d)", current.TurnsUsed, current.MaxTurns)
				notice = fmt.Sprintf(
					"⏸ Goal paused — %d/%d turns used. Use /goal continue for %d more turns (or /goal continue <N>), or /goal clear to stop.",
					current.TurnsUsed,
					current.MaxTurns,
					current.MaxTurns,
				)
			} else {
				continuation = goal.ContinuationPrompt(current.Goal)
				dispatch = true
				continuationNotice = true
				notice = goal.BlockerClearedMessage()
			}
		} else {
			current.BlockerChecks++
		}
	}

	entry := rt.entries[ev.SessionKey]
	hasPending := entry != nil && entry.pending != nil
	if hasPending {
		dispatch = false
		if continuationNotice {
			notice = ""
		}
	}
	if current.Status != goal.StatusActive || current.PauseKind != "" {
		delete(rt.deferred, ev.SessionKey)
	}

	if err := store.Save(ev.SessionKey, current); err != nil {
		rt.mu.Unlock()
		logger.WarnCF("goal", "Failed to save goal state", map[string]any{
			"session_key": ev.SessionKey,
			"error":       err.Error(),
		})
		return
	}
	round := current.Round
	rt.mu.Unlock()

	if notice != "" {
		al.publishGoalNotice(ev.Route, notice)
	}
	if dispatch && continuation != "" {
		rt.publishContinuation(ev, continuation, round)
	}
}

func (rt *goalRuntime) publishContinuation(ev goalTurnEvent, prompt string, round int) {
	if rt == nil || rt.al == nil || rt.al.bus == nil || strings.TrimSpace(prompt) == "" {
		return
	}
	ctxCopy := cloneInboundContext(&ev.Route.Context)
	if ctxCopy == nil {
		ctxCopy = &bus.InboundContext{}
	}
	if ctxCopy.Channel == "" {
		ctxCopy.Channel = ev.Route.Channel
	}
	if ctxCopy.ChatID == "" {
		ctxCopy.ChatID = ev.Route.ChatID
	}
	// A continuation is not a reply to the message that set the goal.
	ctxCopy.MessageID = ""
	ctxCopy.ReplyToMessageID = ""
	ctxCopy.ReplyToSenderID = ""
	ctxCopy.ReplyHandles = nil
	ctxCopy.Mentioned = false
	ctxCopy.Raw = nil

	msg := bus.InboundMessage{
		Context:          *ctxCopy,
		SessionKey:       ev.SessionKey,
		AgentID:          ev.AgentID,
		Content:          prompt,
		Channel:          ctxCopy.Channel,
		ChatID:           ctxCopy.ChatID,
		SenderID:         ctxCopy.SenderID,
		GoalContinuation: true,
		GoalRound:        round,
	}
	pubCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rt.al.bus.PublishInbound(pubCtx, msg); err != nil {
		logger.WarnCF("goal", "Failed to enqueue goal continuation", map[string]any{
			"session_key": ev.SessionKey,
			"error":       err.Error(),
		})
	}
}

func (rt *goalRuntime) deferContinuation(sessionKey string, msg bus.InboundMessage) {
	if rt == nil || sessionKey == "" {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.closed {
		return
	}
	if rt.deferred == nil {
		rt.deferred = make(map[string]bus.InboundMessage)
	}
	rt.deferred[sessionKey] = msg
}

func (rt *goalRuntime) clearDeferred(sessionKey string) {
	if rt == nil || sessionKey == "" {
		return
	}
	rt.mu.Lock()
	delete(rt.deferred, sessionKey)
	rt.mu.Unlock()
}

func (rt *goalRuntime) flushDeferred(sessionKey string) {
	if rt == nil || rt.al == nil || rt.al.bus == nil || sessionKey == "" {
		return
	}
	rt.mu.Lock()
	if rt.closed {
		rt.mu.Unlock()
		return
	}
	msg, ok := rt.deferred[sessionKey]
	if ok {
		delete(rt.deferred, sessionKey)
	}
	rt.mu.Unlock()
	if !ok {
		return
	}
	pubCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rt.al.bus.PublishInbound(pubCtx, msg); err != nil {
		logger.WarnCF("goal", "Failed to flush deferred goal continuation", map[string]any{
			"session_key": sessionKey,
			"error":       err.Error(),
		})
	}
}

func (rt *goalRuntime) abortTurn(agentID, workspace, sessionKey string) {
	if rt == nil || rt.al == nil {
		return
	}
	cfg := rt.al.GetConfig()
	if cfg == nil || !cfg.Agents.Defaults.Goal.GoalEnabled() {
		return
	}
	agent := rt.agentForID(agentID)
	if workspace == "" && agent != nil {
		workspace = agent.Workspace
	}
	if workspace == "" {
		return
	}
	key := canonicalGoalKey(agent, sessionKey)
	if key == "" {
		return
	}
	store := goalFileStore(workspace, cfg)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.closed {
		return
	}
	st := rt.loadStateLocked(store, key)
	if st == nil || !st.IsActive() {
		return
	}
	st.Status = goal.StatusPaused
	st.PauseKind = goal.PauseStopped
	st.PauseReason = ""
	st.UpdatedAt = time.Now().Unix()
	if err := store.Save(key, st); err != nil {
		logger.WarnCF("goal", "Failed to pause goal after stop", map[string]any{
			"session_key": key,
			"error":       err.Error(),
		})
		return
	}
	delete(rt.deferred, key)
	if entry := rt.entries[key]; entry != nil {
		entry.pending = nil
	}
}

func (al *AgentLoop) clearGoalForSession(agent *AgentInstance, sessionKey string) error {
	if al == nil || al.goals == nil || agent == nil {
		return nil
	}
	key := canonicalGoalKey(agent, sessionKey)
	if key == "" {
		return nil
	}
	cfg := al.GetConfig()
	store := goalFileStore(agent.Workspace, cfg)
	rt := al.goals
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.closed {
		return nil
	}
	err := store.Delete(key)
	delete(rt.deferred, key)
	if entry := rt.entries[key]; entry != nil {
		entry.pending = nil
	}
	return err
}

func (al *AgentLoop) goalContinuationValid(msg bus.InboundMessage) bool {
	if al == nil || al.goals == nil || !msg.GoalContinuation {
		return true
	}
	cfg := al.GetConfig()
	if cfg == nil || !cfg.Agents.Defaults.Goal.GoalEnabled() {
		return false
	}
	agent := al.goals.agentForID(msg.AgentID)
	if agent == nil {
		agent = al.agentForSession(msg.SessionKey)
	}
	if agent == nil {
		return false
	}
	key := canonicalGoalKey(agent, msg.SessionKey)
	if key == "" {
		return false
	}
	store := goalFileStore(agent.Workspace, cfg)
	rt := al.goals
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.closed {
		return false
	}
	st := rt.loadStateLocked(store, key)
	return st != nil && st.IsActive() && (msg.GoalRound == 0 || st.Round == msg.GoalRound)
}

func (al *AgentLoop) afterGoalTurn(outcome agentTurnOutcome, finalResponse string) {
	if al == nil || al.goals == nil || !outcome.ranLLM {
		return
	}
	if outcome.status == TurnEndStatusAborted {
		al.goals.abortTurn(outcome.agentID, outcome.workspace, outcome.sessionKey)
		return
	}
	if outcome.status != TurnEndStatusCompleted || strings.TrimSpace(finalResponse) == "" {
		return
	}
	cfg := al.GetConfig()
	if cfg == nil || !cfg.Agents.Defaults.Goal.GoalEnabled() {
		return
	}
	agent := al.goals.agentForID(outcome.agentID)
	if agent == nil {
		return
	}
	workspace := outcome.workspace
	if workspace == "" {
		workspace = agent.Workspace
	}
	key := canonicalGoalKey(agent, outcome.sessionKey)
	if key == "" {
		return
	}
	routeCtx := cloneInboundContext(&outcome.routeContext)
	var ctxVal bus.InboundContext
	if routeCtx != nil {
		ctxVal = *routeCtx
	}
	route := goalRoute{
		Context:    ctxVal,
		Channel:    outcome.channel,
		ChatID:     outcome.chatID,
		SessionKey: key,
		AgentID:    agent.ID,
	}
	al.goals.afterTurn(goalTurnEvent{
		AgentID:    agent.ID,
		Workspace:  workspace,
		SessionKey: key,
		Route:      route,
		UserText:   outcome.userMessage,
		Response:   finalResponse,
	})
}

func goalJudgeTarget(agent *AgentInstance) (providers.LLMProvider, string) {
	if agent == nil {
		return nil, ""
	}
	ownProvider := agent.Provider
	ownModel := resolvedCandidateModel(agent.Candidates, agent.Model)
	if len(agent.GoalJudgeCandidates) == 0 {
		return ownProvider, ownModel
	}
	candidate := agent.GoalJudgeCandidates[0]
	provider, err := providerForFallbackCandidate(agent, agent.Provider, agent.Candidates, candidate)
	if err != nil || provider == nil {
		logger.WarnCF("agent", "auxiliary goal_judge model unavailable; using the agent's own model", map[string]any{
			"agent_id": agent.ID,
			"model":    candidate.Model,
			"error":    fmt.Sprint(err),
		})
		return ownProvider, ownModel
	}
	return provider, candidate.Model
}

func (al *AgentLoop) publishGoalNotice(route goalRoute, text string) {
	if al == nil || al.bus == nil || strings.TrimSpace(text) == "" {
		return
	}
	ctxCopy := outboundContextFromInbound(&route.Context, route.Channel, route.ChatID, "")
	// Status notices are not replies to the message that set the goal.
	ctxCopy.MessageID = ""
	ctxCopy.ReplyToMessageID = ""
	ctxCopy.ReplyToSenderID = ""
	ctxCopy.ReplyHandles = nil
	ctxCopy.Mentioned = false
	out := bus.OutboundMessage{
		Channel:    route.Channel,
		ChatID:     route.ChatID,
		Context:    ctxCopy,
		AgentID:    route.AgentID,
		SessionKey: route.SessionKey,
		Content:    text,
	}
	pubCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := al.bus.PublishOutbound(pubCtx, out); err != nil {
		logger.WarnCF("goal", "Failed to publish goal status notice", map[string]any{
			"session_key": route.SessionKey,
			"error":       err.Error(),
		})
	}
}

func (al *AgentLoop) publishGoalAck(ctx context.Context, msg bus.InboundMessage, sessionKey, agentID, text string) {
	if al == nil || al.bus == nil || strings.TrimSpace(text) == "" {
		return
	}
	ctxCopy := outboundContextFromInbound(&msg.Context, msg.Channel, msg.ChatID, "")
	out := bus.OutboundMessage{
		Channel:    msg.Channel,
		ChatID:     msg.ChatID,
		Context:    ctxCopy,
		AgentID:    agentID,
		SessionKey: sessionKey,
		Content:    text,
	}
	pubCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := al.bus.PublishOutbound(pubCtx, out); err != nil {
		logger.WarnCF("goal", "Failed to publish goal acknowledgement", map[string]any{
			"session_key": sessionKey,
			"error":       err.Error(),
		})
	}
}
