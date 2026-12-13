// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/constants"
	runtimeevents "github.com/sipeed/picoclaw/pkg/events"
	"github.com/sipeed/picoclaw/pkg/logger"
	"github.com/sipeed/picoclaw/pkg/providers"
	"github.com/sipeed/picoclaw/pkg/providers/messageutil"
	"github.com/sipeed/picoclaw/pkg/routing"
	"github.com/sipeed/picoclaw/pkg/session"
	"github.com/sipeed/picoclaw/pkg/utils"
)

func (al *AgentLoop) buildContinuationTarget(msg bus.InboundMessage) (*continuationTarget, error) {
	if msg.Channel == "system" {
		return nil, nil
	}

	route, _, err := al.resolveMessageRoute(msg)
	if err != nil {
		return nil, err
	}
	allocation := al.allocateRouteSession(route, msg)

	return &continuationTarget{
		SessionKey: resolveScopeKey(allocation.SessionKey, effectiveSessionKey(msg)),
		Channel:    msg.Channel,
		ChatID:     msg.ChatID,
	}, nil
}

func (al *AgentLoop) ProcessDirect(
	ctx context.Context,
	content, sessionKey string,
) (string, error) {
	return al.ProcessDirectWithChannel(ctx, content, sessionKey, "cli", "direct")
}

type processMessageOverrides struct {
	scheduled            bool
	noHistory            bool
	seedHistory          []providers.Message
	suppressToolFeedback bool
}

func (al *AgentLoop) ProcessDirectWithChannel(
	ctx context.Context,
	content, sessionKey, channel, chatID string,
) (string, error) {
	return al.processDirectWithChannel(ctx, content, sessionKey, channel, chatID, processMessageOverrides{})
}

// ProcessScheduledWithChannel runs one scheduled turn in an existing
// conversation without persisting the cron prompt or tool traces there. Only
// the final reply is recorded, when the caller delivers it. This is what lets a
// WebUI cron job created "in this conversation" keep its pings in place instead
// of creating a new [cron] conversation for every run.
func (al *AgentLoop) ProcessScheduledWithChannel(
	ctx context.Context,
	content, sessionKey, channel, chatID string,
) (string, error) {
	overrides := processMessageOverrides{
		scheduled:            true,
		noHistory:            true,
		suppressToolFeedback: true,
	}
	if agent := al.agentForSession(sessionKey); agent != nil && agent.Sessions != nil {
		if history, err := agent.Sessions.GetHistory(ctx, sessionKey); err == nil {
			if len(history) > seedHistoryMaxMessages {
				history = history[len(history)-seedHistoryMaxMessages:]
			}
			overrides.seedHistory = messageutil.FilterInvalidHistoryMessages(history)
		} else {
			logger.WarnCF("agent", "Failed to load scheduled conversation history", map[string]any{
				"session_key": sessionKey,
				"error":       err.Error(),
			})
		}
	}
	return al.processDirectWithChannel(ctx, content, sessionKey, channel, chatID, overrides)
}

func (al *AgentLoop) processDirectWithChannel(
	ctx context.Context,
	content, sessionKey, channel, chatID string,
	overrides processMessageOverrides,
) (string, error) {
	al.waitPlugins(ctx)
	if err := al.ensureHooksInitialized(ctx); err != nil {
		return "", err
	}
	if err := al.ensureMCPInitialized(ctx); err != nil {
		al.warnMCPInitFailure(err)
	}

	senderID := "direct"
	if overrides.scheduled || strings.HasPrefix(sessionKey, cronSessionKeyPrefix) {
		senderID = "cron"
	}

	msg := bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:  channel,
			ChatID:   chatID,
			ChatType: "direct",
			SenderID: senderID,
		},
		Content:    content,
		SessionKey: sessionKey,
	}

	return al.processMessageWithOverrides(ctx, msg, overrides)
}

