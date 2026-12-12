package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/commands"
)

func (al *AgentLoop) tryHandleStopCommand(
	ctx context.Context,
	msg bus.InboundMessage,
	sessionKey string,
) bool {
	cmdName, ok := commands.CommandName(msg.Content)
	if !ok || cmdName != "stop" {
		return false
	}
	if !al.commandsEnabledForChannel(msg.Channel) {
		al.publishActiveTurnCommandReply(ctx, msg, sessionKey, commandsDisabledReply)
		return true
	}

	result, err := al.stopActiveTurnForSession(sessionKey)

	// This function is only called when loaded=true (another turn already
	// claimed this session). If stopActiveTurnForSession found a pending
	// placeholder but didn't stop it, that placeholder belongs to the other
	// message's worker which hasn't started yet — arm a pending stop so the
	// worker will bail when it checks before running.
	if err == nil && !result.Stopped {
		if ts := al.getActiveTurnState(sessionKey); ts != nil {
			snap := ts.snapshot()
			if strings.HasPrefix(snap.TurnID, pendingTurnPrefix) {
				al.markPendingStop(sessionKey)
				result.Stopped = true
			}
		}
	}

	reply := commands.FormatStopReply(result)
	if err != nil {
		reply = "Failed to stop task: " + err.Error()
	}

	if al.channelManager != nil {
		al.channelManager.InvokeTypingStop(msg.Channel, msg.ChatID)
	}
	al.resetMessageToolRound(sessionKey)
	al.PublishResponseForInbound(ctx, &msg.Context, msg.Channel, msg.ChatID, sessionKey, reply)
	return true
}

// SessionIdle reports whether a session has no active or pending-stop turn.
func (al *AgentLoop) SessionIdle(sessionKey string) bool {
	if _, ok := al.activeTurnStates.Load(sessionKey); ok {
		return false
	}
	_, pendingStop := al.pendingStops.Load(sessionKey)
	return !pendingStop
}

// CancelSession cancels the active turn for a session or arms a pending stop
// for a queued turn that has not registered yet.
func (al *AgentLoop) CancelSession(sessionKey string) error {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return fmt.Errorf("session key is required")
	}
	ts := al.getActiveTurnState(sessionKey)
	if ts == nil {
		al.markPendingStop(sessionKey)
		return nil
	}
	if strings.HasPrefix(ts.snapshot().TurnID, pendingTurnPrefix) {
		al.markPendingStop(sessionKey)
		return nil
	}
	if err := al.HardAbort(sessionKey); err != nil {
		return err
	}
	al.pendingStops.Delete(sessionKey)
	return nil
}

func (al *AgentLoop) stopActiveTurnForSession(sessionKey string) (commands.StopResult, error) {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return commands.StopResult{}, fmt.Errorf("session key is required")
	}

	result := commands.StopResult{}
	cleared := al.clearSteeringMessagesForScope(sessionKey)
	killedMoved := al.killMovedExecSessions(sessionKey)
	al.clearPendingSkills(sessionKey)

	ts := al.getActiveTurnState(sessionKey)
	if ts == nil {
		result.Stopped = cleared > 0 || killedMoved > 0
		return result, nil
	}

	snap := ts.snapshot()
	result.TaskName = snap.UserMessage

	if strings.HasPrefix(snap.TurnID, pendingTurnPrefix) {
		// A pending placeholder means this session is either idle (our own
		// placeholder from the /stop command) or another message is queued but
		// hasn't started yet. In both cases, we don't arm a pending stop here;
		// the caller (tryHandleStopCommand) handles the "another message queued"
		// case explicitly, since it knows loaded=true.
		return result, nil
	}

	if err := al.HardAbort(sessionKey); err != nil {
		if al.getActiveTurnState(sessionKey) == nil {
			result.Stopped = cleared > 0
			return result, nil
		}
		return commands.StopResult{}, err
	}

	result.Stopped = true
	return result, nil
}

// killMovedExecSessions stops foreground exec commands that were moved to a
// background session by steering. They are not tied to the turn context, so
// /stop must terminate them explicitly. Explicit background jobs are untouched.
func (al *AgentLoop) killMovedExecSessions(sessionKey string) int {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return 0
	}
	agent := al.agentForSession(sessionKey)
	if ts := al.getActiveTurnState(sessionKey); ts != nil && ts.agent != nil {
		agent = ts.agent
	}
	if agent == nil {
		return 0
	}
	tool, ok := agent.Tools.Get("exec")
	if !ok {
		return 0
	}
	killer, ok := tool.(interface {
		KillMovedSessionsForSession(sessionKey string) int
	})
	if !ok {
		return 0
	}
	return killer.KillMovedSessionsForSession(sessionKey)
}

func (al *AgentLoop) markPendingStop(sessionKey string) {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return
	}
	al.pendingStops.Store(sessionKey, struct{}{})
}

func (al *AgentLoop) takePendingStop(sessionKey string) bool {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return false
	}
	_, ok := al.pendingStops.LoadAndDelete(sessionKey)
	return ok
}

func (al *AgentLoop) resetMessageToolRound(sessionKey string) {
	if strings.TrimSpace(sessionKey) == "" {
		return
	}
	if registry := al.GetRegistry(); registry != nil {
		if agent := registry.GetDefaultAgent(); agent != nil {
			if tool, ok := agent.Tools.Get("message"); ok {
				if resetter, ok := tool.(interface{ ResetSentInRound(sessionKey string) }); ok {
					resetter.ResetSentInRound(sessionKey)
				}
			}
		}
	}
}
