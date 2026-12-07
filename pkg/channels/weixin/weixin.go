package weixin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/channels"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/identity"
	"github.com/sipeed/picoclaw/pkg/logger"
	"github.com/sipeed/picoclaw/pkg/plugins/channelwasm"
	"github.com/sipeed/picoclaw/pkg/utils"
)

const weixinMediaHTTPTimeout = 30 * time.Second

// WeixinChannel is the Weixin channel implementation over Tencent iLink REST API.
type WeixinChannel struct {
	*channels.BaseChannel
	api         *ApiClient
	mediaClient *http.Client
	config      *config.WeixinSettings
	pollMu      sync.Mutex
	cancel      context.CancelFunc
	pollDone    chan struct{}
	bus         *bus.MessageBus
	// contextTokens stores the last context_token per user (from_user_id → context_token).
	// This is required by the iLink API to associate replies with the right chat session.
	contextTokens sync.Map
	typingMu      sync.Mutex
	typingCache   map[string]typingTicketCacheEntry
	pauseMu       sync.Mutex
	pauseUntil    time.Time

	// replies counts the messages sent to each user since their last inbound
	// message, so tool feedback cannot use up the iLink reply allowance.
	replies replyBudget
}

func init() {
	channels.RegisterSafeFactoryFull(config.ChannelWeixin, newConfiguredWeixinChannel)
}

func newConfiguredWeixinChannel(
	cfg *config.Config,
	bc *config.Channel,
	settings *config.WeixinSettings,
	b *bus.MessageBus,
) (channels.Channel, error) {
	pkg, err := channelwasm.FindEnabled(cfg.Plugins, cfg.WorkspacePath(), config.ChannelWeixin)
	if errors.Is(err, channelwasm.ErrNotEnabled) {
		return NewWeixinChannel(bc, settings, b)
	}
	if err != nil {
		return nil, err
	}
	return newWasmWeixinChannel(bc, settings, b, pkg), nil
}

// NeedsReload enables an explicit switch to a Wasm package without a channel
// settings change. A broken explicit selection is reported by the factory.
func (c *WeixinChannel) NeedsReload(cfg *config.Config) bool {
	_, err := channelwasm.FindEnabled(cfg.Plugins, cfg.WorkspacePath(), config.ChannelWeixin)
	return !errors.Is(err, channelwasm.ErrNotEnabled)
}