func (al *AgentLoop) ProcessHeartbeat(
	ctx context.Context,
	content, channel, chatID string,
) (string, error) {
	al.waitPlugins(ctx)
	if err := al.ensureHooksInitialized(ctx); err != nil {
		return "", err
	}
	if err := al.ensureMCPInitialized(ctx); err != nil {
		al.warnMCPInitFailure(err)
	}

	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		return "", fmt.Errorf("no default agent for heartbeat")
	}
	dispatch := DispatchRequest{
		SessionKey:  "heartbeat",
		UserMessage: content,
	}
	if channel != "" || chatID != "" {
		dispatch.InboundContext = &bus.InboundContext{
			Channel:  channel,
			ChatID:   chatID,
			ChatType: "direct",
			SenderID: "heartbeat",
		}
	}
	return al.runAgentLoop(ctx, agent, processOptions{
		Dispatch:             dispatch,
		DefaultResponse:      "",
		EnableSummary:        false,
		SendResponse:         false,
		SuppressToolFeedback: true,
		NoHistory:            true, // Don't load session history for heartbeat
		TokenBudgetExempt:    true, // Heartbeats have no user sender to charge
	})
}

func (al *AgentLoop) prepareInboundMessageForAgent(
	ctx context.Context,
	msg bus.InboundMessage,
) bus.InboundMessage {
	msg = bus.NormalizeInboundMessage(msg)

	hasAudioAnnotation := audioAnnotationRe.MatchString(msg.Content)
	if al.hasAudioInput(msg) {
		if msg.Context.Raw == nil {
			msg.Context.Raw = make(map[string]string, 1)
		}
		msg.Context.Raw[metadataKeyInputAudio] = "true"
	}

	msg, hadAudio := al.transcribeAudioInMessage(ctx, msg)

	// For audio messages the channel deferred the placeholder until after
	// transcription (it skips it when the content matches audioAnnotationRe, see
	// channels.BaseChannel.HandleMessageWithContext). Send it now whenever that
	// same annotation was present, also when transcription could not run or
	// failed, so an audio message always produces visible feedback instead of
	// appearing silently lost.
	if (hadAudio || hasAudioAnnotation) && al.channelManager != nil {
		al.channelManager.SendPlaceholder(ctx, msg.Channel, msg.ChatID)
	}

	return msg
}

func (al *AgentLoop) processMessage(ctx context.Context, msg bus.InboundMessage) (string, error) {
	return al.processMessageWithOverrides(ctx, msg, processMessageOverrides{})
}

