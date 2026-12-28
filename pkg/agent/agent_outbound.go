// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/constants"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/redact"
	"github.com/afjcjsbx/picoclaw/pkg/session"
	integrationtools "github.com/afjcjsbx/picoclaw/pkg/tools/integration"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

func (al *AgentLoop) maybePublishError(
	ctx context.Context,
	inbound *bus.InboundContext,
	channel, chatID, sessionKey string,
	err error,
) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	al.publishTurnFailure(ctx, inbound, channel, chatID, sessionKey, classifyTurnFailure(err))
	return true
}

// publishTurnFailure delivers a visible, classified failure notice when a turn
// produced no reply for the user.
//
// It differs from PublishResponseIfNeeded in two ways:
//
//  1. It never suppresses the notice because the message tool already sent to
//     this chat. A failure notice carries different information than whatever
//     the tool delivered mid-turn, and suppressing it leaves the user staring
//     at silence with no way to tell a finished turn from a dead one.
//  2. It survives a canceled parent context. Turn failures often happen while
//     the surrounding context is already being torn down (provider timeout,
//     shutdown), which is exactly when the notice matters most.
//
// Internal channels (cli/system/subagent) have no human reader, so they are
// skipped to avoid noise. Provider/raw error details stay in the server log
// with the originating request ID; outbound content and metadata only carry
// the safe classification and notice.
func (al *AgentLoop) publishTurnFailure(
	ctx context.Context,
	inbound *bus.InboundContext,
	channel, chatID, sessionKey string,
	failure turnFailure,
) bool {
	outboundErr := failure.Outbound
	if strings.TrimSpace(string(outboundErr.Code)) == "" {
		outboundErr.Code = bus.OutboundErrorTurn
	}
	if failure.Cause != nil {
		logger.ErrorCF("agent", "Turn failed", map[string]any{
			"channel":     channel,
			"chat_id":     chatID,
			"session_key": sessionKey,
			"request_id":  inboundRequestID(inbound),
			"error_code":  string(outboundErr.Code),
			"error":       redact.Text(failure.Cause.Error()),
		})
	}
	notice := strings.TrimSpace(failure.Notice)
	if notice == "" {
		return false
	}
	if strings.TrimSpace(channel) == "" || strings.TrimSpace(chatID) == "" {
		return false
	}
	if constants.IsInternalChannel(channel) {
		return false
	}

	return al.publishResponseIfNeeded(ctx, inbound, channel, chatID, sessionKey, notice, nil, publishResponseOptions{
		skipMessageToolSuppression: true,
		surviveCanceledContext:     true,
		outboundError:              &outboundErr,
	})
}

func inboundRequestID(inbound *bus.InboundContext) string {
	if inbound == nil {
		return ""
	}
	if id := strings.TrimSpace(inbound.MessageID); id != "" {
		return id
	}
	return strings.TrimSpace(inbound.ReplyToMessageID)
}

func (al *AgentLoop) publishResponseOrError(
	ctx context.Context,
	inbound *bus.InboundContext,
	channel, chatID, sessionKey string,
	response string,
	err error,
) {
	if err != nil {
		if !al.maybePublishError(ctx, inbound, channel, chatID, sessionKey, err) {
			return
		}
		response = ""
	}
	al.publishFinalResponseForInbound(ctx, inbound, channel, chatID, sessionKey, response)
}

// publishResponseOptions controls how a response is delivered.
type publishResponseOptions struct {
	// skipMessageToolSuppression delivers the message even when the message
	// tool already sent to this chat during the current round.
	skipMessageToolSuppression bool
	// surviveCanceledContext detaches the publish from the parent context so
	// the message is still handed to the bus when the parent is already done.
	surviveCanceledContext bool
	// synchronous delivers through the channel manager and waits for the
	// channel send outcome instead of only handing the message to the bus.
	synchronous bool
	// outboundError marks the outbound message as a classified turn failure.
	outboundError *bus.OutboundError
}