// NewWeixinChannel creates a new WeixinChannel from config.
func NewWeixinChannel(
	bc *config.Channel,
	cfg *config.WeixinSettings,
	messageBus *bus.MessageBus,
) (*WeixinChannel, error) {
	api, err := NewApiClient(cfg.BaseURL, cfg.Token.String(), cfg.Proxy)
	if err != nil {
		return nil, fmt.Errorf("weixin: failed to create API client: %w", err)
	}

	mediaClient, err := utils.CreateSafeHTTPClient(utils.SafeHTTPClientOptions{
		ProxyURL: cfg.Proxy,
		Timeout:  weixinMediaHTTPTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("weixin: failed to create media http client: %w", err)
	}

	base := channels.NewBaseChannel(
		bc.Name(),
		cfg,
		messageBus,
		bc.AllowFrom,
		channels.WithMaxMessageLength(4000),
		channels.WithReasoningChannelID(bc.ReasoningChannelID),
	)

	return &WeixinChannel{
		BaseChannel: base,
		api:         api,
		mediaClient: mediaClient,
		config:      cfg,
		bus:         messageBus,
		typingCache: make(map[string]typingTicketCacheEntry),
	}, nil
}

func (c *WeixinChannel) Start(ctx context.Context) error {
	c.pollMu.Lock()
	defer c.pollMu.Unlock()
	if c.pollDone != nil {
		select {
		case <-c.pollDone:
		default:
			return errors.New("Weixin polling is already running or stopping")
		}
	}
	release, err := acquireWeixinPoll(c.config)
	if err != nil {
		return err
	}
	delivery := newWeixinDeliveryState(c.config)
	checkpoint, pending, err := delivery.openNative(ctx)
	if err != nil {
		release()
		return err
	}
	logger.InfoC("weixin", "Starting Weixin channel")
	runCtx, cancel := context.WithCancel(ctx)
	c.cancel = cancel
	done := make(chan struct{})
	c.pollDone = done
	c.contextTokens.Clear()
	for userID, token := range checkpoint.Contexts {
		c.contextTokens.Store(userID, token)
	}
	c.SetRunning(true)
	go func() {
		defer close(done)
		defer release()
		defer c.SetRunning(false)
		if pending != nil {
			err := dispatchWeixinInbox(runCtx, pending, c.BaseChannel, c.replies.reset, false)
			_ = pending.Close()
			if err != nil {
				if runCtx.Err() == nil {
					logger.ErrorC("weixin", "Could not resume the pending Weixin inbox")
				}
				return
			}
			checkpoint.PendingWasm = false
			if err := delivery.save(checkpoint); err != nil {
				logger.ErrorC("weixin", "Could not finish the Weixin inbox handoff")
				return
			}
		}
		c.pollLoop(runCtx, delivery, checkpoint)
	}()
	logger.InfoC("weixin", "Weixin channel started")
	return nil
}

func (c *WeixinChannel) Stop(ctx context.Context) error {
	logger.InfoC("weixin", "Stopping Weixin channel")
	c.pollMu.Lock()
	c.SetRunning(false)
	done := c.pollDone
	if c.cancel != nil {
		c.cancel()
	}
	c.pollMu.Unlock()
	return waitWeixinStop(ctx, done)
}

// pollLoop is the long-poll receive loop. It runs until ctx is canceled.
func (c *WeixinChannel) pollLoop(ctx context.Context, delivery weixinDeliveryState, checkpoint weixinCheckpoint) {
	const (
		defaultPollTimeoutMs = 35_000
		retryDelay           = 2 * time.Second
		backoffDelay         = 30 * time.Second
		maxConsecutiveFails  = 3
	)

	consecutiveFails := 0
	nextTimeoutMs := defaultPollTimeoutMs

	for {
		select {
		case <-ctx.Done():
			logger.InfoC("weixin", "Weixin poll loop stopped")
			return
		default:
		}

		if err := c.waitWhileSessionPaused(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}

		// Build a context with timeout slightly longer than the long-poll
		pollCtx, pollCancel := context.WithTimeout(ctx, time.Duration(nextTimeoutMs+5000)*time.Millisecond)

		resp, err := c.api.GetUpdates(pollCtx, GetUpdatesReq{
			GetUpdatesBuf: checkpoint.Cursor,
		})
		pollCancel()

		if err != nil {
			// Check if we're shutting down
			if ctx.Err() != nil {
				return
			}

			consecutiveFails++
			logger.WarnCF("weixin", "getUpdates failed", map[string]any{
				"error":   err.Error(),
				"attempt": consecutiveFails,
			})

			if consecutiveFails >= maxConsecutiveFails {
				logger.ErrorCF("weixin", "Too many consecutive failures, backing off", map[string]any{
					"duration": backoffDelay,
				})
				consecutiveFails = 0
				select {
				case <-ctx.Done():
					return
				case <-time.After(backoffDelay):
				}
			} else {
				select {
				case <-ctx.Done():
					return
				case <-time.After(retryDelay):
				}
			}
			continue
		}

		if ctx.Err() != nil {
			return
		}
		if isSessionExpiredStatus(resp.Ret, resp.Errcode) {
			remaining := c.pauseSession("getupdates", resp.Ret, resp.Errcode, resp.Errmsg)
			select {
			case <-ctx.Done():
				return
			case <-time.After(remaining):
			}
			continue
		}

		if resp.Errcode != 0 || resp.Ret != 0 {
			consecutiveFails++
			logger.ErrorCF("weixin", "getUpdates API error", map[string]any{
				"ret":     resp.Ret,
				"errcode": resp.Errcode,
				"errmsg":  resp.Errmsg,
			})
			select {
			case <-ctx.Done():
				return
			case <-time.After(retryDelay):
			}
			continue
		}

		consecutiveFails = 0

		// Update the long-poll timeout from server hint
		if resp.LongpollingTimeoutMs > 0 {
			nextTimeoutMs = resp.LongpollingTimeoutMs
		}

		// Do not advance past an inbox page if cancellation interrupted its
		// delivery. A partially accepted page can replay after restart.
		for _, msg := range resp.Msgs {
			if ctx.Err() != nil {
				return
			}
			if err := c.handleInboundMessage(ctx, msg); err != nil {
				if ctx.Err() == nil {
					logger.ErrorC("weixin", "Could not finish dispatching the native Weixin poll page")
				}
				return
			}
		}
		if c.updateCheckpoint(&checkpoint, resp) {
			if err := delivery.save(checkpoint); err != nil {
				logger.ErrorC("weixin", "Could not commit the native Weixin poll checkpoint")
				return
			}
		}
	}
}

func (c *WeixinChannel) updateCheckpoint(checkpoint *weixinCheckpoint, response *GetUpdatesResp) bool {
	changed := response.GetUpdatesBuf != "" && checkpoint.Cursor != response.GetUpdatesBuf
	if changed {
		checkpoint.Cursor = response.GetUpdatesBuf
	}
	for _, message := range response.Msgs {
		value, ok := c.contextTokens.Load(message.FromUserID)
		if !ok {
			continue
		}
		token := value.(string)
		if checkpoint.Contexts == nil {
			checkpoint.Contexts = make(map[string]string)
		}
		if checkpoint.Contexts[message.FromUserID] != token {
			checkpoint.Contexts[message.FromUserID] = token
			changed = true
		}
	}
	return changed
}

// handleInboundMessage converts a WeixinMessage to a bus.InboundMessage.
func (c *WeixinChannel) handleInboundMessage(ctx context.Context, msg WeixinMessage) error {
	fromUserID := msg.FromUserID
	if fromUserID == "" {
		return nil
	}
	// iLink grants a fresh reply allowance for every inbound message.
	c.replies.reset(fromUserID)

	messageID := msg.ClientID
	if messageID == "" {
		messageID = uuid.New().String()
	}

	parts := inboundTextParts(msg)
	var mediaRefs []string
	if mediaItem := selectInboundMediaItem(msg); mediaItem != nil {
		ref, err := c.downloadMediaFromItem(ctx, fromUserID, messageID, mediaItem)
		if err != nil {
			logger.ErrorCF("weixin", "Failed to download inbound media", map[string]any{
				"from_user_id": fromUserID,
				"message_id":   messageID,
				"type":         mediaItem.Type,
				"error":        err.Error(),
			})
		} else if ref != "" {
			mediaRefs = append(mediaRefs, ref)
		}
	}

	content := strings.Join(parts, "\n")
	if content == "" && len(mediaRefs) == 0 {
		return nil
	}

	sender := bus.SenderInfo{
		Platform:    "weixin",
		PlatformID:  fromUserID,
		CanonicalID: identity.BuildCanonicalID("weixin", fromUserID),
		Username:    fromUserID,
		DisplayName: fromUserID,
	}

	if !c.IsAllowedSender(sender) {
		logger.DebugCF("weixin", "Message rejected by allowlist", map[string]any{
			"from_user_id": fromUserID,
		})
		return nil
	}

	metadata := map[string]string{
		"from_user_id": fromUserID,
		"session_id":   msg.SessionID,
	}

	logger.DebugCF("weixin", "Received message", map[string]any{
		"from_user_id": fromUserID,
		"content_len":  len(content),
		"media_count":  len(mediaRefs),
	})

	// Store context_token for outbound reply association
	if msg.ContextToken != "" {
		c.contextTokens.Store(fromUserID, msg.ContextToken)
	}

	inboundCtx := bus.InboundContext{
		Channel:   "weixin",
		ChatID:    fromUserID,
		ChatType:  "direct",
		SenderID:  fromUserID,
		MessageID: messageID,
		Raw:       metadata,
	}
	return c.HandleInboundContext(ctx, fromUserID, content, mediaRefs, inboundCtx, sender)
}

func inboundTextParts(msg WeixinMessage) []string {
	var parts []string
	for _, item := range msg.ItemList {
		switch item.Type {
		case MessageItemTypeText:
			if item.TextItem != nil && item.TextItem.Text != "" {
				parts = append(parts, item.TextItem.Text)
			}
		case MessageItemTypeVoice:
			if item.VoiceItem != nil && item.VoiceItem.Text != "" {
				// Use the server's voice transcription when available.
				parts = append(parts, item.VoiceItem.Text)
			} else {
				parts = append(parts, "[audio]")
			}
		case MessageItemTypeImage:
			parts = append(parts, "[image]")
		case MessageItemTypeFile:
			if item.FileItem != nil && item.FileItem.FileName != "" {
				parts = append(parts, fmt.Sprintf("[file: %s]", item.FileItem.FileName))
			} else {
				parts = append(parts, "[file]")
			}
		case MessageItemTypeVideo:
			parts = append(parts, "[video]")
		}
	}
	return parts
}

// Send implements channels.Channel by sending a text message to the WeChat user.
func (c *WeixinChannel) Send(ctx context.Context, msg bus.OutboundMessage) ([]string, error) {
	if !c.IsRunning() {
		return nil, channels.ErrNotRunning
	}
	if err := c.ensureSessionActive(); err != nil {
		return nil, err
	}

	if msg.Content == "" {
		return nil, nil
	}

	// We need a context_token to send a reply. It should be stored in the conversation metadata.
	// The chat_id is the weixin user_id (from_user_id).
	toUserID := msg.ChatID

	// Retrieve context_token from our per-user map (stored on last inbound)
	contextToken := ""
	if ct, ok := c.contextTokens.Load(toUserID); ok {
		contextToken, _ = ct.(string)
	}

	// If we don't have a context token for this user, we cannot send a valid reply.
	// Treat this as a non-temporary error so the manager doesn't keep retrying.
	if contextToken == "" {
		logger.ErrorCF("weixin", "Missing context token, cannot send message", map[string]any{
			"to_user_id": toUserID,
		})
		return nil, fmt.Errorf("weixin send: %w: missing context token for chat %s", channels.ErrSendFailed, toUserID)
	}

	text := msg.Content
	if isToolFeedback(msg) {
		switch c.replies.nextToolFeedback(toUserID) {
		case toolFeedbackSend:
		case toolFeedbackSendNotice:
			logger.InfoCF("weixin", "Pausing tool feedback to keep replies for the final answer", map[string]any{
				"to_user_id": toUserID,
				"sent":       c.replies.sentTo(toUserID),
			})
			text = toolFeedbackPausedNotice
		case toolFeedbackSkip:
			logger.DebugCF("weixin", "Skipping tool feedback to keep replies for the final answer", map[string]any{
				"to_user_id": toUserID,
			})
			return nil, nil
		}
	}

	if err := c.sendTextMessage(ctx, toUserID, contextToken, text); err != nil {
		logger.ErrorCF("weixin", "Failed to send message", map[string]any{
			"to_user_id": toUserID,
			"error":      err.Error(),
		})
		// iLink rejected the message (or the session is paused): resending the
		// same message cannot succeed, so don't let the manager retry it.
		if c.sendFailureIsPermanent(err) {
			return nil, fmt.Errorf("weixin send: %w", channels.ErrSendFailed)
		}
		return nil, fmt.Errorf("weixin send: %w", channels.ErrTemporary)
	}

	return nil, nil
}
