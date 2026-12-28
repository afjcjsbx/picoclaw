// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/constants"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/session"
)

func (al *AgentLoop) processMessageSync(ctx context.Context, msg bus.InboundMessage) {
	if al.channelManager != nil {
		defer al.channelManager.InvokeTypingStop(msg.Channel, msg.ChatID)
	}

	response, outcome, err := al.processMessageWithOutcome(ctx, msg)
	if msg.Channel == "system" && err != nil {
		channel, chatID := systemOrigin(msg.ChatID)
		if !constants.IsInternalChannel(channel) {
			inbound := cloneInboundContext(&msg.Context)
			inbound.Channel = channel
			inbound.ChatID = chatID
			al.maybePublishError(ctx, inbound, channel, chatID, msg.SessionKey, err)
		}
		return
	}
	al.publishResponseOrError(ctx, &msg.Context, msg.Channel, msg.ChatID, msg.SessionKey, response, err)
	if err == nil && outcome.ranLLM {
		al.afterGoalTurn(outcome, response)
	}
}

func (al *AgentLoop) runTurnWithSteering(ctx context.Context, initialMsg bus.InboundMessage) {
	if initialMsg.GoalContinuation && !al.goalContinuationValid(initialMsg) {
		return
	}
	if initialMsg.Channel == "system" {
		al.runSystemTurn(ctx, initialMsg)
		return
	}

	// Process the initial message
	response, outcome, err := al.processMessageWithOutcome(ctx, initialMsg)
	if err != nil {
		if !al.maybePublishError(
			ctx,
			&initialMsg.Context,
			initialMsg.Channel,
			initialMsg.ChatID,
			initialMsg.SessionKey,
			err,
		) {
			return // context canceled
		}
		response = ""
	}
	if outcome.ranLLM && al.goals != nil {
		// A real LLM turn supersedes any older continuation deferred while the
		// session was busy; this turn's own post-turn hook will decide.
		al.goals.clearDeferred(outcome.sessionKey)
	}
	finalResponse := response

	// Build continuation target
	target, targetErr := al.buildContinuationTarget(initialMsg)
	if targetErr != nil {
		logger.WarnCF("agent", "Failed to build steering continuation target",
			map[string]any{
				"channel": initialMsg.Channel,
				"error":   targetErr.Error(),
			})
		return
	}
	if target == nil {
		// System message or non-routable, response already published
		return
	}

	var continuationErr error
	continued, continueErr := al.drainQueuedSteeringContinuations(ctx, target)
	if continueErr != nil {
		continuationErr = continueErr
	} else if continued != "" {
		finalResponse = continued
	}

	// Publish final response
	if finalResponse != "" {
		if al.PublishResponseForInbound(
			ctx,
			&initialMsg.Context,
			target.Channel,
			target.ChatID,
			target.SessionKey,
			finalResponse,
		) &&
			al.voiceMode(target.SessionKey) != "off" {
			msg := bus.NormalizeInboundMessage(initialMsg)
			if al.hasAudioInput(msg) {
				if msg.Context.Raw == nil {
					msg.Context.Raw = make(map[string]string, 1)
				}
				msg.Context.Raw[metadataKeyInputAudio] = "true"
			}
			al.sendVoiceResponseIfEnabled(ctx, al.agentForSession(target.SessionKey), processOptions{
				Dispatch: DispatchRequest{
					SessionKey:     target.SessionKey,
					InboundContext: &msg.Context,
				},
			}, finalResponse)
		}
	}
	if continuationErr != nil {
		al.maybePublishError(
			ctx,
			&initialMsg.Context,
			target.Channel,
			target.ChatID,
			target.SessionKey,
			continuationErr,
		)
	}
	if outcome.ranLLM {
		// Run the goal judge after the terminal response has been handed to
		// the bus so status notices never precede the visible answer.
		al.afterGoalTurn(outcome, finalResponse)
	}
}

// runSystemTurn runs the follow-up turn of a background completion. The turn
// publishes its own reply, so only steering queued behind it is left to
// answer; it would otherwise wait for the next inbound message.
func (al *AgentLoop) runSystemTurn(ctx context.Context, msg bus.InboundMessage) {
	al.processMessageSync(ctx, msg)

	channel, chatID := systemOrigin(msg.ChatID)
	if constants.IsInternalChannel(channel) {
		return
	}
	target := &continuationTarget{
		SessionKey: strings.TrimSpace(msg.SessionKey),
		Channel:    channel,
		ChatID:     chatID,
	}
	inbound := cloneInboundContext(&msg.Context)
	inbound.Channel = channel
	inbound.ChatID = chatID
	continued, err := al.drainQueuedSteeringContinuations(ctx, target)
	if err != nil {
		al.maybePublishError(ctx, inbound, channel, chatID, target.SessionKey, err)
		return
	}
	al.PublishResponseForInbound(ctx, inbound, channel, chatID, target.SessionKey, continued)
}

// enqueueSystemSteering queues a system notice for the turn already running on
// the session. Failures are logged by the queue.
func (al *AgentLoop) enqueueSystemSteering(msg bus.InboundMessage, sessionKey, agentID string) {
	_ = al.enqueueSteeringMessage(sessionKey, agentID, providers.Message{
		Role:    "user",
		Content: systemMessageText(msg),
	})
}

func (al *AgentLoop) drainQueuedSteeringContinuations(
	ctx context.Context,
	target *continuationTarget,
) (string, error) {
	if target == nil {
		return "", nil
	}

	finalResponse := ""
	for al.pendingSteeringCountForScope(target.SessionKey) > 0 {
		if err := ctx.Err(); err != nil {
			return finalResponse, err
		}

		logger.InfoCF("agent", "Continuing queued steering after turn end",
			map[string]any{
				"channel":     target.Channel,
				"chat_id":     target.ChatID,
				"session_key": target.SessionKey,
				"queue_depth": al.pendingSteeringCountForScope(target.SessionKey),
			})

		continued, continueErr := al.Continue(ctx, target.SessionKey, target.Channel, target.ChatID)
		if continueErr != nil {
			return finalResponse, continueErr
		}
		if continued == "" {
			break
		}
		finalResponse = continued
	}

	return finalResponse, nil
}

func (al *AgentLoop) resolveSteeringTarget(msg bus.InboundMessage) (string, string, bool) {
	if msg.Channel == "system" {
		// A notice tied to a conversation (a finished background command)
		// joins that session like a user message. Producers without one
		// (heartbeat, cron) run inline.
		if key := strings.TrimSpace(msg.SessionKey); session.IsExplicitSessionKey(key) {
			return key, msg.AgentID, true
		}
		return "", "", false
	}

	route, agent, err := al.resolveMessageRoute(msg)
	if err != nil || agent == nil {
		return "", "", false
	}
	allocation := al.allocateRouteSession(route, msg)

	return resolveScopeKey(allocation.SessionKey, effectiveSessionKey(msg)), agent.ID, true
}