// destinationChatTypes are the chat kinds tried, in order, to map a bare
// channel+chatID onto its conversation: a sender knows the address but not
// whether it is a DM or a group.
var destinationChatTypes = []string{"direct", "group", "channel"}

// deliveryConfirmationTimeout bounds a synchronous channel send, including
// rate-limit waits and retries. Cron owns the outer job timeout; this is a
// last-resort bound for a channel that never returns.
const deliveryConfirmationTimeout = 2 * time.Minute

// RecordDelivered appends a message the user has just seen in channel:chatID
// to the history of the conversation behind that chat. Without it, text sent
// from another session (a cron job, the message tool aimed at another chat) is
// missing from the chat's own history, and its agent cannot make sense of the
// user's reply.
//
// The destination is the session an inbound message from that chat would use,
// found by key rather than by address. Nothing is written when that is the
// producer's own session (its turn already holds the text), when the chat has
// no stored conversation, or when a turn is running on it: an append there
// could land between a tool call and its result.
func (al *AgentLoop) RecordDelivered(ctx context.Context, producerKey, channel, chatID, content string) {
	content = strings.TrimSpace(content)
	if content == "" || channel == "" || chatID == "" || constants.IsInternalChannel(channel) {
		return
	}
	for _, chatType := range destinationChatTypes {
		msg := bus.InboundMessage{Context: bus.InboundContext{
			Channel:  channel,
			ChatID:   chatID,
			ChatType: chatType,
			SenderID: chatID,
		}}
		route, agent, err := al.resolveMessageRoute(msg)
		if err != nil {
			return
		}
		key := al.allocateRouteSession(route, msg).SessionKey
		if key == producerKey {
			return
		}
		// The store can say whether a conversation exists; without that the
		// chat type cannot be told apart, so nothing is recorded.
		store, ok := agent.Sessions.(session.MetadataAwareSessionStore)
		if !ok || store.GetSessionScope(key) == nil {
			continue
		}
		if al.getActiveTurnState(key) != nil {
			logger.DebugCF("agent", "Skipped recording delivered message (turn running)",
				map[string]any{"session_key": key})
			return
		}
		delivered := providers.Message{Role: "assistant", Content: content}
		if err := agent.Sessions.AddFullMessage(ctx, key, delivered); err != nil {
			warnSessionStoreError(key, "record delivered message", err)
			return
		}
		if al.contextManager != nil {
			if err := al.contextManager.Ingest(ctx, &IngestRequest{SessionKey: key, Message: delivered}); err != nil {
				logger.WarnCF("agent", "Context manager ingest failed", map[string]any{
					"session_key": key,
					"error":       err.Error(),
				})
			}
		}
		return
	}
}

// PublishResponseIfNeeded publishes a response unless the message tool already
// delivered to the same chat during this round. It is the default path for
// non-interactive turns (cron, CLI) where a synchronous tool result may be the
// only delivery. A published response is also recorded in the destination
// chat's history (see RecordDelivered), since these turns run in their own
// session.
func (al *AgentLoop) PublishResponseIfNeeded(ctx context.Context, channel, chatID, sessionKey, response string) {
	published := al.publishResponseIfNeeded(
		ctx,
		nil,
		channel,
		chatID,
		sessionKey,
		response,
		al.latestAssistantUsage(ctx, sessionKey, response),
		publishResponseOptions{},
	)
	if published {
		al.RecordDelivered(ctx, sessionKey, channel, chatID, response)
	}
}

// PublishResponseForInbound publishes the terminal reply of an interactive
// turn, threading it to the originating message when the inbound context
// provides one. A progress update sent through the message tool earlier in the
// turn must not suppress the actual answer, so this path bypasses message-tool
// suppression.
func (al *AgentLoop) PublishResponseForInbound(
	ctx context.Context,
	inbound *bus.InboundContext,
	channel, chatID, sessionKey, response string,
) bool {
	return al.publishFinalResponseForInbound(ctx, inbound, channel, chatID, sessionKey, response)
}

