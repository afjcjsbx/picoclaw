package weixin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/channels"
	"github.com/sipeed/picoclaw/pkg/channels/wasmstate"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/identity"
	"github.com/sipeed/picoclaw/pkg/logger"
	"github.com/sipeed/picoclaw/pkg/plugins/channelwasm"
)

// Both native and Wasm pollers use this lease. Hold it until the old polling
// goroutine exits, even if Stop returns early to a canceled caller.
var weixinPollers = struct {
	sync.Mutex
	keys map[string]bool
}{keys: make(map[string]bool)}

func acquireWeixinPoll(settings *config.WeixinSettings) (func(), error) {
	credential := sha256.Sum256([]byte(strings.TrimSpace(settings.Token.String())))
	keys := []string{"credential:" + hex.EncodeToString(credential[:])}
	if account := strings.TrimSpace(settings.AccountID); account != "" {
		keys = append(keys, "account:"+account)
	}
	weixinPollers.Lock()
	for _, key := range keys {
		if weixinPollers.keys[key] {
			weixinPollers.Unlock()
			return nil, errors.New("Weixin account is already being polled by this gateway")
		}
	}
	for _, key := range keys {
		weixinPollers.keys[key] = true
	}
	weixinPollers.Unlock()

	var unlockFiles []func()
	release := func() {
		for _, unlock := range unlockFiles {
			unlock()
		}
		weixinPollers.Lock()
		defer weixinPollers.Unlock()
		for _, key := range keys {
			delete(weixinPollers.keys, key)
		}
	}
	for _, key := range keys {
		unlock, err := wasmstate.LockPoll(picoclawHomeDir(), config.ChannelWeixin, key)
		if err != nil {
			release()
			return nil, errors.New(
				"could not acquire exclusive Weixin account polling; check the private state directory and other gateways",
			)
		}
		unlockFiles = append(unlockFiles, unlock)
	}
	return release, nil
}