func (al *AgentLoop) processMessageWithOverrides(
	ctx context.Context,
	msg bus.InboundMessage,
	overrides processMessageOverrides,
) (string, error) {
	msg = al.prepareInboundMessageForAgent(ctx, msg)
	msg.SessionKey = effectiveSessionKey(msg)

	// Add message preview to log (show full content for error messages)
	var logContent string
	if strings.Contains(msg.Content, "Error:") || strings.Contains(msg.Content, "error") {
		logContent = msg.Content // Full content for errors
	} else {
		logContent = utils.Truncate(msg.Content, 80)
	}
	logger.InfoCF(
		"agent",
		fmt.Sprintf("Processing message from %s:%s: %s", msg.Channel, msg.SenderID, logContent),
		map[string]any{
			"channel":     msg.Channel,
			"chat_id":     msg.ChatID,
			"sender_id":   msg.SenderID,
			"session_key": msg.SessionKey,
		},
	)

	// Route system messages to processSystemMessage
	if msg.Channel == "system" {
		return al.processSystemMessage(ctx, msg)
	}

	route, agent, routeErr := al.resolveMessageRoute(msg)
	if routeErr != nil {
		return "", routeErr
	}

	allocation := al.allocateRouteSession(route, msg)

	// Resolve session key from the route allocation, while preserving explicit
	// agent-scoped keys supplied by the caller.
	scopeKey := resolveScopeKey(allocation.SessionKey, msg.SessionKey)
	sessionKey := scopeKey

	// Reset message-tool state for this round so we don't skip publishing due to a previous round.
	if tool, ok := agent.Tools.Get("message"); ok {
		if resetter, ok := tool.(interface{ ResetSentInRound(sessionKey string) }); ok {
			resetter.ResetSentInRound(sessionKey)
		}
	}

	logger.InfoCF("agent", "Routed message",
		map[string]any{
			"agent_id":           agent.ID,
			"scope_key":          scopeKey,
			"session_key":        sessionKey,
			"matched_by":         route.MatchedBy,
			"route_agent":        route.AgentID,
			"route_channel":      route.Channel,
			"route_main_session": allocation.MainSessionKey,
		})

	opts := processOptions{
		Dispatch: DispatchRequest{
			SessionKey:     sessionKey,
			SessionAliases: buildSessionAliases(sessionKey, append(allocation.SessionAliases, msg.SessionKey)...),
			InboundContext: cloneInboundContext(&msg.Context),
			RouteResult:    cloneResolvedRoute(&route),
			SessionScope:   session.CloneScope(&allocation.Scope),
			UserMessage:    msg.Content,
			Media:          append([]string(nil), msg.Media...),
		},
		SenderDisplayName:       msg.Sender.DisplayName,
		DefaultResponse:         defaultResponse,
		EnableSummary:           true,
		SendResponse:            false,
		AllowInterimPicoPublish: true,
		JoinSubTurns:            msg.Channel == "cli",
	}
	var err error
	opts, err = resolveTurnProfileOptions(al.GetConfig(), opts)
	if err != nil {
		return "", err
	}

	if overrides.scheduled {
		opts.Scheduled = true
		opts.AllowInterimPicoPublish = false
	} else if opts.Dispatch.SenderID() == "cron" {
		// Scheduled construction still marks cron root runs when a caller uses
		// ProcessDirectWithChannel directly.
		opts.Scheduled = true
	}
	if overrides.noHistory {
		opts.NoHistory = true
	}
	if len(overrides.seedHistory) > 0 {
		opts.SeedHistory = append([]providers.Message(nil), overrides.seedHistory...)
	}
	if overrides.suppressToolFeedback {
		opts.SuppressToolFeedback = true
	}

	// context-dependent commands check their own Runtime fields and report
	// "unavailable" when the required capability is nil.
	if response, handled := al.handleCommand(ctx, msg, agent, &opts); handled {
		return response, nil
	}

	if pending := al.takePendingSkills(opts.Dispatch.SessionKey); len(pending) > 0 {
		opts.ForcedSkills = append(opts.ForcedSkills, pending...)
		logger.InfoCF("agent", "Applying pending skill override",
			map[string]any{
				"session_key": opts.Dispatch.SessionKey,
				"skills":      strings.Join(pending, ","),
			})
	}

	if notice, exceeded := al.tokenBudgetBlockedNotice(
		opts.Dispatch.SessionKey,
		opts.Dispatch.Channel(),
		opts.Dispatch.SenderID(),
	); notice != "" {
		meta := HookMeta{
			AgentID:    agent.ID,
			SessionKey: opts.Dispatch.SessionKey,
			Source:     "token_budget",
			turnContext: newTurnContext(
				opts.Dispatch.InboundContext,
				opts.Dispatch.RouteResult,
				opts.Dispatch.SessionScope,
			),
		}
		for _, payload := range exceeded {
			al.emitEvent(runtimeevents.KindAgentTokenBudgetExceeded, meta, payload)
		}
		return notice, nil
	}

	return al.runAgentLoop(ctx, agent, opts)
}