func (al *AgentLoop) publishFinalResponseForInbound(
	ctx context.Context,
	inbound *bus.InboundContext,
	channel, chatID, sessionKey, response string,
) bool {
	return al.publishResponseIfNeeded(
		ctx,
		inbound,
		channel,
		chatID,
		sessionKey,
		response,
		al.latestAssistantUsage(ctx, sessionKey, response),
		publishResponseOptions{skipMessageToolSuppression: true},
	)
}

// DeliverResponse is PublishResponseIfNeeded for callers that must know the
// reply reached the destination, not just the outbound bus (a cron run must
// not report "ok" when the channel send failed).
func (al *AgentLoop) DeliverResponse(ctx context.Context, channel, chatID, sessionKey, response string) error {
	published, err := al.deliverResponse(
		ctx, nil, channel, chatID, sessionKey, response,
		al.latestAssistantUsage(ctx, sessionKey, response),
		publishResponseOptions{synchronous: true},
	)
	if published {
		al.RecordDelivered(ctx, sessionKey, channel, chatID, response)
	}
	return err
}

// DeliverMessage sends a command job result to channel:chat and reports the
// channel error when the message could not be delivered.
func (al *AgentLoop) DeliverMessage(ctx context.Context, channel, chatID, content string) error {
	return al.sendOutbound(ctx, bus.OutboundMessage{
		Channel: channel,
		ChatID:  chatID,
		Context: bus.NewOutboundContext(channel, chatID, ""),
		Content: content,
	})
}

// sendOutbound prefers the channel manager's synchronous send path, which
// reports whether the channel accepted the message. Without a manager it falls
// back to the bus, where only a hand-off failure can be observed.
func (al *AgentLoop) sendOutbound(ctx context.Context, msg bus.OutboundMessage) error {
	msg = bus.NormalizeOutboundMessage(msg)
	if al.channelManager != nil && msg.Channel != "" && !constants.IsInternalChannel(msg.Channel) {
		// The bus applies redaction on PublishOutbound; keep the synchronous
		// path from bypassing that boundary.
		msg.Content = redact.Content(msg.Content)
		return al.channelManager.SendMessage(ctx, msg)
	}
	return al.bus.PublishOutbound(ctx, msg)
}

func (al *AgentLoop) publishResponseIfNeeded(
	ctx context.Context,
	inbound *bus.InboundContext,
	channel, chatID, sessionKey, response string,
	usage *bus.TokenUsage,
	opts publishResponseOptions,
) bool {
	published, err := al.deliverResponse(ctx, inbound, channel, chatID, sessionKey, response, usage, opts)
	if err != nil {
		// A reply that never reached the bus used to vanish without a trace.
		// Log it so silent turns stay diagnosable.
		logger.WarnCF("agent", "Failed to publish outbound response", map[string]any{
			"channel":     channel,
			"chat_id":     chatID,
			"content_len": len(response),
			"error":       err.Error(),
		})
	}
	return published
}

