// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/constants"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/identity"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/routing"
	"github.com/afjcjsbx/picoclaw/pkg/security"
	"github.com/afjcjsbx/picoclaw/pkg/session"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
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

// agentTurnOutcome carries the minimal post-turn metadata the /goal hook needs.
// It is populated only for root turns that actually reached the LLM.
type agentTurnOutcome struct {
	ranLLM       bool
	status       TurnEndStatus
	userMessage  string
	sessionKey   string
	agentID      string
	workspace    string
	channel      string
	chatID       string
	routeContext bus.InboundContext
}

func (al *AgentLoop) ProcessDirectWithChannel(
	ctx context.Context,
	content, sessionKey, channel, chatID string,
) (string, error) {
	al.waitPlugins(ctx)
	if err := al.ensureHooksInitialized(ctx); err != nil {
		return "", err
	}
	if err := al.ensureMCPInitialized(ctx); err != nil {
		al.warnMCPInitFailure(err)
	}

	senderID := "direct"
	if strings.HasPrefix(sessionKey, cronSessionKeyPrefix) {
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

	response, outcome, err := al.processMessageWithOutcomeAndTrust(ctx, msg, true)
	if err == nil && outcome.ranLLM {
		al.afterGoalTurn(outcome, response)
	}
	return response, err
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
	response, _, err := al.processMessageWithOutcome(ctx, msg)
	return response, err
}

func (al *AgentLoop) processMessageWithOutcome(
	ctx context.Context,
	msg bus.InboundMessage,
) (string, agentTurnOutcome, error) {
	return al.processMessageWithOutcomeAndTrust(ctx, msg, false)
}

func (al *AgentLoop) processMessageWithOutcomeAndTrust(
	ctx context.Context,
	msg bus.InboundMessage,
	trustedInternal bool,
) (string, agentTurnOutcome, error) {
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
		response, err := al.processSystemMessage(ctx, msg)
		return response, agentTurnOutcome{}, err
	}

	route, agent, routeErr := al.resolveMessageRoute(msg)
	if routeErr != nil {
		return "", agentTurnOutcome{}, routeErr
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
		return "", agentTurnOutcome{}, err
	}

	// context-dependent commands check their own Runtime fields and report
	// "unavailable" when the required capability is nil.
	if response, handled := al.handleCommand(ctx, msg, agent, &opts); handled {
		return response, agentTurnOutcome{}, nil
	}

	if pending := al.takePendingSkills(opts.Dispatch.SessionKey); len(pending) > 0 {
		opts.ForcedSkills = append(opts.ForcedSkills, pending...)
		logger.InfoCF("agent", "Applying pending skill override",
			map[string]any{
				"session_key": opts.Dispatch.SessionKey,
				"skills":      strings.Join(pending, ","),
			})
	}

	if !trustedInternal {
		if external, ok := al.inboundExternalContent(msg); ok {
			opts.Dispatch.UserExternalContent = external
		}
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
		return notice, agentTurnOutcome{}, nil
	}

	response, status, err := al.runAgentLoopWithStatus(ctx, agent, opts)
	if err != nil {
		return "", agentTurnOutcome{}, err
	}
	outcome := agentTurnOutcome{
		ranLLM:      true,
		status:      status,
		userMessage: opts.Dispatch.UserMessage,
		sessionKey:  opts.Dispatch.SessionKey,
		agentID:     agent.ID,
		workspace:   agent.Workspace,
		channel:     opts.Dispatch.Channel(),
		chatID:      opts.Dispatch.ChatID(),
	}
	if opts.Dispatch.InboundContext != nil {
		outcome.routeContext = *cloneInboundContext(opts.Dispatch.InboundContext)
	}
	return response, outcome, nil
}

// inboundExternalContent returns the provenance metadata for an untrusted
// inbound channel message. The message text itself remains raw: the agent
// persists it unchanged and applies the boundary only in the provider
// projection.
func (al *AgentLoop) inboundExternalContent(
	msg bus.InboundMessage,
) (*providers.ExternalContent, bool) {
	cfg := al.GetConfig()
	if cfg == nil {
		return nil, false
	}
	pi := cfg.Tools.PromptInjection
	enabled := pi.Enabled && pi.WrapUntrustedChannels && !isTrustedDirectSender(cfg, msg)
	if !enabled {
		return nil, false
	}
	if pi.LogSuspicious {
		if hits := security.DetectSuspiciousPatterns(msg.Content); len(hits) > 0 {
			logger.WarnCF(
				"security",
				"suspicious pattern in inbound channel message",
				map[string]any{"source": msg.Channel, "patterns": hits},
			)
		}
	}
	return &providers.ExternalContent{
		Source:         string(security.SourceChannelMessage),
		Sender:         msg.SenderID,
		Trust:          string(security.TrustUntrusted),
		IncludeWarning: true,
	}, true
}

// isTrustedDirectSender mirrors the channel allow-list policy for direct messages.
// Group/channel messages and unknown direct senders remain untrusted.
func isTrustedDirectSender(cfg *config.Config, msg bus.InboundMessage) bool {
	channelName := msg.Channel
	if channelName == "" {
		channelName = msg.Context.Channel
	}
	senderID := msg.SenderID
	if senderID == "" {
		senderID = msg.Context.SenderID
	}
	if constants.IsInternalChannel(channelName) {
		return true
	}
	// The A2A channel authenticates remote peers with bearer tokens, not with
	// allow_from; its inbound messages always remain untrusted external content.
	if strings.EqualFold(channelName, config.ChannelA2A) {
		return false
	}
	if cfg == nil || msg.Context.ChatType != "direct" || channelName == "" || senderID == "" {
		return false
	}
	channel := cfg.Channels[channelName]
	if channel == nil {
		return false
	}
	if len(channel.AllowFrom) == 0 {
		return true
	}

	sender := msg.Sender
	if sender.Platform == "" {
		sender.Platform = channelName
	}
	if sender.PlatformID == "" {
		sender.PlatformID = senderID
	}
	if platform, id, ok := identity.ParseCanonicalID(senderID); ok && strings.EqualFold(platform, channelName) {
		if sender.CanonicalID == "" {
			sender.CanonicalID = identity.BuildCanonicalID(platform, id)
		}
		if sender.PlatformID == senderID {
			sender.PlatformID = id
		}
	}
	return identity.MatchAllowList(sender, channel.AllowFrom)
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
	return fmt.Sprintf(
		"[System: %s] %s",
		security.SanitizeHeaderValue(msg.SenderID, security.DefaultHeaderMaxRunes),
		msg.Content,
	)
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