func (al *AgentLoop) resolveMessageRoute(msg bus.InboundMessage) (routing.ResolvedRoute, *AgentInstance, error) {
	registry := al.GetRegistry()
	inboundCtx := normalizedInboundContext(msg)
	route := registry.ResolveRoute(inboundCtx)

	agent, ok := registry.GetAgent(route.AgentID)
	if !ok {
		agent = registry.GetDefaultAgent()
	}
	if agent == nil {
		return routing.ResolvedRoute{}, nil, fmt.Errorf("no agent available for route (agent_id=%s)", route.AgentID)
	}

	return route, agent, nil
}

func (al *AgentLoop) allocateRouteSession(route routing.ResolvedRoute, msg bus.InboundMessage) session.Allocation {
	return session.AllocateRouteSession(session.AllocationInput{
		AgentID:       route.AgentID,
		Context:       normalizedInboundContext(msg),
		SessionPolicy: route.SessionPolicy,
	})
}

// systemOrigin splits the "channel:chat_id" a system producer puts in ChatID.
func systemOrigin(chatID string) (channel, id string) {
	if idx := strings.Index(chatID, ":"); idx > 0 {
		return chatID[:idx], chatID[idx+1:]
	}
	return "cli", chatID
}

// systemMessageText is how a system notice reads in the conversation.
func systemMessageText(msg bus.InboundMessage) string {
	return fmt.Sprintf("[System: %s] %s", msg.SenderID, msg.Content)
}

func (al *AgentLoop) processSystemMessage(
	ctx context.Context,
	msg bus.InboundMessage,
) (string, error) {
	if msg.Channel != "system" {
		return "", fmt.Errorf(
			"processSystemMessage called with non-system message channel: %s",
			msg.Channel,
		)
	}

	logger.InfoCF("agent", "Processing system message",
		map[string]any{
			"sender_id": msg.SenderID,
			"chat_id":   msg.ChatID,
		})

	originChannel, originChatID := systemOrigin(msg.ChatID)

	// Extract subagent result from message content
	// Format: "Task 'label' completed.\n\nResult:\n<actual content>"
	content := msg.Content
	if idx := strings.Index(content, "Result:\n"); idx >= 0 {
		content = content[idx+8:] // Extract just the result part
	}

	// Skip internal channels - only log, don't send to user
	if constants.IsInternalChannel(originChannel) {
		logger.InfoCF("agent", "Subagent completed (internal channel)",
			map[string]any{
				"sender_id":   msg.SenderID,
				"content_len": len(content),
				"channel":     originChannel,
			})
		return "", nil
	}

	// Use default agent for system messages
	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		return "", fmt.Errorf("no default agent for system message")
	}

	// Continue the conversation that produced the system event when the
	// producer supplied an explicit session key. Only fall back to the agent
	// main session when the event has no originating conversation (heartbeat,
	// legacy producers, external system events).
	if agentID := strings.TrimSpace(msg.AgentID); agentID != "" {
		if originAgent, ok := al.GetRegistry().GetAgent(agentID); ok {
			agent = originAgent
		}
	}
	sessionKey := strings.TrimSpace(msg.SessionKey)
	if !session.IsExplicitSessionKey(sessionKey) {
		sessionKey = session.BuildMainSessionKey(agent.ID)
	} else if originAgentID := session.ResolveAgentID(agent.Sessions, sessionKey); originAgentID != "" {
		if originAgent, ok := al.GetRegistry().GetAgent(originAgentID); ok {
			agent = originAgent
		}
	}
	dispatch := DispatchRequest{
		SessionKey:  sessionKey,
		UserMessage: systemMessageText(msg),
	}
	if originChannel != "" || originChatID != "" {
		dispatch.InboundContext = &bus.InboundContext{
			Channel:  originChannel,
			ChatID:   originChatID,
			ChatType: "direct",
			SenderID: msg.SenderID,
		}
	}

	return al.runAgentLoop(ctx, agent, processOptions{
		Dispatch:        dispatch,
		DefaultResponse: "Background task completed.",
		EnableSummary:   false,
		SendResponse:    true,
	})
}