// deliverResponse reports whether response was handed to the bus; a nil error
// with false means it was intentionally suppressed.
func (al *AgentLoop) deliverResponse(
	ctx context.Context,
	inbound *bus.InboundContext,
	channel, chatID, sessionKey, response string,
	usage *bus.TokenUsage,
	opts publishResponseOptions,
) (bool, error) {
	if response == "" {
		return false, nil
	}

	alreadySentToSameChat := false
	if !opts.skipMessageToolSuppression {
		defaultAgent := al.GetRegistry().GetDefaultAgent()
		if defaultAgent != nil {
			if tool, ok := defaultAgent.Tools.Get("message"); ok {
				if mt, ok := tool.(*integrationtools.MessageTool); ok {
					alreadySentToSameChat = mt.HasSentTo(sessionKey, channel, chatID)
				}
			}
		}
	}

	if alreadySentToSameChat {
		if al.channelManager != nil && channel != "" && chatID != "" {
			dismissCtx, dismissCancel := context.WithTimeout(ctx, 5*time.Second)
			al.channelManager.DismissToolFeedback(
				dismissCtx,
				channel,
				chatID,
				nil,
			)
			dismissCancel()
		}
		logger.DebugCF(
			"agent",
			"Skipped outbound (message tool already sent to same chat)",
			map[string]any{"channel": channel, "chat_id": chatID},
		)
		return false, nil
	}

	msg := bus.OutboundMessage{
		Context:    outboundContextFromInbound(inbound, channel, chatID, ""),
		SessionKey: sessionKey,
		Content:    response,
		Usage:      usage,
	}
	if sessionKey != "" {
		msg.ContextUsage, _ = al.currentContextUsage(al.agentForSession(sessionKey), sessionKey)
	}
	markFinalOutbound(&msg)
	if opts.outboundError != nil {
		cloned := *opts.outboundError
		msg.Error = &cloned
	}

	// A failure notice is often produced while the parent context is already
	// being torn down (provider timeout, shutdown). Detach from cancellation so
	// the notice still reaches the bus, but keep a bounded deadline so a stuck
	// bus cannot leak this goroutine.
	pubCtx := ctx
	if opts.surviveCanceledContext {
		pubCtx = context.WithoutCancel(ctx)
	}
	var pubCancel context.CancelFunc
	if opts.synchronous {
		// A channel send may spend time in rate limiting and retries. The
		// caller (cron) bounds the whole run; this is only a safety net.
		pubCtx, pubCancel = context.WithTimeout(pubCtx, deliveryConfirmationTimeout)
	} else {
		pubCtx, pubCancel = context.WithTimeout(pubCtx, 10*time.Second)
	}
	defer pubCancel()

	var err error
	if opts.synchronous {
		err = al.sendOutbound(pubCtx, msg)
	} else {
		err = al.bus.PublishOutbound(pubCtx, msg)
	}
	if err != nil {
		return false, err
	}
	logger.InfoCF("agent", "Published outbound response",
		map[string]any{
			"channel":     channel,
			"chat_id":     chatID,
			"content_len": len(response),
		})
	return true, nil
}

// latestAssistantUsage returns the usage attached to the persisted assistant
// reply that matches response. Matching on content prevents command replies,
// stop messages, and errors from picking up stale usage from an earlier turn.
func (al *AgentLoop) latestAssistantUsage(
	ctx context.Context,
	sessionKey, response string,
) *bus.TokenUsage {
	if sessionKey == "" || strings.TrimSpace(response) == "" {
		return nil
	}
	agent := al.agentForSession(sessionKey)
	if agent == nil || agent.Sessions == nil {
		return nil
	}
	history, err := agent.Sessions.GetHistory(ctx, sessionKey)
	if err != nil {
		warnSessionStoreError(sessionKey, "read assistant usage", err)
		return nil
	}
	for i := len(history) - 1; i >= 0; i-- {
		msg := history[i]
		if msg.Role != "assistant" {
			continue
		}
		if strings.TrimSpace(msg.Content) != strings.TrimSpace(response) {
			return nil
		}
		return msg.Usage.TokenUsage()
	}
	return nil
}

func (al *AgentLoop) targetReasoningChannelID(channelName string) (chatID string) {
	if al.channelManager == nil {
		return ""
	}
	if ch, ok := al.channelManager.GetChannel(channelName); ok {
		return ch.ReasoningChannelID()
	}
	return ""
}