func waitWeixinStop(ctx context.Context, done <-chan struct{}) error {
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type wasmWeixinChannel struct {
	*channels.BaseChannel
	settings  *config.WeixinSettings
	pack      channelwasm.Package
	transport http.RoundTripper // Optional internal transport, set before Start.
	mu        sync.Mutex
	run       *wasmWeixinRun
}

type wasmWeixinRun struct {
	accountID string
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	guest     *channelwasm.Instance
	protocol  *wasmProtocol
	store     *wasmstate.Store
	sends     sync.WaitGroup
	sendSlot  chan struct{}
	replies   replyBudget
}

func newWasmWeixinChannel(
	bc *config.Channel,
	settings *config.WeixinSettings,
	b *bus.MessageBus,
	pkg channelwasm.Package,
) *wasmWeixinChannel {
	return &wasmWeixinChannel{
		BaseChannel: channels.NewBaseChannel(bc.Name(), settings, b, bc.AllowFrom,
			channels.WithMaxMessageLength(4000), channels.WithReasoningChannelID(bc.ReasoningChannelID)),
		settings: settings,
		pack:     pkg,
	}
}

// Reload acquires a newly selected module, even when its package path and the
// rest of the channel configuration remain unchanged.
func (*wasmWeixinChannel) NeedsReload(*config.Config) bool { return true }

func (c *wasmWeixinChannel) Start(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.run != nil {
		select {
		case <-c.run.done:
		default:
			return errors.New("Weixin channel is already running or stopping")
		}
	}
	if strings.TrimSpace(c.settings.Token.String()) == "" {
		return errors.New("Weixin Wasm requires a bound account")
	}
	release, err := acquireWeixinPoll(c.settings)
	if err != nil {
		return err
	}
	run, err := c.openRun(ctx)
	if err != nil {
		release()
		return err
	}
	c.run = run
	c.SetRunning(true)
	go c.runPoller(run, release)
	return nil
}

func (c *wasmWeixinChannel) openRun(ctx context.Context) (*wasmWeixinRun, error) {
	guest, err := channelwasm.Open(ctx, c.pack, channelwasm.Options{})
	if err != nil {
		return nil, fmt.Errorf("open Weixin channel plugin: %w", err)
	}
	protocol, err := newWasmProtocol(guest, c.settings.BaseURL, c.settings.Token.String(), c.settings.Proxy)
	if err != nil {
		_ = guest.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	if c.transport != nil {
		protocol.client.Transport = c.transport
	}
	delivery := newWeixinDeliveryState(c.settings)
	store, err := delivery.openWasm(ctx)
	if err != nil {
		_ = guest.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	runCtx, cancel := context.WithCancel(ctx)
	return &wasmWeixinRun{
		ctx: runCtx, cancel: cancel, done: make(chan struct{}), sendSlot: make(chan struct{}, 1),
		guest: guest, protocol: protocol, store: store, accountID: delivery.account,
	}, nil
}

func (c *wasmWeixinChannel) runPoller(run *wasmWeixinRun, release func()) {
	defer close(run.done)
	defer release()
	c.poll(run)
	c.mu.Lock()
	c.SetRunning(false)
	run.cancel()
	c.mu.Unlock()
	run.sends.Wait()
	_ = run.store.Close()
	_ = run.guest.Close(context.Background())
}

func (c *wasmWeixinChannel) Stop(ctx context.Context) error {
	c.mu.Lock()
	run := c.run
	c.SetRunning(false)
	if run != nil {
		run.cancel()
	}
	c.mu.Unlock()
	if run == nil {
		return nil
	}
	return waitWeixinStop(ctx, run.done)
}

func (c *wasmWeixinChannel) poll(run *wasmWeixinRun) {
	for run.ctx.Err() == nil {
		started := time.Now()
		err := c.pollOnce(run)
		if run.ctx.Err() != nil {
			return
		}
		delay := 250*time.Millisecond - time.Since(started)
		if err != nil {
			delay = 2 * time.Second
			var failure *pluginProtocolError
			if errors.As(err, &failure) && failure.protocol.Reauthenticate {
				logger.WarnC("weixin", "Wasm Weixin session expired; rebind the account to resume polling")
				delay = weixinSessionPauseDuration
			} else {
				logger.WarnC("weixin", "Wasm Weixin poll could not complete")
			}
		}
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-run.ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

func (c *wasmWeixinChannel) pollOnce(run *wasmWeixinRun) error {
	if err := c.dispatchPending(run); err != nil {
		return err
	}
	cursor, err := run.store.Cursor(run.ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(run.ctx, 40*time.Second)
	var batch channelwasm.Batch
	err = run.protocol.step(ctx, channelwasm.OpPoll, map[string]string{
		"base_url": run.protocol.baseURL, "cursor": cursor.Value,
	}, &batch)
	cancel()
	if err != nil {
		return err
	}
	if contextErr := run.ctx.Err(); contextErr != nil {
		return contextErr
	}
	messages, err := c.inboxBatch(batch, cursor.Value)
	if err != nil {
		return err
	}
	next := batch.NextCursor
	if next == "" {
		next = cursor.Value
	}
	if len(messages) != 0 || next != cursor.Value {
		if err := run.store.CommitPoll(run.ctx, cursor, next, messages); err != nil {
			return err
		}
	}
	return c.dispatchPending(run)
}

type weixinInboxText struct {
	SenderID string `json:"sender_id"`
	Text     string `json:"text"`
}

type weixinReplyKey struct {
	chatID, messageID string
}

func (c *wasmWeixinChannel) inboxBatch(batch channelwasm.Batch, cursor string) ([]wasmstate.PollMessage, error) {
	replies := make(map[weixinReplyKey]string, len(batch.ReplyState))
	chatReplies := make(map[string][]string)
	hasMessageReplies := make(map[string]bool)
	for _, reply := range batch.ReplyState {
		if reply.MessageID == "" {
			chatReplies[reply.ChatID] = append(chatReplies[reply.ChatID], reply.ContextToken)
		} else {
			replies[weixinReplyKey{reply.ChatID, reply.MessageID}] = reply.ContextToken
			hasMessageReplies[reply.ChatID] = true
		}
	}
	// An unlabelled token can only be paired in wire order when no
	// candidate is missing its token. Older packages label no entries.
	candidates := make(map[string]int)
	for _, message := range batch.Messages {
		if message.ChatID == message.SenderID && (message.ID == "" || !hasMessageReplies[message.ChatID]) {
			candidates[message.ChatID]++
		}
	}
	for chat, tokens := range chatReplies {
		if len(tokens) != candidates[chat] {
			delete(chatReplies, chat)
		}
	}
	messages := make([]wasmstate.PollMessage, 0, len(batch.Messages))
	idless := make(map[string]int)
	for _, message := range batch.Messages {
		if message.ChatID != message.SenderID || !c.IsAllowedSender(weixinSender(message.SenderID)) {
			continue
		}
		id := weixinKey("message", message.ChatID, message.ID)
		if message.ID == "" {
			// An idless provider message can be recognized within a replay of
			// this cursor. A different cursor exposes no stable provider key.
			key := weixinKey("idless", cursor, message.ChatID, message.Text)
			idless[key]++
			id = weixinKey(key, strconv.Itoa(idless[key]))
		}
		reply := replies[weixinReplyKey{message.ChatID, message.ID}]
		if reply == "" && len(chatReplies[message.ChatID]) > 0 &&
			(message.ID == "" || !hasMessageReplies[message.ChatID]) {
			reply = chatReplies[message.ChatID][0]
			chatReplies[message.ChatID] = chatReplies[message.ChatID][1:]
		}
		payload, err := json.Marshal(weixinInboxText{SenderID: message.SenderID, Text: message.Text})
		if err != nil {
			return nil, err
		}
		messages = append(messages, wasmstate.PollMessage{
			InboxMessage: wasmstate.InboxMessage{ID: id, ChatID: message.ChatID, Payload: payload},
			ReplyContext: []byte(reply),
		})
	}
	return messages, nil
}

func weixinSender(id string) bus.SenderInfo {
	return bus.SenderInfo{
		Platform:    config.ChannelWeixin,
		PlatformID:  id,
		CanonicalID: identity.BuildCanonicalID(config.ChannelWeixin, id),
		Username:    id,
		DisplayName: id,
	}
}

func weixinKey(parts ...string) string {
	hash := sha256.New()
	for _, part := range parts {
		fmt.Fprintf(hash, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func (c *wasmWeixinChannel) dispatchPending(run *wasmWeixinRun) error {
	return dispatchWeixinInbox(run.ctx, run.store, c.BaseChannel, run.replies.reset, true)
}

func dispatchWeixinInbox(
	ctx context.Context,
	store *wasmstate.Store,
	channel *channels.BaseChannel,
	resetReplyBudget func(string),
	perMessageBudget bool,
) error {
	for {
		pending, err := store.Pending(ctx, 100)
		if err != nil || len(pending) == 0 {
			return err
		}
		for _, message := range pending {
			if err := ctx.Err(); err != nil {
				return err
			}
			var payload weixinInboxText
			if err := json.Unmarshal(message.Payload, &payload); err != nil {
				return errors.New("invalid persisted Weixin inbox message")
			}
			sender := weixinSender(payload.SenderID)
			if channel.IsAllowedSender(sender) {
				key := message.ChatID
				if perMessageBudget {
					key = message.ID
				}
				resetReplyBudget(key)
				inbound := bus.InboundContext{
					ChatID: message.ChatID, ChatType: "direct", SenderID: payload.SenderID, MessageID: message.ID,
				}
				if err := channel.HandleInboundContext(
					ctx,
					message.ChatID,
					payload.Text,
					nil,
					inbound,
					sender,
				); err != nil {
					return err
				}
			}
			if err := store.Ack(ctx, message.ID); err != nil {
				return err
			}
		}
	}
}

func (c *wasmWeixinChannel) Send(ctx context.Context, msg bus.OutboundMessage) ([]string, error) {
	c.mu.Lock()
	run := c.run
	if run == nil || !c.IsRunning() || run.ctx.Err() != nil {
		c.mu.Unlock()
		return nil, channels.ErrNotRunning
	}
	run.sends.Add(1)
	c.mu.Unlock()
	defer run.sends.Done()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	stop := context.AfterFunc(run.ctx, cancel)
	defer stop()
	select {
	case run.sendSlot <- struct{}{}:
		defer func() { <-run.sendSlot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := run.ctx.Err(); err != nil {
		return nil, err
	}
	return c.send(ctx, run, bus.NormalizeOutboundMessage(msg))
}

func (c *wasmWeixinChannel) send(ctx context.Context, run *wasmWeixinRun, msg bus.OutboundMessage) ([]string, error) {
	if msg.Content == "" {
		return nil, nil
	}
	if msg.ChatID == "" || (msg.Context.ChatType != "" && msg.Context.ChatType != "direct") ||
		!c.IsAllowedSender(weixinSender(msg.ChatID)) {
		return nil, fmt.Errorf("Weixin Wasm requires an allowed direct chat: %w", channels.ErrSendFailed)
	}
	if msg.DeliveryID == "" {
		msg.DeliveryID = uuid.NewString()
	}
	operation := weixinKey("send", run.accountID, msg.ChatID, msg.DeliveryID)
	attempt, result, err := run.store.BeginSend(ctx, operation)
	if err != nil {
		return nil, fmt.Errorf("reserve Weixin send: %w", channels.ErrTemporary)
	}
	if attempt == nil {
		return weixinSendResult(result)
	}
	result = c.deliverText(ctx, run, msg, operation)
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := attempt.Finish(finishCtx, result); err != nil {
		return nil, fmt.Errorf("Weixin send outcome could not be saved: %w", channels.ErrSendFailed)
	}
	return weixinSendResult(result)
}

func (c *wasmWeixinChannel) deliverText(
	ctx context.Context, run *wasmWeixinRun, msg bus.OutboundMessage, operation string,
) wasmstate.SendResult {
	replyID := msg.Context.MessageID
	if replyID == "" {
		replyID = msg.ReplyToMessageID
	}
	// An explicit reply reference must be known within this chat even
	// when the current inbound message supplies the preferred context.
	if explicit := msg.ReplyToMessageID; explicit != "" && explicit != replyID {
		reply, err := run.store.ReplyContext(ctx, msg.ChatID, explicit)
		if err != nil {
			return wasmstate.SendResult{Status: wasmstate.SendRetryable}
		}
		if len(reply) == 0 {
			return wasmstate.SendResult{Status: wasmstate.SendRejected}
		}
	}
	budgetKey := replyID
	if budgetKey == "" {
		budgetKey = msg.ChatID
	}
	text := msg.Content
	if isToolFeedback(msg) {
		switch run.replies.nextToolFeedback(budgetKey) {
		case toolFeedbackSkip:
			return wasmstate.SendResult{Status: wasmstate.SendSent}
		case toolFeedbackSendNotice:
			text = toolFeedbackPausedNotice
		}
	}
	reply, err := run.store.ReplyContext(ctx, msg.ChatID, replyID)
	if err != nil {
		return wasmstate.SendResult{Status: wasmstate.SendRetryable}
	}
	if len(reply) == 0 {
		return wasmstate.SendResult{Status: wasmstate.SendRejected}
	}
	var sent channelwasm.Sent
	err = run.protocol.step(ctx, channelwasm.OpSendText, map[string]string{
		"base_url": run.protocol.baseURL, "chat_id": msg.ChatID, "text": text,
		"context_token": string(reply), "client_message_id": operation,
	}, &sent)
	if err != nil || ctx.Err() != nil || run.ctx.Err() != nil {
		var failure *pluginProtocolError
		if ctx.Err() == nil && run.ctx.Err() == nil && errors.As(err, &failure) && !failure.protocol.DeliveryUnknown {
			if failure.protocol.Retryable && !failure.protocol.Reauthenticate {
				return wasmstate.SendResult{Status: wasmstate.SendRetryable}
			}
			return wasmstate.SendResult{Status: wasmstate.SendRejected}
		}
		// A consumed but unconfirmed slot still counts toward progress limits.
		run.replies.recordSent(budgetKey)
		return wasmstate.SendResult{Status: wasmstate.SendUnknown}
	}
	run.replies.recordSent(budgetKey)
	result := wasmstate.SendResult{Status: wasmstate.SendSent}
	if sent.MessageID != "" {
		result.MessageIDs = []string{sent.MessageID}
	}
	return result
}

func weixinSendResult(result wasmstate.SendResult) ([]string, error) {
	switch result.Status {
	case wasmstate.SendSent:
		return result.MessageIDs, nil
	case wasmstate.SendRetryable:
		return nil, fmt.Errorf("Weixin send was not delivered: %w", channels.ErrTemporary)
	case wasmstate.SendUnknown:
		return nil, fmt.Errorf("Weixin send receipt unavailable: %w", channels.ErrSendFailed)
	default:
		return nil, fmt.Errorf("Weixin send rejected: %w", channels.ErrSendFailed)
	}
}