func (al *AgentLoop) publishPicoReasoning(
	ctx context.Context,
	reasoningContent, chatID, sessionKey, modelName string,
) {
	if reasoningContent == "" || chatID == "" {
		return
	}

	if ctx.Err() != nil {
		return
	}

	pubCtx, pubCancel := context.WithTimeout(ctx, 5*time.Second)
	defer pubCancel()

	raw := map[string]string{metadataKeyMessageKind: messageKindThought}
	if trimmedModelName := strings.TrimSpace(modelName); trimmedModelName != "" {
		raw["model_name"] = trimmedModelName
	}

	if err := al.bus.PublishOutbound(pubCtx, bus.OutboundMessage{
		Context: bus.InboundContext{
			Channel: "pico",
			ChatID:  chatID,
			Raw:     raw,
		},
		SessionKey: sessionKey,
		Content:    reasoningContent,
	}); err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
			errors.Is(err, bus.ErrBusClosed) {
			logger.DebugCF("agent", "Pico reasoning publish skipped (timeout/cancel)", map[string]any{
				"channel": "pico",
				"error":   err.Error(),
			})
		} else {
			logger.WarnCF("agent", "Failed to publish pico reasoning (best-effort)", map[string]any{
				"channel": "pico",
				"error":   err.Error(),
			})
		}
	}
}

func (al *AgentLoop) publishPicoToolCallInterim(
	ctx context.Context,
	ts *turnState,
	modelName string,
	reasoningContent string,
	content string,
	toolCalls []providers.ToolCall,
) {
	if ts == nil || ts.chatID == "" || al == nil || al.bus == nil {
		return
	}

	if strings.TrimSpace(reasoningContent) != "" {
		pubCtx, pubCancel := context.WithTimeout(ctx, 3*time.Second)
		err := al.bus.PublishOutbound(
			pubCtx,
			outboundMessageForTurnWithOptions(
				ts,
				reasoningContent,
				outboundTurnMessageOptions{
					kind:      messageKindThought,
					modelName: modelName,
				},
			),
		)
		pubCancel()
		if err != nil && !errors.Is(err, context.DeadlineExceeded) &&
			!errors.Is(err, context.Canceled) &&
			!errors.Is(err, bus.ErrBusClosed) {
			logger.WarnCF("agent", "Failed to publish pico reasoning", map[string]any{
				"channel": ts.channel,
				"chat_id": ts.chatID,
				"error":   err.Error(),
			})
		}
	}

	if !ts.opts.AllowInterimPicoPublish {
		return
	}

	visibleToolCalls := utils.BuildVisibleToolCalls(
		toolCalls,
		al.cfg.Agents.Defaults.GetToolFeedbackMaxArgsLength(),
	)
	duplicateToolCallContent := len(visibleToolCalls) > 0 &&
		utils.ToolCallExplanationDuplicatesContent(content, toolCalls)

	if strings.TrimSpace(content) != "" && !duplicateToolCallContent {
		pubCtx, pubCancel := context.WithTimeout(ctx, 3*time.Second)
		err := al.bus.PublishOutbound(
			pubCtx,
			outboundMessageForTurnWithOptions(ts, content, outboundTurnMessageOptions{
				modelName: modelName,
			}),
		)
		pubCancel()
		if err != nil && !errors.Is(err, context.DeadlineExceeded) &&
			!errors.Is(err, context.Canceled) &&
			!errors.Is(err, bus.ErrBusClosed) {
			logger.WarnCF("agent", "Failed to publish pico interim assistant content", map[string]any{
				"channel": ts.channel,
				"chat_id": ts.chatID,
				"error":   err.Error(),
			})
		}
	}

	if len(visibleToolCalls) == 0 {
		return
	}

	msg, err := buildPicoToolCallsMessage(
		outboundMessageForTurnWithOptions(ts, "", outboundTurnMessageOptions{
			modelName: modelName,
		}),
		visibleToolCalls,
	)
	if err != nil {
		logger.WarnCF("agent", "Failed to serialize pico tool calls", map[string]any{
			"channel": ts.channel,
			"chat_id": ts.chatID,
			"error":   err.Error(),
		})
		return
	}

	if err := publishOutboundToolActivity(ctx, al, msg); err != nil &&
		!errors.Is(err, context.DeadlineExceeded) &&
		!errors.Is(err, context.Canceled) &&
		!errors.Is(err, bus.ErrBusClosed) {
		logger.WarnCF("agent", "Failed to publish pico tool calls", map[string]any{
			"channel": ts.channel,
			"chat_id": ts.chatID,
			"error":   err.Error(),
		})
	}
}

func (al *AgentLoop) publishPicoToolResult(
	ctx context.Context,
	ts *turnState,
	toolCallID, output string,
) {
	al.publishPicoToolResultWithOptions(ctx, ts, toolCallID, output, false)
}

// publishPicoLiveToolResult publishes a partial output snapshot. Unlike the
// final result, a missing UI connection is expected (the user may have closed
// the tab) and must not log a warning for every snapshot.
func (al *AgentLoop) publishPicoLiveToolResult(
	ctx context.Context,
	ts *turnState,
	toolCallID, output string,
) {
	al.publishPicoToolResultWithOptions(ctx, ts, toolCallID, output, true)
}

func (al *AgentLoop) publishPicoToolResultWithOptions(
	ctx context.Context,
	ts *turnState,
	toolCallID, output string,
	live bool,
) {
	if al == nil || al.bus == nil || ts == nil || ts.channel != "pico" ||
		!ts.opts.AllowInterimPicoPublish || strings.TrimSpace(toolCallID) == "" {
		return
	}

	msg := buildPicoToolResultMessage(
		outboundMessageForTurn(ts, ""),
		toolCallID,
		output,
	)
	if err := publishOutboundToolActivity(ctx, al, msg); err != nil &&
		!errors.Is(err, context.DeadlineExceeded) &&
		!errors.Is(err, context.Canceled) &&
		!errors.Is(err, bus.ErrBusClosed) &&
		!(live && errors.Is(err, channels.ErrSendFailed)) {
		logger.WarnCF("agent", "Failed to publish pico tool result", map[string]any{
			"channel":      ts.channel,
			"chat_id":      ts.chatID,
			"tool_call_id": toolCallID,
			"error":        err.Error(),
		})
	}
}

func (al *AgentLoop) handleReasoning(
	ctx context.Context,
	reasoningContent, channelName, channelID string,
) {
	if reasoningContent == "" || channelName == "" || channelID == "" {
		return
	}

	// Check context cancellation before attempting to publish,
	// since PublishOutbound's select may race between send and ctx.Done().
	if ctx.Err() != nil {
		return
	}

	// Use a short timeout so the goroutine does not block indefinitely when
	// the outbound bus is full.  Reasoning output is best-effort; dropping it
	// is acceptable to avoid goroutine accumulation.
	pubCtx, pubCancel := context.WithTimeout(ctx, 5*time.Second)
	defer pubCancel()

	if err := al.bus.PublishOutbound(pubCtx, bus.OutboundMessage{
		Context: bus.NewOutboundContext(channelName, channelID, ""),
		Content: reasoningContent,
	}); err != nil {
		// Treat context.DeadlineExceeded / context.Canceled as expected
		// (bus full under load, or parent canceled).  Check the error
		// itself rather than ctx.Err(), because pubCtx may time out
		// (5 s) while the parent ctx is still active.
		// Also treat ErrBusClosed as expected — it occurs during normal
		// shutdown when the bus is closed before all goroutines finish.
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
			errors.Is(err, bus.ErrBusClosed) {
			logger.DebugCF("agent", "Reasoning publish skipped (timeout/cancel)", map[string]any{
				"channel": channelName,
				"error":   err.Error(),
			})
		} else {
			logger.WarnCF("agent", "Failed to publish reasoning (best-effort)", map[string]any{
				"channel": channelName,
				"error":   err.Error(),
			})
		}
	}
}
