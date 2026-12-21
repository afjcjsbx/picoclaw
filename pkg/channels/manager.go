// PicoClaw - Ultra-lightweight personal AI agent
// Inspired by and based on nanobot: https://github.com/HKUDS/nanobot
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package channels

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/constants"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/health"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/redact"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

const (
	defaultChannelQueueSize = 16
	// defaultChannelPendingSize bounds the per-channel buffer between the shared
	// dispatcher and the worker queue. When a destination saturates, excess
	// messages are dropped instead of blocking dispatch for other channels.
	defaultChannelPendingSize = 256
	defaultRateLimit          = 10 // default 10 msg/s
	maxRetries                = 3
	rateLimitDelay            = 1 * time.Second
	maxRateLimitDelay         = 1 * time.Minute
	baseBackoff               = 500 * time.Millisecond
	maxBackoff                = 8 * time.Second

	// chunkSpacing is the minimum pause between chunks of the same logical
	// message. Without it, a long reply split by the Manager is sent back to
	// back and can trip per-chat platform limits even though the channel-wide
	// rate limiter allows it.
	chunkSpacing = 250 * time.Millisecond

	janitorInterval = 10 * time.Second
	typingStopTTL   = 5 * time.Minute
	placeholderTTL  = 10 * time.Minute

	streamAuxiliaryTombstoneTTL = 30 * time.Second
)

// typingEntry wraps a typing stop function with a creation timestamp for TTL eviction.
type typingEntry struct {
	stop      func()
	createdAt time.Time
}

// reactionEntry wraps a reaction undo function with a creation timestamp for TTL eviction.
type reactionEntry struct {
	undo      func()
	createdAt time.Time
}

// placeholderEntry wraps a placeholder ID with a creation timestamp for TTL eviction.
type placeholderEntry struct {
	id        string
	createdAt time.Time
}

// channelRateConfig maps channel name to per-second rate limit.
var channelRateConfig = map[string]float64{
	"telegram": 20,
	"discord":  1,
	"slack":    1,
	"matrix":   2,
	"line":     10,
	"qq":       5,
	"irc":      2,
}

// channelDrainTimeout bounds how long a removed or replaced channel's
// outbound workers may keep draining their queues. Without a deadline a
// single stuck Send can keep the retirement goroutine alive forever.
var channelDrainTimeout = 10 * time.Second

type channelWorker struct {
	ch              Channel
	queue           chan bus.OutboundMessage
	mediaQueue      chan bus.OutboundMediaMessage
	pendingOutbound *pendingQueue[bus.OutboundMessage]
	pendingMedia    *pendingQueue[bus.OutboundMediaMessage]
	done            chan struct{}
	mediaDone       chan struct{}
	stop            chan struct{} // closed by shutdown; queues are never closed so senders cannot panic
	stopOnce        sync.Once
	// enqueueMu coordinates the direct enqueue fallback (used only when no
	// pending queue is configured) with shutdown, so a send cannot start after
	// the worker has been told to stop.
	enqueueMu sync.RWMutex
	stopping  bool
	ctx       context.Context
	cancel    context.CancelFunc // cancels in-flight sends once a drain exceeds its deadline
	limiter   *rate.Limiter
	pumpWG    sync.WaitGroup
	// pumpsDone is closed after all pending-queue pumps have exited. It is
	// created by startPumps and nil for workers started without pumps.
	pumpsDone      chan struct{}
	onOutboundDrop func(bus.OutboundMessage, error)
	onMediaDrop    func(bus.OutboundMediaMessage, error)
}

// closedSignal is a permanently closed channel used when a worker has no pumps.
var closedSignal = func() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

func (w *channelWorker) pumpsFinished() <-chan struct{} {
	if w.pumpsDone == nil {
		return closedSignal
	}
	return w.pumpsDone
}

// shutdown signals senders and workers to stop. Workers drain what is already
// queued; pending per-channel buffers are discarded and reported per message.
func (w *channelWorker) shutdown() {
	w.stopOnce.Do(func() {
		w.enqueueMu.Lock()
		w.stopping = true
		if w.stop != nil {
			close(w.stop)
		}
		w.enqueueMu.Unlock()
		if w.pendingOutbound != nil {
			for _, msg := range w.pendingOutbound.close() {
				if w.onOutboundDrop != nil {
					w.onOutboundDrop(msg, errPendingQueueClosed)
				}
			}
		}
		if w.pendingMedia != nil {
			for _, msg := range w.pendingMedia.close() {
				if w.onMediaDrop != nil {
					w.onMediaDrop(msg, errPendingQueueClosed)
				}
			}
		}
	})
}

func (w *channelWorker) startPumps(ctx context.Context) {
	done := make(chan struct{})
	w.pumpsDone = done
	pumps := 0
	if w.pendingOutbound != nil {
		pumps++
		w.pumpWG.Add(1)
		go func() {
			defer w.pumpWG.Done()
			pumpPendingQueue(ctx, w.pendingOutbound, w.queue, w.stop, w.onOutboundDrop)
		}()
	}
	if w.pendingMedia != nil {
		pumps++
		w.pumpWG.Add(1)
		go func() {
			defer w.pumpWG.Done()
			pumpPendingQueue(ctx, w.pendingMedia, w.mediaQueue, w.stop, w.onMediaDrop)
		}()
	}
	if pumps == 0 {
		close(done)
		return
	}
	go func() {
		w.pumpWG.Wait()
		close(done)
	}()
}

func (w *channelWorker) enqueueOutbound(msg bus.OutboundMessage) error {
	if w.pendingOutbound != nil {
		return w.pendingOutbound.push(msg)
	}
	// Compatibility for workers constructed directly without the dispatcher
	// buffer: keep the handoff non-blocking and coordinated with shutdown.
	w.enqueueMu.RLock()
	defer w.enqueueMu.RUnlock()
	if w.stopping {
		return errPendingQueueClosed
	}
	select {
	case w.queue <- msg:
		return nil
	default:
		return errPendingQueueFull
	}
}

func (w *channelWorker) enqueueMedia(msg bus.OutboundMediaMessage) error {
	if w.pendingMedia != nil {
		return w.pendingMedia.push(msg)
	}
	w.enqueueMu.RLock()
	defer w.enqueueMu.RUnlock()
	if w.stopping {
		return errPendingQueueClosed
	}
	select {
	case w.mediaQueue <- msg:
		return nil
	default:
		return errPendingQueueFull
	}
}

// forceStop cancels the worker's context, aborting in-flight sends and retry
// waits. Unlike shutdown it does not guarantee that queued messages are sent.
func (w *channelWorker) forceStop() {
	if w.cancel != nil {
		w.cancel()
	}
}

type Manager struct {
	channels      map[string]Channel
	workers       map[string]*channelWorker
	bus           *bus.MessageBus
	runtimeEvents runtimeevents.Bus
	config        atomic.Pointer[config.Config]
	mediaStore    media.MediaStore
	dispatchTask  *asyncTask
	dispatchCtx   context.Context
	mux           *dynamicServeMux
	httpServer    *http.Server
	httpListeners []net.Listener
	ipcOnly       bool
	// lifecycleMu serializes start/stop/reload transitions. Those calls run
	// blocking channel lifecycle methods outside mu, so the manager lock stays
	// available to the outbound dispatchers while they execute.
	lifecycleMu               sync.Mutex
	mu                        sync.RWMutex
	placeholders              sync.Map              // "channel:chatID" → placeholderID (string)
	typingStops               sync.Map              // "channel:chatID" → func()
	reactionUndos             sync.Map              // "channel:chatID" → reactionEntry
	streamActive              sync.Map              // streamSuppressionKey → true (set when streamer.Finalize sent the message)
	streamAuxiliaryTombstones sync.Map              // streamSuppressionKey → time.Time (drops late auxiliary messages after stream final)
	channelConfigs            config.ChannelsConfig // channel name → last-seen config
}

type mediaStoreSetter interface {
	SetMediaStore(s media.MediaStore)
}

// ManagerOption configures a channel Manager.
type ManagerOption func(*Manager)

// WithRuntimeEvents injects the runtime event bus used for channel observations.
func WithRuntimeEvents(eventBus runtimeevents.Bus) ManagerOption {
	return func(m *Manager) {
		m.runtimeEvents = eventBus
	}
}

// ChannelLifecyclePayload describes channel lifecycle runtime events.
type ChannelLifecyclePayload struct {
	Type  string `json:"type,omitempty"`
	Error string `json:"error,omitempty"`
}

// ChannelOutboundPayload describes channel outbound message runtime events.
type ChannelOutboundPayload struct {
	Media            bool     `json:"media,omitempty"`
	ContentLen       int      `json:"content_len,omitempty"`
	MessageIDs       []string `json:"message_ids,omitempty"`
	ReplyToMessageID string   `json:"reply_to_message_id,omitempty"`
	Error            string   `json:"error,omitempty"`
	Retries          int      `json:"retries,omitempty"`
	Reason           string   `json:"reason,omitempty"`
}

// ChannelInboundRateLimitPayload describes a message dropped by the per-sender
// inbound rate limiter.
type ChannelInboundRateLimitPayload struct {
	SenderID          string `json:"sender_id,omitempty"`
	MessagesPerMinute int    `json:"messages_per_minute,omitempty"`
	Burst             int    `json:"burst,omitempty"`
}

type toolFeedbackMessageTracker interface {
	RecordToolFeedbackMessage(chatID, messageID, content string)
	ClearToolFeedbackMessage(chatID string)
}

type toolFeedbackMessageCleaner interface {
	DismissToolFeedbackMessage(ctx context.Context, chatID string)
}

type toolFeedbackMessageTargetResolver interface {
	ToolFeedbackMessageChatID(chatID string, outboundCtx *bus.InboundContext) string
}

type toolFeedbackMessageContentPreparer interface {
	PrepareToolFeedbackMessageContent(content string) string
}

type asyncTask struct {
	cancel context.CancelFunc
}

func outboundMessageChannel(msg bus.OutboundMessage) string {
	return msg.Context.Channel
}

func outboundMessageChatID(msg bus.OutboundMessage) string {
	return msg.ChatID
}

// ToolFeedbackTerminalKey marks a tool-feedback message as a one-shot notice
// (for example a post-turn "conversation summarized" report). Such notices are
// not followed by a final reply, so channels must deliver them as plain
// messages instead of tracking them as a reusable progress card. Leaving them
// tracked makes a later slash-command reply replace an old bubble instead of
// posting a fresh message.
const ToolFeedbackTerminalKey = "tool_feedback_terminal"

// OutboundToolFeedbackIsTerminal reports whether the outbound message is a
// terminal (one-shot) tool-feedback notice.
func OutboundToolFeedbackIsTerminal(msg bus.OutboundMessage) bool {
	if len(msg.Context.Raw) == 0 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(msg.Context.Raw[ToolFeedbackTerminalKey]), "true")
}

func outboundMessageIsToolCalls(msg bus.OutboundMessage) bool {
	if len(msg.Context.Raw) == 0 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(msg.Context.Raw["message_kind"]), "tool_calls")
}

func outboundMessageIsToolResult(msg bus.OutboundMessage) bool {
	if len(msg.Context.Raw) == 0 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(msg.Context.Raw["message_kind"]), "tool_result")
}

func outboundMessageHasAuxiliaryKind(msg bus.OutboundMessage) bool {
	if len(msg.Context.Raw) == 0 {
		return false
	}
	kind := strings.TrimSpace(msg.Context.Raw["message_kind"])
	// Approval prompts are interactive control messages, not stream output, so
	// a finalized stream must not suppress them.
	return kind != "" && !strings.EqualFold(kind, "approval")
}

func outboundMessageIsFinal(msg bus.OutboundMessage) bool {
	if len(msg.Context.Raw) == 0 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(msg.Context.Raw["outbound_kind"]), "final")
}

func outboundMessageBypassesPlaceholderEdit(msg bus.OutboundMessage) bool {
	if len(msg.Context.Raw) == 0 {
		return false
	}
	kind := strings.TrimSpace(msg.Context.Raw["message_kind"])
	return strings.EqualFold(kind, "thought") ||
		strings.EqualFold(kind, "tool_calls") ||
		strings.EqualFold(kind, "tool_result") ||
		strings.EqualFold(kind, "approval")
}

func outboundMessageEditPayload(msg bus.OutboundMessage, content string) map[string]any {
	payload := map[string]any{
		"content": content,
	}
	if len(msg.Context.Raw) == 0 {
		return payload
	}
	if modelName := strings.TrimSpace(msg.Context.Raw["model_name"]); modelName != "" {
		payload["model_name"] = modelName
	}
	if outboundMessageIsFinal(msg) {
		payload["final"] = true
	}
	return payload
}

func outboundMediaChannel(msg bus.OutboundMediaMessage) string {
	return msg.Context.Channel
}

func outboundMediaChatID(msg bus.OutboundMediaMessage) string {
	return msg.ChatID
}

func streamSuppressionKey(channel, chatID, sessionKey string) string {
	key := channel + ":" + chatID
	if strings.TrimSpace(sessionKey) == "" {
		return key
	}
	return key + ":" + sessionKey
}

func trackedToolFeedbackMessageChatID(ch Channel, chatID string, outboundCtx *bus.InboundContext) string {
	if resolver, ok := ch.(toolFeedbackMessageTargetResolver); ok {
		if resolved := strings.TrimSpace(resolver.ToolFeedbackMessageChatID(chatID, outboundCtx)); resolved != "" {
			return resolved
		}
	}
	return strings.TrimSpace(chatID)
}

func dismissTrackedToolFeedbackMessage(
	ctx context.Context,
	ch Channel,
	chatID string,
	outboundCtx *bus.InboundContext,
) {
	trackedChatID := trackedToolFeedbackMessageChatID(ch, chatID, outboundCtx)
	if trackedChatID == "" {
		return
	}
	if cleaner, ok := ch.(toolFeedbackMessageCleaner); ok {
		cleaner.DismissToolFeedbackMessage(ctx, trackedChatID)
		return
	}
	if tracker, ok := ch.(toolFeedbackMessageTracker); ok {
		tracker.ClearToolFeedbackMessage(trackedChatID)
	}
}

func clearTrackedToolFeedbackMessage(
	ch Channel,
	chatID string,
	outboundCtx *bus.InboundContext,
) {
	trackedChatID := trackedToolFeedbackMessageChatID(ch, chatID, outboundCtx)
	if trackedChatID == "" {
		return
	}
	if tracker, ok := ch.(toolFeedbackMessageTracker); ok {
		tracker.ClearToolFeedbackMessage(trackedChatID)
	}
}

// DismissToolFeedback clears any tracked tool feedback animation for the
// given channel/chat. This is called when a turn ends without a final
// response (e.g., ResponseHandled tools) to stop orphaned animation goroutines.
// outboundCtx carries topic/thread info for channels that use scoped tracker
// keys (e.g., Telegram forum topics); may be nil for non-topic channels.
func (m *Manager) DismissToolFeedback(
	ctx context.Context, channelName, chatID string, outboundCtx *bus.InboundContext,
) {
	ch, ok := m.GetChannel(channelName)
	if !ok {
		return
	}
	dismissTrackedToolFeedbackMessage(ctx, ch, chatID, outboundCtx)
}

func prepareToolFeedbackMessageContent(ch Channel, content string) string {
	prepared := strings.TrimSpace(content)
	if prepared == "" {
		return ""
	}
	if preparer, ok := ch.(toolFeedbackMessageContentPreparer); ok {
		if candidate := strings.TrimSpace(preparer.PrepareToolFeedbackMessageContent(prepared)); candidate != "" {
			return candidate
		}
	}
	return prepared
}

func (m *Manager) toolFeedbackSeparateMessagesEnabled() bool {
	if m == nil {
		return false
	}
	cfg := m.config.Load()
	if cfg == nil {
		return false
	}
	return cfg.Agents.Defaults.IsToolFeedbackSeparateMessagesEnabled()
}

// RecordPlaceholder registers a placeholder message for later editing.
// Implements PlaceholderRecorder.
func (m *Manager) RecordPlaceholder(channel, chatID, placeholderID string) {
	key := channel + ":" + chatID
	m.placeholders.Store(key, placeholderEntry{id: placeholderID, createdAt: time.Now()})
}

// SendPlaceholder sends a "Thinking…" placeholder for the given channel/chatID
// and records it for later editing. Returns true if a placeholder was sent.
func (m *Manager) SendPlaceholder(ctx context.Context, channel, chatID string) bool {
	m.mu.RLock()
	ch, ok := m.channels[channel]
	m.mu.RUnlock()
	if !ok {
		return false
	}
	pc, ok := ch.(PlaceholderCapable)
	if !ok {
		return false
	}
	phID, err := pc.SendPlaceholder(ctx, chatID)
	if err != nil || phID == "" {
		return false
	}
	m.RecordPlaceholder(channel, chatID, phID)
	return true
}

// RecordTypingStop registers a typing stop function for later invocation.
// Implements PlaceholderRecorder.
func (m *Manager) RecordTypingStop(channel, chatID string, stop func()) {
	key := channel + ":" + chatID
	entry := typingEntry{stop: stop, createdAt: time.Now()}
	if previous, loaded := m.typingStops.Swap(key, entry); loaded {
		if oldEntry, ok := previous.(typingEntry); ok && oldEntry.stop != nil {
			oldEntry.stop()
		}
	}
}

// InvokeTypingStop invokes the registered typing stop function for the given channel and chatID.
// It is safe to call even when no typing indicator is active (no-op).
// Used by the agent loop to stop typing when processing completes (success, error, or panic),
// regardless of whether an outbound message is published.
func (m *Manager) InvokeTypingStop(channel, chatID string) {
	key := channel + ":" + chatID
	if v, loaded := m.typingStops.LoadAndDelete(key); loaded {
		if entry, ok := v.(typingEntry); ok {
			entry.stop()
		}
	}
}

// RecordReactionUndo registers a reaction undo function for later invocation.
// Implements PlaceholderRecorder.
func (m *Manager) RecordReactionUndo(channel, chatID string, undo func()) {
	key := channel + ":" + chatID
	m.reactionUndos.Store(key, reactionEntry{undo: undo, createdAt: time.Now()})
}

// preSend handles typing stop, reaction undo, and placeholder editing before sending a message.
// Returns the delivered message IDs and true when delivery completed before a normal Send.
func (m *Manager) preSend(ctx context.Context, name string, msg bus.OutboundMessage, ch Channel) ([]string, bool) {
	chatID := outboundMessageChatID(msg)
	key := name + ":" + chatID
	streamKey := streamSuppressionKey(name, chatID, msg.SessionKey)

	isToolFeedback := bus.OutboundMessageIsToolFeedback(msg)
	isToolCalls := outboundMessageIsToolCalls(msg)
	isAuxiliaryMessage := outboundMessageHasAuxiliaryKind(msg)
	isFinalMessage := outboundMessageIsFinal(msg)
	separateToolFeedbackMessages := m.toolFeedbackSeparateMessagesEnabled()

	// 0. Refresh the typing indicator's TTL on any non-final activity. The
	// janitor evicts typing stops after typingStopTTL to avoid leaking an
	// indicator when a turn dies without delivering a final response, but a
	// turn that keeps producing output (thoughts, tool calls, progress) is
	// still alive and must keep showing "Working for…". Without this, a turn
	// longer than typingStopTTL is force-stopped mid-turn and the Web UI flips
	// to "Worked" while tools are still running.
	if !isFinalMessage {
		if v, loaded := m.typingStops.Load(key); loaded {
			if entry, ok := v.(typingEntry); ok {
				entry.createdAt = time.Now()
				m.typingStops.Store(key, entry)
			}
		}
	}

	// 1. Stop typing only when the final response is delivered. Auxiliary
	// messages (thoughts, tool calls, progress) keep the indicator alive for
	// the rest of the turn, including background conversations.
	if isFinalMessage {
		if v, loaded := m.typingStops.LoadAndDelete(key); loaded {
			if entry, ok := v.(typingEntry); ok {
				entry.stop() // idempotent, safe
			}
		}
	}

	// 2. Undo reaction
	if v, loaded := m.reactionUndos.LoadAndDelete(key); loaded {
		if entry, ok := v.(reactionEntry); ok {
			entry.undo() // idempotent, safe
		}
	}

	// 3. If a stream already finalized this chat, stale auxiliary messages must
	// be dropped without consuming the final-response marker. Streaming
	// finalization bypasses the worker queue, so older queued feedback/thoughts
	// can arrive before the normal final outbound message that cleans up the
	// marker and placeholder.
	// Tool calls and results must NOT be dropped as they represent new tool
	// activity for the current turn that must be delivered to the UI.
	if isAuxiliaryMessage && !isToolCalls && !outboundMessageIsToolResult(msg) {
		if _, loaded := m.streamActive.Load(streamKey); loaded {
			return nil, true
		}
		if m.streamAuxiliaryTombstoneActive(streamKey) {
			return nil, true
		}
	}

	// 4. If a stream already finalized this turn, skip only the duplicate final
	// outbound. Earlier queued visible messages must still be delivered.
	if isFinalMessage {
		if _, loaded := m.streamActive.LoadAndDelete(streamKey); loaded {
			if v, loaded := m.placeholders.LoadAndDelete(key); loaded {
				if entry, ok := v.(placeholderEntry); ok && entry.id != "" {
					// Prefer deleting the placeholder (cleaner UX than editing to same content)
					if deleter, ok := ch.(MessageDeleter); ok {
						deleter.DeleteMessage(ctx, chatID, entry.id) // best effort
					} else if editor, ok := ch.(MessageEditor); ok {
						if payloadEditor, ok := ch.(MessageEditorWithPayload); ok {
							_ = payloadEditor.EditMessageWithPayload(
								ctx,
								chatID,
								entry.id,
								outboundMessageEditPayload(msg, msg.Content),
							)
						} else {
							editor.EditMessage(ctx, chatID, entry.id, msg.Content) // fallback
						}
					}
				}
			}
			if !isToolFeedback {
				if separateToolFeedbackMessages {
					clearTrackedToolFeedbackMessage(ch, chatID, &msg.Context)
				} else {
					dismissTrackedToolFeedbackMessage(ctx, ch, chatID, &msg.Context)
				}
			}
			return nil, true
		}
	}

	if _, loaded := m.streamActive.Load(streamKey); loaded {
		return nil, false
	}
	if m.streamActiveForChat(name, chatID) {
		return nil, false
	}

	if !isAuxiliaryMessage {
		m.streamAuxiliaryTombstones.Delete(streamKey)
	}

	if separateToolFeedbackMessages {
		clearTrackedToolFeedbackMessage(ch, chatID, &msg.Context)
	}

	// 5. Try editing placeholder
	if v, loaded := m.placeholders.LoadAndDelete(key); loaded {
		if entry, ok := v.(placeholderEntry); ok && entry.id != "" {
			// A stale placeholder belongs to an earlier turn: the current turn's
			// placeholder was never delivered. Editing it would move the reply
			// above the message that triggered it, so drop the leftover bubble
			// and fall through to a normal send instead.
			if !entry.createdAt.IsZero() && time.Since(entry.createdAt) > placeholderTTL {
				logger.WarnCF("channels", "Dropping stale placeholder instead of editing it", map[string]any{
					"channel":    name,
					"chat_id":    chatID,
					"message_id": entry.id,
					"age":        time.Since(entry.createdAt).String(),
				})
				if deleter, ok := ch.(MessageDeleter); ok {
					deleter.DeleteMessage(ctx, chatID, entry.id) // best effort
				}
				return nil, false
			}
			if isToolFeedback && separateToolFeedbackMessages {
				if deleter, ok := ch.(MessageDeleter); ok {
					deleter.DeleteMessage(ctx, chatID, entry.id) // best effort
				}
				return nil, false
			}
			if outboundMessageBypassesPlaceholderEdit(msg) {
				if deleter, ok := ch.(MessageDeleter); ok {
					deleter.DeleteMessage(ctx, chatID, entry.id) // best effort
				}
				return nil, false
			}
			if editor, ok := ch.(MessageEditor); ok {
				content := msg.Content
				trackedContent := msg.Content
				if isToolFeedback {
					trackedContent = prepareToolFeedbackMessageContent(ch, msg.Content)
					content = InitialAnimatedToolFeedbackContent(trackedContent)
				}
				err := func() error {
					if payloadEditor, ok := ch.(MessageEditorWithPayload); ok {
						return payloadEditor.EditMessageWithPayload(
							ctx,
							chatID,
							entry.id,
							outboundMessageEditPayload(msg, content),
						)
					}
					return editor.EditMessage(ctx, chatID, entry.id, content)
				}()
				if err == nil {
					trackedChatID := trackedToolFeedbackMessageChatID(ch, chatID, &msg.Context)
					if tracker, ok := ch.(toolFeedbackMessageTracker); ok && isToolFeedback {
						tracker.RecordToolFeedbackMessage(trackedChatID, entry.id, trackedContent)
					} else if !isToolFeedback {
						dismissTrackedToolFeedbackMessage(ctx, ch, chatID, &msg.Context)
					}
					return []string{entry.id}, true
				}
				// edit failed → fall through to normal Send
			}
		}
	}

	return nil, false
}

// preSendMedia handles reaction undo and placeholder cleanup before sending
// media attachments. Unlike preSend for text messages, media delivery never
// edits the placeholder because there is no text payload to replace it with;
// it only attempts to delete the placeholder when possible. Typing stops at
// the end of the turn, not on intermediate media.
func (m *Manager) preSendMedia(ctx context.Context, name string, msg bus.OutboundMediaMessage, ch Channel) {
	chatID := outboundMediaChatID(msg)
	key := name + ":" + chatID
	streamKey := streamSuppressionKey(name, chatID, msg.SessionKey)

	// 1. Undo reaction. Typing stops when the turn ends so intermediate media
	// does not hide the running indicator.
	if v, loaded := m.reactionUndos.LoadAndDelete(key); loaded {
		if entry, ok := v.(reactionEntry); ok {
			entry.undo() // idempotent, safe
		}
	}

	// 2. Clear any finalized stream markers for this chat before media delivery.
	m.streamActive.LoadAndDelete(streamKey)
	m.streamAuxiliaryTombstones.Delete(streamKey)

	if m.toolFeedbackSeparateMessagesEnabled() {
		clearTrackedToolFeedbackMessage(ch, chatID, &msg.Context)
	}

	// 3. Delete placeholder if present.
	if v, loaded := m.placeholders.LoadAndDelete(key); loaded {
		if entry, ok := v.(placeholderEntry); ok && entry.id != "" {
			if deleter, ok := ch.(MessageDeleter); ok {
				deleter.DeleteMessage(ctx, chatID, entry.id) // best effort
			}
		}
	}
}

func NewManager(
	cfg *config.Config,
	messageBus *bus.MessageBus,
	store media.MediaStore,
	opts ...ManagerOption,
) (*Manager, error) {
	m := &Manager{
		channels:       make(map[string]Channel),
		workers:        make(map[string]*channelWorker),
		bus:            messageBus,
		mediaStore:     store,
		channelConfigs: make(config.ChannelsConfig),
	}
	m.config.Store(cfg)
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}

	// Register as streaming delegate so the agent loop can obtain streamers
	messageBus.SetStreamDelegate(m)

	if err := m.initChannels(&cfg.Channels); err != nil {
		return nil, err
	}

	// Snapshot initial channel configs for change detection on Reload.
	m.channelConfigs = cfg.Channels

	return m, nil
}

// SetMediaStore updates the store used by the manager and every channel that
// accepts media store injection. Gateway reload creates a fresh store, so
// keeping existing channels on the same store as the agent is required for
// inbound media refs to remain resolvable after reload.
func (m *Manager) SetMediaStore(store media.MediaStore) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.mediaStore = store
	for _, ch := range m.channels {
		if setter, ok := ch.(mediaStoreSetter); ok {
			setter.SetMediaStore(store)
		}
	}
}

// GetStreamer implements bus.StreamDelegate.
// It checks if the named channel supports streaming and returns a Streamer.
func (m *Manager) GetStreamer(ctx context.Context, channelName, chatID, sessionKey string) (bus.Streamer, bool) {
	m.mu.RLock()
	ch, exists := m.channels[channelName]
	m.mu.RUnlock()

	if !exists {
		return nil, false
	}

	sc, ok := ch.(StreamingCapable)
	if !ok {
		return nil, false
	}

	streamer, err := sc.BeginStream(ctx, chatID)
	if err != nil {
		logger.DebugCF("channels", "Streaming unavailable, falling back to placeholder", map[string]any{
			"channel": channelName,
			"error":   err.Error(),
		})
		return nil, false
	}

	// Mark streamActive on Finalize so preSend knows to clean up the placeholder
	// and late auxiliary messages cannot leak after streaming produced a final.
	streamKey := streamSuppressionKey(channelName, chatID, sessionKey)
	placeholderKey := channelName + ":" + chatID
	clearMarker := func() {
		m.streamActive.Delete(streamKey)
	}
	onFinalize := func(finalizeCtx context.Context, finalContent string) {
		if m.toolFeedbackSeparateMessagesEnabled() {
			clearTrackedToolFeedbackMessage(
				ch,
				chatID,
				&bus.InboundContext{
					Channel: channelName,
					ChatID:  chatID,
				},
			)
		} else {
			dismissTrackedToolFeedbackMessage(
				finalizeCtx,
				ch,
				chatID,
				&bus.InboundContext{
					Channel: channelName,
					ChatID:  chatID,
				},
			)
		}
		if v, loaded := m.placeholders.LoadAndDelete(placeholderKey); loaded {
			if entry, ok := v.(placeholderEntry); ok && entry.id != "" {
				if deleter, ok := ch.(MessageDeleter); ok {
					deleter.DeleteMessage(finalizeCtx, chatID, entry.id) // best effort
				} else if editor, ok := ch.(MessageEditor); ok {
					editor.EditMessage(finalizeCtx, chatID, entry.id, finalContent) // best effort fallback
				}
			}
		}
		m.streamActive.Store(streamKey, true)
		m.streamAuxiliaryTombstones.Store(streamKey, time.Now())
	}

	if cfg := m.config.Load(); cfg != nil && cfg.Agents.Defaults.SplitOnMarker {
		return &splitMarkerStreamer{
			current:     streamer,
			reasoning:   reasoningStreamerFrom(streamer),
			begin:       func(beginCtx context.Context) (bus.Streamer, error) { return sc.BeginStream(beginCtx, chatID) },
			onFinalize:  onFinalize,
			clearMarker: clearMarker,
		}, true
	}

	return &finalizeHookStreamer{
		Streamer:    streamer,
		clearMarker: clearMarker,
		onFinalize:  onFinalize,
	}, true
}

func reasoningStreamerFrom(streamer bus.Streamer) bus.ReasoningStreamer {
	if reasoningStreamer, ok := streamer.(bus.ReasoningStreamer); ok {
		return reasoningStreamer
	}
	return nil
}

type modelNameStreamer interface {
	SetModelName(modelName string)
}

func setStreamerModelName(streamer any, modelName string) {
	setter, ok := streamer.(modelNameStreamer)
	if !ok {
		return
	}
	setter.SetModelName(modelName)
}

type turnUsageStreamer interface {
	SetTurnUsage(usage bus.TokenUsage)
}

// setStreamerTurnUsage forwards real per-turn token usage to a streamer that
// supports it, transparently unwrapping the manager's streamer wrappers.
func setStreamerTurnUsage(streamer any, usage bus.TokenUsage) {
	setter, ok := streamer.(turnUsageStreamer)
	if !ok {
		return
	}
	setter.SetTurnUsage(usage)
}

// splitMarkerStreamer turns accumulated streaming text containing
// MessageSplitMarker into separate channel stream messages.
type splitMarkerStreamer struct {
	mu             sync.Mutex
	current        bus.Streamer
	reasoning      bus.ReasoningStreamer
	begin          func(context.Context) (bus.Streamer, error)
	completedParts int
	finalized      bool
	onFinalize     func(context.Context, string)
	clearMarker    func()
	modelName      string
	turnUsage      bus.TokenUsage
}

func (s *splitMarkerStreamer) Update(ctx context.Context, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updateLocked(ctx, redact.Content(content))
}

func (s *splitMarkerStreamer) Finalize(ctx context.Context, content string) error {
	return s.FinalizeWithContext(ctx, content, nil)
}

func (s *splitMarkerStreamer) FinalizeWithContext(ctx context.Context, content string, usage *bus.ContextUsage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	content = redact.Content(content)
	if err := s.finalizeLocked(ctx, content, usage); err != nil {
		return err
	}
	s.runFinalizeHook(ctx, content)
	return nil
}

func (s *splitMarkerStreamer) UpdateReasoning(ctx context.Context, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reasoning == nil {
		return nil
	}
	setStreamerModelName(s.reasoning, s.modelName)
	return s.reasoning.UpdateReasoning(ctx, redact.Content(content))
}

func (s *splitMarkerStreamer) FinalizeReasoning(ctx context.Context, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reasoning == nil {
		return nil
	}
	setStreamerModelName(s.reasoning, s.modelName)
	return s.reasoning.FinalizeReasoning(ctx, redact.Content(content))
}

func (s *splitMarkerStreamer) SetModelName(modelName string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.modelName = strings.TrimSpace(modelName)
	setStreamerModelName(s.current, s.modelName)
	setStreamerModelName(s.reasoning, s.modelName)
}

func (s *splitMarkerStreamer) SetTurnUsage(usage bus.TokenUsage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turnUsage = usage
	setStreamerTurnUsage(s.current, s.turnUsage)
}

func (s *splitMarkerStreamer) Cancel(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current != nil {
		s.current.Cancel(ctx)
	}
}

func (s *splitMarkerStreamer) ClearFinalizedStreamMarker() {
	if s.clearMarker != nil {
		s.clearMarker()
	}
}

func (s *splitMarkerStreamer) updateLocked(ctx context.Context, content string) error {
	parts := strings.Split(content, MessageSplitMarker)
	completedLimit := len(parts) - 1
	if err := s.finalizeCompletedPartsLocked(ctx, parts, completedLimit, nil); err != nil {
		return err
	}
	active := strings.TrimSpace(parts[len(parts)-1])
	if active == "" {
		return nil
	}
	if err := s.ensureCurrentLocked(ctx); err != nil {
		return err
	}
	return s.current.Update(ctx, active)
}

func (s *splitMarkerStreamer) finalizeLocked(ctx context.Context, content string, usage *bus.ContextUsage) error {
	parts := strings.Split(content, MessageSplitMarker)
	return s.finalizeCompletedPartsLocked(ctx, parts, len(parts), usage)
}

func (s *splitMarkerStreamer) finalizeCompletedPartsLocked(
	ctx context.Context,
	parts []string,
	limit int,
	usage *bus.ContextUsage,
) error {
	for s.completedParts < limit {
		content := strings.TrimSpace(parts[s.completedParts])
		isLast := s.completedParts == limit-1
		if content != "" {
			if err := s.ensureCurrentLocked(ctx); err != nil {
				return err
			}
			if isLast && usage != nil {
				if contextStreamer, ok := s.current.(bus.ContextUsageStreamer); ok {
					if err := contextStreamer.FinalizeWithContext(ctx, content, usage); err != nil {
						return err
					}
				} else if err := s.current.Finalize(ctx, content); err != nil {
					return err
				}
			} else if err := s.current.Finalize(ctx, content); err != nil {
				return err
			}
			s.current = nil
		}
		s.completedParts++
	}
	return nil
}

func (s *splitMarkerStreamer) ensureCurrentLocked(ctx context.Context) error {
	if s.current != nil {
		return nil
	}
	if s.begin == nil {
		return fmt.Errorf("streamer is not initialized")
	}
	streamer, err := s.begin(ctx)
	if err != nil {
		return err
	}
	s.current = streamer
	setStreamerModelName(s.current, s.modelName)
	setStreamerTurnUsage(s.current, s.turnUsage)
	return nil
}

func (s *splitMarkerStreamer) runFinalizeHook(ctx context.Context, content string) {
	if s.finalized {
		return
	}
	s.finalized = true
	if s.onFinalize != nil {
		s.onFinalize(ctx, content)
	}
}

func (m *Manager) streamAuxiliaryTombstoneActive(key string) bool {
	v, ok := m.streamAuxiliaryTombstones.Load(key)
	if !ok {
		return false
	}
	createdAt, ok := v.(time.Time)
	if !ok || time.Since(createdAt) > streamAuxiliaryTombstoneTTL {
		m.streamAuxiliaryTombstones.Delete(key)
		return false
	}
	return true
}

func (m *Manager) streamActiveForChat(channel, chatID string) bool {
	chatKey := streamSuppressionKey(channel, chatID, "")
	found := false
	m.streamActive.Range(func(key, _ any) bool {
		keyString, ok := key.(string)
		if !ok {
			return true
		}
		if keyString == chatKey || strings.HasPrefix(keyString, chatKey+":") {
			found = true
			return false
		}
		return true
	})
	return found
}

// finalizeHookStreamer wraps a Streamer to run a hook on Finalize.
type finalizeHookStreamer struct {
	Streamer
	onFinalize  func(context.Context, string)
	clearMarker func()
}

func (s *finalizeHookStreamer) Update(ctx context.Context, content string) error {
	return s.Streamer.Update(ctx, redact.Content(content))
}

func (s *finalizeHookStreamer) Finalize(ctx context.Context, content string) error {
	content = redact.Content(content)
	if err := s.Streamer.Finalize(ctx, content); err != nil {
		return err
	}
	s.runFinalizeHook(ctx, content)
	return nil
}

func (s *finalizeHookStreamer) FinalizeWithContext(ctx context.Context, content string, usage *bus.ContextUsage) error {
	content = redact.Content(content)
	if streamer, ok := s.Streamer.(bus.ContextUsageStreamer); ok {
		if err := streamer.FinalizeWithContext(ctx, content, usage); err != nil {
			return err
		}
	} else if err := s.Streamer.Finalize(ctx, content); err != nil {
		return err
	}
	s.runFinalizeHook(ctx, content)
	return nil
}

func (s *finalizeHookStreamer) UpdateReasoning(ctx context.Context, content string) error {
	if streamer, ok := s.Streamer.(bus.ReasoningStreamer); ok {
		return streamer.UpdateReasoning(ctx, redact.Content(content))
	}
	return nil
}

func (s *finalizeHookStreamer) FinalizeReasoning(ctx context.Context, content string) error {
	if streamer, ok := s.Streamer.(bus.ReasoningStreamer); ok {
		return streamer.FinalizeReasoning(ctx, redact.Content(content))
	}
	return nil
}

func (s *finalizeHookStreamer) SetModelName(modelName string) {
	setStreamerModelName(s.Streamer, strings.TrimSpace(modelName))
}

func (s *finalizeHookStreamer) SetTurnUsage(usage bus.TokenUsage) {
	setStreamerTurnUsage(s.Streamer, usage)
}

func (s *finalizeHookStreamer) runFinalizeHook(ctx context.Context, content string) {
	if s.onFinalize != nil {
		s.onFinalize(ctx, content)
	}
}

func (s *finalizeHookStreamer) ClearFinalizedStreamMarker() {
	if s.clearMarker != nil {
		s.clearMarker()
	}
}

// initChannel is a helper that looks up a factory by type name and creates the channel.
// typeName is the channel type used for factory lookup (e.g., "telegram").
// channelName is the config map key used as the channel's runtime name (e.g., "my_telegram").
func (m *Manager) initChannel(typeName, channelName string) {
	f, ok := getFactory(typeName)
	if !ok {
		logger.WarnCF("channels", "Factory not registered", map[string]any{
			"channel": channelName,
			"type":    typeName,
		})
		return
	}
	logger.DebugCF("channels", "Attempting to initialize channel", map[string]any{
		"channel": channelName,
		"type":    typeName,
	})
	ch, err := f(channelName, typeName, m.config.Load(), m.bus)
	if err != nil {
		logger.ErrorCF("channels", "Failed to initialize channel", map[string]any{
			"channel": channelName,
			"type":    typeName,
			"error":   err.Error(),
		})
	} else {
		// Inject MediaStore if channel supports it
		if m.mediaStore != nil {
			if setter, ok := ch.(mediaStoreSetter); ok {
				setter.SetMediaStore(m.mediaStore)
			}
		}
		// Inject PlaceholderRecorder if channel supports it
		if setter, ok := ch.(interface{ SetPlaceholderRecorder(r PlaceholderRecorder) }); ok {
			setter.SetPlaceholderRecorder(m)
		}
		// Inject owner reference so BaseChannel.HandleMessage can auto-trigger typing/reaction
		if setter, ok := ch.(interface{ SetOwner(ch Channel) }); ok {
			setter.SetOwner(ch)
		}
		// Inject config-key name so runtime Name() matches the config entry.
		if setter, ok := ch.(interface{ SetName(name string) }); ok {
			setter.SetName(channelName)
		}
		if cfg := m.config.Load(); cfg != nil {
			if bc := cfg.Channels[channelName]; bc != nil && bc.InboundRateLimit.Enabled {
				if setter, ok := ch.(interface {
					SetInboundRateLimit(cfg config.InboundRateLimitConfig)
				}); ok {
					setter.SetInboundRateLimit(bc.InboundRateLimit)
				}
				if setter, ok := ch.(interface {
					SetInboundRateLimitObserver(observer InboundRateLimitObserver)
				}); ok {
					perMinute, burst := bc.InboundRateLimit.Effective()
					setter.SetInboundRateLimitObserver(func(senderID string) {
						m.publishChannelEvent(
							runtimeevents.KindChannelInboundRateLimited,
							channelName,
							runtimeevents.Scope{Channel: channelName, SenderID: senderID},
							runtimeevents.SeverityWarn,
							ChannelInboundRateLimitPayload{
								SenderID:          senderID,
								MessagesPerMinute: perMinute,
								Burst:             burst,
							},
						)
					})
				}
			}
		}
		m.channels[channelName] = ch
		m.publishChannelEvent(
			runtimeevents.KindChannelLifecycleInitialized,
			channelName,
			runtimeevents.Scope{Channel: channelName},
			runtimeevents.SeverityInfo,
			ChannelLifecyclePayload{Type: typeName},
		)
		logger.InfoCF("channels", "Channel enabled successfully", map[string]any{
			"channel": channelName,
			"type":    typeName,
		})
	}
}

func (m *Manager) getChannelConfigAndEnabled(channelName string) (*config.Channel, bool) {
	cfg := m.config.Load()
	if cfg == nil {
		return nil, false
	}
	bc, ok := cfg.Channels[channelName]
	if !ok || bc == nil {
		return nil, false
	}
	if !bc.Enabled {
		return bc, false
	}

	// Use Type to determine the config struct for validation.
	// The map key (channelName) is the config key, which may differ from the type.
	channelType := bc.Type
	if channelType == "" {
		channelType = channelName
	}

	// Settings have already been decoded by InitChannelList, so we just need to
	// type-assert and check the relevant fields.
	decoded, err := bc.GetDecoded()
	if err != nil {
		return bc, false
	}
	//nolint:revive
	switch settings := decoded.(type) {
	case *config.WhatsAppSettings:
		if channelType == config.ChannelWhatsApp {
			return bc, settings.BridgeURL != ""
		}
		return bc, channelType == config.ChannelWhatsAppNative && settings.UseNative
	case *config.MatrixSettings:
		return bc, settings.Homeserver != "" && settings.UserID != "" && settings.AccessToken.String() != ""
	case *config.WeComSettings:
		return bc, settings.BotID != "" && settings.Secret.String() != ""
	case *config.PicoClientSettings:
		return bc, settings.URL != ""
	case *config.DingTalkSettings:
		return bc, settings.ClientID != ""
	case *config.SlackSettings:
		return bc, settings.BotToken.String() != ""
	case *config.WeixinSettings:
		return bc, settings.Token.String() != ""
	case *config.PicoSettings:
		return bc, settings.Token.String() != ""
	case *config.IRCSettings:
		return bc, settings.Server != ""
	case *config.LINESettings:
		return bc, settings.ChannelAccessToken.String() != ""
	case *config.OneBotSettings:
		return bc, settings.WSUrl != ""
	case *config.QQSettings:
		return bc, settings.AppSecret.String() != ""
	case *config.TelegramSettings:
		return bc, settings.Token.String() != ""
	case *config.FeishuSettings:
		return bc, settings.AppSecret.String() != ""
	case *config.MaixCamSettings:
		return bc, true
	case *config.TeamsWebhookSettings:
		return bc, true
	case *config.SlackWebhookSettings:
		return bc, true
	case *config.DiscordSettings:
		return bc, settings.Token.String() != ""
	case *config.VKSettings:
		return bc, settings.GroupID != 0 && settings.Token.String() != ""
	case *config.MQTTSettings:
		return bc, settings.Broker != "" && settings.AgentID != ""
	}

	return bc, bc.Enabled
}

// initChannels initializes all enabled channels based on the configuration.
// It iterates config entries and uses bc.Type to look up the appropriate factory.
func (m *Manager) initChannels(channels *config.ChannelsConfig) error {
	logger.InfoC("channels", "Initializing channel manager")

	for name, bc := range *channels {
		if !bc.Enabled {
			continue
		}
		_, ready := m.getChannelConfigAndEnabled(name)
		if !ready {
			continue
		}
		typeName := bc.Type
		if typeName == "" {
			typeName = name
		}
		m.initChannel(typeName, name)
	}

	logger.InfoCF("channels", "Channel initialization completed", map[string]any{
		"enabled_channels": len(m.channels),
	})

	return nil
}

// SetupHTTPServerListeners creates a shared HTTP server on pre-opened listeners.
// When listeners is empty it falls back to Addr-based ListenAndServe behavior.
func (m *Manager) SetupHTTPServerListeners(listeners []net.Listener, addr string, healthServer *health.Server) {
	m.mux = newDynamicServeMux()

	// Register health endpoints
	if healthServer != nil {
		healthServer.RegisterOnMux(m.mux)
	}

	// Discover and register webhook handlers and health checkers
	if !m.ipcOnly {
		m.registerHTTPHandlersLocked()
	}

	m.httpServer = &http.Server{
		Addr:         addr,
		Handler:      m.mux,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Second,
	}
	m.httpListeners = append([]net.Listener(nil), listeners...)
}

// SetupIPCServer mounts the shared HTTP routes on the private gateway endpoint.
func (m *Manager) SetupIPCServer(listener net.Listener, healthServer *health.Server) {
	m.ipcOnly = true
	m.SetupHTTPServerListeners([]net.Listener{listener}, "", healthServer)
	m.httpServer.ReadHeaderTimeout = 5 * time.Second
}

func (m *Manager) startChannel(ctx, lifetime context.Context, name string, channel Channel) error {
	if !m.ipcOnly {
		return channel.Start(ctx)
	}
	var err error
	if shared, ok := channel.(gatewayIPCChannel); ok {
		err = shared.StartOnGatewayIPC(lifetime)
	} else {
		err = channel.Start(lifetime)
	}
	if err == nil {
		m.registerChannelHTTPHandler(name, channel)
	}
	return err
}

func ipcRoutes(channel Channel) map[string]http.Handler {
	if shared, ok := channel.(gatewayIPCChannel); ok {
		return shared.GatewayIPCRoutes()
	}
	if webhook, ok := channel.(WebhookHandler); ok {
		return map[string]http.Handler{webhook.WebhookPath(): webhook}
	}
	return nil
}

// registerHTTPHandlersLocked registers webhook and health-check handlers for
// all channels currently in m.channels. Caller must hold m.mu (or ensure
// exclusive access).
func (m *Manager) registerHTTPHandlersLocked() {
	for name, ch := range m.channels {
		m.registerChannelHTTPHandler(name, ch)
	}
}

// registerChannelHTTPHandler registers the webhook/health handlers for a
// single channel onto m.mux.
func (m *Manager) registerChannelHTTPHandler(name string, ch Channel) {
	if m.ipcOnly {
		for path, handler := range ipcRoutes(ch) {
			if !m.mux.handleChannel(path, name, handler) {
				logger.WarnCF(
					"channels",
					"IPC channel path is already registered",
					map[string]any{"channel": name, "path": path},
				)
			}
		}
		return
	}
	if wh, ok := ch.(WebhookHandler); ok {
		m.mux.Handle(wh.WebhookPath(), wh)
		m.publishChannelEvent(
			runtimeevents.KindChannelWebhookRegistered,
			name,
			runtimeevents.Scope{Channel: name},
			runtimeevents.SeverityInfo,
			ChannelLifecyclePayload{Type: channelTypeForEvent(m, name)},
		)
		logger.InfoCF("channels", "Webhook handler registered", map[string]any{
			"channel": name,
			"path":    wh.WebhookPath(),
		})
	}
}

// unregisterChannelHTTPHandler removes the webhook/health handlers for a
// single channel from m.mux.
func (m *Manager) unregisterChannelHTTPHandler(name string, ch Channel) {
	if m.ipcOnly {
		for path := range ipcRoutes(ch) {
			m.mux.unhandleChannel(path, name)
		}
		return
	}
	if wh, ok := ch.(WebhookHandler); ok {
		m.mux.Unhandle(wh.WebhookPath())
		m.publishChannelEvent(
			runtimeevents.KindChannelWebhookUnregistered,
			name,
			runtimeevents.Scope{Channel: name},
			runtimeevents.SeverityInfo,
			ChannelLifecyclePayload{Type: channelTypeForEvent(m, name)},
		)
		logger.InfoCF("channels", "Webhook handler unregistered", map[string]any{
			"channel": name,
			"path":    wh.WebhookPath(),
		})
	}
}

func (m *Manager) StartAll(ctx context.Context) error {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	if m.ipcOnly && (len(m.httpListeners) != 1 || m.httpListeners[0] == nil ||
		strings.HasPrefix(m.httpListeners[0].Addr().Network(), "tcp")) {
		m.mu.Unlock()
		return errors.New("IPC channel manager requires a private local listener")
	}
	if len(m.channels) == 0 {
		logger.WarnC("channels", "No channels enabled")
	}
	channels := make(map[string]Channel, len(m.channels))
	for name, channel := range m.channels {
		channels[name] = channel
	}
	server := m.httpServer
	listeners := append([]net.Listener(nil), m.httpListeners...)

	logger.InfoC("channels", "Starting all channels")

	dispatchCtx, cancel := context.WithCancel(ctx)
	m.dispatchTask = &asyncTask{cancel: cancel}
	m.dispatchCtx = dispatchCtx
	m.mu.Unlock()

	failedStarts := make([]error, 0, len(channels))
	failedNames := make([]string, 0, len(channels))
	started := 0

	for name, channel := range channels {
		logger.InfoCF("channels", "Starting channel", map[string]any{
			"channel": name,
		})
		// Start outside m.mu: a slow channel handshake must not block outbound
		// routing for the channels that are already running.
		if err := m.startChannel(ctx, dispatchCtx, name, channel); err != nil {
			logger.ErrorCF("channels", "Failed to start channel", map[string]any{
				"channel": name,
				"error":   err.Error(),
			})
			m.publishChannelEvent(
				runtimeevents.KindChannelLifecycleStartFailed,
				name,
				runtimeevents.Scope{Channel: name},
				runtimeevents.SeverityError,
				ChannelLifecyclePayload{Type: channelTypeForEvent(m, name), Error: err.Error()},
			)
			failedStarts = append(failedStarts, fmt.Errorf("channel %s: %w", name, err))
			failedNames = append(failedNames, name)
			continue
		}
		// Lazily create worker only after channel starts successfully
		channelType := name
		if currentCfg := m.config.Load(); currentCfg != nil {
			if bc := currentCfg.Channels.Get(name); bc != nil && bc.Type != "" {
				channelType = bc.Type
			}
		}
		w := newChannelWorker(dispatchCtx, name, channel, channelType)
		m.mu.Lock()
		m.workers[name] = w
		m.mu.Unlock()
		m.startWorker(dispatchCtx, name, w)
		started++
		m.publishChannelEvent(
			runtimeevents.KindChannelLifecycleStarted,
			name,
			runtimeevents.Scope{Channel: name},
			runtimeevents.SeverityInfo,
			ChannelLifecyclePayload{Type: channelType},
		)
	}

	if len(channels) > 0 && started == 0 {
		m.mu.Lock()
		if m.dispatchTask != nil {
			m.dispatchTask.cancel()
			m.dispatchTask = nil
		}
		m.dispatchCtx = nil
		m.mu.Unlock()

		sort.Strings(failedNames)
		if len(failedStarts) == 0 {
			return fmt.Errorf("failed to start any enabled channels")
		}

		logger.ErrorCF("channels", "All enabled channels failed to start", map[string]any{
			"failed":          len(failedNames),
			"total":           len(channels),
			"failed_channels": failedNames,
		})

		return fmt.Errorf("failed to start any enabled channels: %w", errors.Join(failedStarts...))
	}

	if len(failedNames) > 0 {
		sort.Strings(failedNames)
		logger.WarnCF("channels", "Some channels failed to start", map[string]any{
			"failed":          len(failedNames),
			"started":         started,
			"total":           len(channels),
			"failed_channels": failedNames,
		})
	}

	// Start the dispatcher that reads from the bus and routes to workers
	go m.dispatchOutbound(dispatchCtx)
	go m.dispatchOutboundMedia(dispatchCtx)

	// Start the TTL janitor that cleans up stale typing/placeholder entries
	go m.runTTLJanitor(dispatchCtx)

	// Start shared HTTP server if configured
	if server != nil {
		if len(listeners) > 0 {
			for _, listener := range listeners {
				ln := listener
				go func() {
					defer func() {
						if r := recover(); r != nil {
							logger.ErrorCF("channels", "HTTP server goroutine panic recovered",
								map[string]any{
									"addr":  ln.Addr().String(),
									"panic": fmt.Sprintf("%v", r),
									"stack": string(debug.Stack()),
								})
						}
					}()
					logger.InfoCF("channels", "Shared HTTP server listening", map[string]any{
						"addr": ln.Addr().String(),
					})
					if err := server.Serve(
						ln,
					); err != nil && !errors.Is(err, http.ErrServerClosed) &&
						!errors.Is(err, net.ErrClosed) {
						logger.ErrorCF("channels", "Shared HTTP server error", map[string]any{
							"addr":  ln.Addr().String(),
							"error": err.Error(),
						})
					}
				}()
			}
		} else {
			go func() {
				defer func() {
					if r := recover(); r != nil {
						logger.ErrorCF("channels", "HTTP server goroutine panic recovered",
							map[string]any{
								"addr":  server.Addr,
								"panic": fmt.Sprintf("%v", r),
								"stack": string(debug.Stack()),
							})
					}
				}()
				logger.InfoCF("channels", "Shared HTTP server listening", map[string]any{
					"addr": server.Addr,
				})
				if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
					logger.ErrorCF("channels", "Shared HTTP server error", map[string]any{
						"error": err.Error(),
					})
				}
			}()
		}
	}

	logger.InfoCF("channels", "Channel startup completed", map[string]any{
		"started": started,
		"failed":  len(failedNames),
		"total":   len(channels),
	})
	return nil
}

func (m *Manager) StopAll(ctx context.Context) error {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	logger.InfoC("channels", "Stopping all channels")

	// Detach the lifecycle state under the manager lock, then run every
	// blocking operation below with the lock released. Outbound routing takes
	// m.mu.RLock, so it must not wait for a slow worker drain or channel Stop.
	m.mu.Lock()
	httpServer := m.httpServer
	httpListeners := m.httpListeners
	m.httpServer = nil
	m.httpListeners = nil
	dispatchTask := m.dispatchTask
	m.dispatchTask = nil
	m.dispatchCtx = nil
	workers := make(map[string]*channelWorker, len(m.workers))
	for name, w := range m.workers {
		workers[name] = w
	}
	channels := make(map[string]Channel, len(m.channels))
	for name, channel := range m.channels {
		channels[name] = channel
	}
	m.mu.Unlock()

	// Shutdown shared HTTP server first.
	if httpServer != nil {
		var err error
		if m.ipcOnly {
			// A2A streams may otherwise hold shutdown open until Stop is
			// called on the channel. Hijacked connections belong to channels.
			err = httpServer.Close()
			for _, listener := range httpListeners {
				if listener != nil {
					_ = listener.Close()
				}
			}
		} else {
			shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err = httpServer.Shutdown(shutdownCtx)
			cancel()
		}
		if err != nil && !errors.Is(err, net.ErrClosed) {
			logger.ErrorCF("channels", "Shared HTTP server shutdown error", map[string]any{
				"error": err.Error(),
			})
		}
	}

	// Cancel the dispatchers and janitor. Worker contexts are detached from
	// this lifecycle context, so canceling it stops the dispatchers and asks
	// each worker to shut down gracefully without aborting in-flight sends.
	if dispatchTask != nil {
		dispatchTask.cancel()
	}

	// Signal all workers before waiting for any of them, so they stop
	// accepting new messages in parallel. The drain itself is bounded by the
	// caller's shutdown context and by channelDrainTimeout.
	for _, w := range workers {
		if w != nil {
			w.shutdown()
		}
	}
	drainCtx, cancelDrain := context.WithTimeout(ctx, channelDrainTimeout)
	for name, w := range workers {
		m.drainWorker(drainCtx, name, w)
	}
	cancelDrain()

	// Stop all channels
	for name, channel := range channels {
		logger.InfoCF("channels", "Stopping channel", map[string]any{
			"channel": name,
		})
		if err := channel.Stop(ctx); err != nil {
			logger.ErrorCF("channels", "Error stopping channel", map[string]any{
				"channel": name,
				"error":   err.Error(),
			})
			continue
		}
		m.publishChannelEvent(
			runtimeevents.KindChannelLifecycleStopped,
			name,
			runtimeevents.Scope{Channel: name},
			runtimeevents.SeverityInfo,
			ChannelLifecyclePayload{Type: channelTypeForEvent(m, name)},
		)
	}

	logger.InfoC("channels", "All channels stopped")
	return nil
}

// newChannelWorker creates a channelWorker with a rate limiter configured
// for the given channel type. channelType is used for rate limit lookup.
func newChannelWorker(ctx context.Context, name string, ch Channel, channelType string) *channelWorker {
	rateVal := float64(defaultRateLimit)
	if r, ok := channelRateConfig[channelType]; ok {
		rateVal = r
	}
	burst := int(math.Max(1, math.Ceil(rateVal/2)))
	// Detach the worker context from parent cancellation: graceful shutdown
	// closes stop and lets the worker drain queued messages with a live send
	// context. Cancellation of the lifecycle context requests shutdown through
	// startWorker's watcher, while forceStop cancels retries once a drain
	// deadline expires.
	workerCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))

	return &channelWorker{
		ch:              ch,
		queue:           make(chan bus.OutboundMessage, defaultChannelQueueSize),
		mediaQueue:      make(chan bus.OutboundMediaMessage, defaultChannelQueueSize),
		pendingOutbound: newPendingQueue[bus.OutboundMessage](defaultChannelPendingSize),
		pendingMedia:    newPendingQueue[bus.OutboundMediaMessage](defaultChannelPendingSize),
		done:            make(chan struct{}),
		mediaDone:       make(chan struct{}),
		stop:            make(chan struct{}),
		ctx:             workerCtx,
		cancel:          cancel,
		limiter:         rate.NewLimiter(rate.Limit(rateVal), burst),
	}
}

// startWorker launches the per-channel workers and the pumps that move queued
// messages from the non-blocking pending buffers into them.
func (m *Manager) startWorker(parentCtx context.Context, name string, w *channelWorker) {
	w.onOutboundDrop = func(msg bus.OutboundMessage, err error) {
		m.reportOutboundDrop(name, msg, err)
	}
	w.onMediaDrop = func(msg bus.OutboundMediaMessage, err error) {
		m.reportOutboundMediaDrop(name, msg, err)
	}
	if parentCtx != nil {
		// Turn lifecycle cancellation into a graceful shutdown of the worker
		// instead of canceling its in-flight sends mid-flight.
		go func() {
			select {
			case <-parentCtx.Done():
				w.shutdown()
			case <-w.stop:
			}
		}()
	}
	// Start the pumps before the workers so pumpsDone is visible to them before
	// they can observe a shutdown.
	w.startPumps(w.ctx)
	go m.runWorker(w.ctx, name, w)
	go m.runMediaWorker(w.ctx, name, w)
}

// runWorker processes outbound messages for a single channel.
// Message processing follows this order:
//  1. SplitByMarker (if enabled in config) - LLM semantic marker-based splitting
//  2. SplitMessage - channel-specific length-based splitting (MaxMessageLength)
func (m *Manager) runWorker(ctx context.Context, name string, w *channelWorker) {
	defer close(w.done)
	for {
		// Check cancellation before selecting on the queue: once the worker's
		// context ends the queue cannot be drained, so every remaining message
		// must be reported as dropped rather than silently processed.
		if ctx.Err() != nil {
			w.shutdown()
			m.discardOutboundWorker(name, w)
			return
		}
		select {
		case msg := <-w.queue:
			m.processOutboundMessage(ctx, name, w, msg)
		case <-w.stop:
			m.drainOutboundWorker(ctx, name, w)
			return
		case <-ctx.Done():
			w.shutdown()
			m.discardOutboundWorker(name, w)
			return
		}
	}
}

func (m *Manager) processOutboundMessage(
	ctx context.Context,
	name string,
	w *channelWorker,
	msg bus.OutboundMessage,
) {
	maxLen := 0
	if mlp, ok := w.ch.(MessageLengthProvider); ok {
		maxLen = mlp.MaxMessageLength()
	}

	// Collect all message chunks to send
	var chunks []string

	// Step 1: Try marker-based splitting if enabled.
	// Tool feedback must stay a single message, so it skips marker splitting.
	// Stream-final duplicate responses must also stay intact so preSend can
	// consume the whole final message before any marker chunk leaks.
	if m.finalizedStreamActiveForMessage(name, msg) {
		chunks = []string{msg.Content}
	} else if currentCfg := m.config.Load(); currentCfg != nil && currentCfg.Agents.Defaults.SplitOnMarker && !bus.OutboundMessageIsToolFeedback(msg) {
		if markerChunks := SplitByMarker(msg.Content); len(markerChunks) > 1 {
			for _, chunk := range markerChunks {
				chunkMsg := msg
				chunkMsg.Content = chunk
				chunks = append(chunks, splitOutboundMessageContent(chunkMsg, maxLen)...)
			}
		}
	}

	// Step 2: Fallback to length-based splitting if no chunks from marker
	if len(chunks) == 0 {
		chunks = splitOutboundMessageContent(msg, maxLen)
	}

	// Step 3: Send all chunks with a minimum gap between them so a
	// long reply does not consume the platform's per-chat budget in
	// one burst.
	for i, chunk := range chunks {
		if i > 0 && !waitChunkSpacing(ctx) {
			return
		}
		chunkMsg := msg
		chunkMsg.Content = chunk
		_, _ = m.sendWithRetry(ctx, name, w, chunkMsg)
	}
}

// drainOutboundWorker drains accepted messages after shutdown until the pumps
// have stopped handing messages off and the worker queue is empty. Waiting for
// pumpsDone guarantees a pump cannot enqueue a message after the worker exits.
func (m *Manager) drainOutboundWorker(ctx context.Context, name string, w *channelWorker) {
	pumpsDone := w.pumpsFinished()
	for {
		if ctx.Err() != nil {
			m.discardOutboundWorker(name, w)
			return
		}
		select {
		case msg := <-w.queue:
			m.processOutboundMessage(ctx, name, w, msg)
		case <-pumpsDone:
			// Pumps have exited: no more messages can be handed off, so drain
			// the remaining buffered messages and stop.
			for {
				if ctx.Err() != nil {
					m.discardOutboundWorker(name, w)
					return
				}
				select {
				case msg := <-w.queue:
					m.processOutboundMessage(ctx, name, w, msg)
				default:
					return
				}
			}
		case <-ctx.Done():
			m.discardOutboundWorker(name, w)
			return
		}
	}
}

// discardOutboundWorker reports every queued outbound message that will not be
// sent, including messages racing in from a pump that is still exiting.
func (m *Manager) discardOutboundWorker(name string, w *channelWorker) {
	pumpsDone := w.pumpsFinished()
	for {
		select {
		case msg := <-w.queue:
			m.reportOutboundWorkerDrop(name, w, msg, errPendingQueueClosed)
		case <-pumpsDone:
			for {
				select {
				case msg := <-w.queue:
					m.reportOutboundWorkerDrop(name, w, msg, errPendingQueueClosed)
				default:
					return
				}
			}
		}
	}
}

func (m *Manager) reportOutboundWorkerDrop(
	name string,
	w *channelWorker,
	msg bus.OutboundMessage,
	err error,
) {
	if w != nil && w.onOutboundDrop != nil {
		w.onOutboundDrop(msg, err)
		return
	}
	m.reportOutboundDrop(name, msg, err)
}

func (m *Manager) reportMediaWorkerDrop(
	name string,
	w *channelWorker,
	msg bus.OutboundMediaMessage,
	err error,
) {
	if w != nil && w.onMediaDrop != nil {
		w.onMediaDrop(msg, err)
		return
	}
	m.reportOutboundMediaDrop(name, msg, err)
}

func (m *Manager) finalizedStreamActiveForMessage(channelName string, msg bus.OutboundMessage) bool {
	if m == nil || !outboundMessageIsFinal(msg) {
		return false
	}
	chatID := outboundMessageChatID(msg)
	if strings.TrimSpace(channelName) == "" || strings.TrimSpace(chatID) == "" {
		return false
	}
	_, active := m.streamActive.Load(streamSuppressionKey(channelName, chatID, msg.SessionKey))
	return active
}

// splitOutboundMessageContent splits regular outbound content by maxLen, but
// keeps tool feedback in a single message by truncating the explanation body.
func splitOutboundMessageContent(msg bus.OutboundMessage, maxLen int) []string {
	if maxLen > 0 {
		if bus.OutboundMessageIsToolFeedback(msg) {
			animationSafeLen := maxLen - MaxToolFeedbackAnimationFrameLength()
			if animationSafeLen <= 0 {
				animationSafeLen = maxLen
			}
			if len([]rune(msg.Content)) > animationSafeLen {
				return []string{utils.FitToolFeedbackMessage(msg.Content, animationSafeLen)}
			}
			return []string{msg.Content}
		}
		if len([]rune(msg.Content)) > maxLen {
			return SplitMessage(msg.Content, maxLen)
		}
	}
	return []string{msg.Content}
}

// rateLimitBackoff returns the wait before retrying a rate-limited send.
// Channels that report the platform-requested retry window get it honored,
// capped so a long server-side ban cannot stall a worker indefinitely.
func rateLimitBackoff(err error) time.Duration {
	delay := rateLimitDelay
	if requested, ok := RateLimitRetryAfter(err); ok {
		delay = requested
	}
	return min(delay, maxRateLimitDelay)
}

// waitChunkSpacing pauses between chunks of the same logical message.
// Returns false when the context ends before the pause completes.
func waitChunkSpacing(ctx context.Context) bool {
	select {
	case <-time.After(chunkSpacing):
		return true
	case <-ctx.Done():
		return false
	}
}

// sendWithRetry sends a message through the channel with rate limiting and
// retry logic. It classifies errors to determine the retry strategy:
//   - ErrNotRunning / ErrSendFailed: permanent, no retry
//   - ErrRateLimit: fixed delay retry
//   - ErrTemporary / unknown: exponential backoff retry
func (m *Manager) sendWithRetry(
	ctx context.Context,
	name string,
	w *channelWorker,
	msg bus.OutboundMessage,
) ([]string, error) {
	// Rate limit: wait for token
	if err := w.limiter.Wait(ctx); err != nil {
		// ctx canceled, shutting down
		m.publishChannelEvent(
			runtimeevents.KindChannelRateLimited,
			name,
			scopeFromOutboundContext(msg.Context),
			runtimeevents.SeverityWarn,
			ChannelOutboundPayload{
				ContentLen:       len([]rune(msg.Content)),
				ReplyToMessageID: msg.ReplyToMessageID,
				Error:            err.Error(),
			},
		)
		return nil, err
	}

	// Pre-send: stop typing and try to edit placeholder
	if msgIDs, handled := m.preSend(ctx, name, msg, w.ch); handled {
		m.publishOutboundSent(name, msg, msgIDs)
		return msgIDs, nil
	}

	var lastErr error
	var msgIDs []string
	for attempt := 0; attempt <= maxRetries; attempt++ {
		msgIDs, lastErr = w.ch.Send(ctx, msg)
		if lastErr == nil {
			m.publishOutboundSent(name, msg, msgIDs)
			return msgIDs, nil
		}

		// Permanent failures — don't retry
		if errors.Is(lastErr, ErrNotRunning) || errors.Is(lastErr, ErrSendFailed) {
			break
		}

		// Last attempt exhausted — don't sleep
		if attempt == maxRetries {
			break
		}

		// Rate limit error — honor the platform-requested delay when present
		if errors.Is(lastErr, ErrRateLimit) {
			select {
			case <-time.After(rateLimitBackoff(lastErr)):
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}

		// ErrTemporary or unknown error — exponential backoff
		backoff := min(time.Duration(float64(baseBackoff)*math.Pow(2, float64(attempt))), maxBackoff)
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	// All retries exhausted or permanent failure
	logger.ErrorCF("channels", "Send failed", map[string]any{
		"channel": name,
		"chat_id": outboundMessageChatID(msg),
		"error":   lastErr.Error(),
		"retries": maxRetries,
	})
	m.publishOutboundFailed(name, msg, lastErr, false)

	return nil, lastErr
}

func dispatchLoop[M any](
	ctx context.Context,
	m *Manager,
	ch <-chan M,
	getChannel func(M) string,
	enqueue func(context.Context, *channelWorker, M) bool,
	startMsg, stopMsg, unknownMsg, noWorkerMsg string,
) {
	logger.InfoC("channels", startMsg)

	for {
		select {
		case <-ctx.Done():
			logger.InfoC("channels", stopMsg)
			return

		case msg, ok := <-ch:
			if !ok {
				logger.InfoC("channels", stopMsg)
				return
			}

			channel := getChannel(msg)

			// Silently skip internal channels
			if constants.IsInternalChannel(channel) {
				continue
			}

			m.mu.RLock()
			_, exists := m.channels[channel]
			w, wExists := m.workers[channel]
			m.mu.RUnlock()

			if !exists {
				logger.WarnCF("channels", unknownMsg, map[string]any{"channel": channel})
				continue
			}

			if wExists && w != nil {
				if !enqueue(ctx, w, msg) {
					return
				}
			} else if exists {
				logger.WarnCF("channels", noWorkerMsg, map[string]any{"channel": channel})
			}
		}
	}
}

func (m *Manager) dispatchOutbound(ctx context.Context) {
	dispatchLoop(
		ctx, m,
		m.bus.OutboundChan(),
		func(msg bus.OutboundMessage) string { return outboundMessageChannel(msg) },
		func(ctx context.Context, w *channelWorker, msg bus.OutboundMessage) bool {
			channel := outboundMessageChannel(msg)
			if ctx.Err() != nil {
				m.reportOutboundDrop(channel, msg, errPendingQueueClosed)
				return false
			}
			if err := w.enqueueOutbound(msg); err != nil {
				m.reportOutboundDrop(channel, msg, err)
				return true
			}
			m.publishOutboundQueued(channel, msg)
			return true
		},
		"Outbound dispatcher started",
		"Outbound dispatcher stopped",
		"Unknown channel for outbound message",
		"Channel has no active worker, skipping message",
	)
}

func (m *Manager) dispatchOutboundMedia(ctx context.Context) {
	dispatchLoop(
		ctx, m,
		m.bus.OutboundMediaChan(),
		func(msg bus.OutboundMediaMessage) string { return outboundMediaChannel(msg) },
		func(ctx context.Context, w *channelWorker, msg bus.OutboundMediaMessage) bool {
			channel := outboundMediaChannel(msg)
			if ctx.Err() != nil {
				m.reportOutboundMediaDrop(channel, msg, errPendingQueueClosed)
				return false
			}
			if err := w.enqueueMedia(msg); err != nil {
				m.reportOutboundMediaDrop(channel, msg, err)
				return true
			}
			m.publishOutboundMediaQueued(channel, msg)
			return true
		},
		"Outbound media dispatcher started",
		"Outbound media dispatcher stopped",
		"Unknown channel for outbound media message",
		"Channel has no active worker, skipping media message",
	)
}

func (m *Manager) reportOutboundDrop(
	channelName string,
	msg bus.OutboundMessage,
	err error,
) {
	logger.WarnCF("channels", "Dropping outbound message", map[string]any{
		"channel": channelName,
		"chat_id": outboundMessageChatID(msg),
		"error":   err.Error(),
	})
	m.publishOutboundDropped(channelName, msg, err)
}

func (m *Manager) reportOutboundMediaDrop(
	channelName string,
	msg bus.OutboundMediaMessage,
	err error,
) {
	logger.WarnCF("channels", "Dropping outbound media message", map[string]any{
		"channel": channelName,
		"chat_id": outboundMediaChatID(msg),
		"error":   err.Error(),
	})
	m.publishOutboundMediaDropped(channelName, msg, err)
}

// runMediaWorker processes outbound media messages for a single channel.
func (m *Manager) runMediaWorker(ctx context.Context, name string, w *channelWorker) {
	defer close(w.mediaDone)
	for {
		if ctx.Err() != nil {
			w.shutdown()
			m.discardMediaWorker(name, w)
			return
		}
		select {
		case msg := <-w.mediaQueue:
			m.processMediaMessage(ctx, name, w, msg)
		case <-w.stop:
			m.drainMediaWorker(ctx, name, w)
			return
		case <-ctx.Done():
			w.shutdown()
			m.discardMediaWorker(name, w)
			return
		}
	}
}

func (m *Manager) processMediaMessage(
	ctx context.Context,
	name string,
	w *channelWorker,
	msg bus.OutboundMediaMessage,
) {
	_, _ = m.sendMediaWithRetry(ctx, name, w, msg)
}

func (m *Manager) drainMediaWorker(ctx context.Context, name string, w *channelWorker) {
	pumpsDone := w.pumpsFinished()
	for {
		if ctx.Err() != nil {
			m.discardMediaWorker(name, w)
			return
		}
		select {
		case msg := <-w.mediaQueue:
			m.processMediaMessage(ctx, name, w, msg)
		case <-pumpsDone:
			for {
				if ctx.Err() != nil {
					m.discardMediaWorker(name, w)
					return
				}
				select {
				case msg := <-w.mediaQueue:
					m.processMediaMessage(ctx, name, w, msg)
				default:
					return
				}
			}
		case <-ctx.Done():
			m.discardMediaWorker(name, w)
			return
		}
	}
}

func (m *Manager) discardMediaWorker(name string, w *channelWorker) {
	pumpsDone := w.pumpsFinished()
	for {
		select {
		case msg := <-w.mediaQueue:
			m.reportMediaWorkerDrop(name, w, msg, errPendingQueueClosed)
		case <-pumpsDone:
			for {
				select {
				case msg := <-w.mediaQueue:
					m.reportMediaWorkerDrop(name, w, msg, errPendingQueueClosed)
				default:
					return
				}
			}
		}
	}
}

// sendMediaWithRetry sends a media message through the channel with rate limiting and
// retry logic. It returns the message IDs and nil on success, or nil and the last error
// after retries, including when the channel does not support MediaSender.
func (m *Manager) sendMediaWithRetry(
	ctx context.Context,
	name string,
	w *channelWorker,
	msg bus.OutboundMediaMessage,
) ([]string, error) {
	ms, ok := w.ch.(MediaSender)
	if !ok {
		err := fmt.Errorf("channel %q does not support media sending", name)
		logger.WarnCF("channels", "Channel does not support MediaSender", map[string]any{
			"channel": name,
			"error":   err.Error(),
		})
		return nil, err
	}

	// Rate limit: wait for token
	if err := w.limiter.Wait(ctx); err != nil {
		m.publishChannelEvent(
			runtimeevents.KindChannelRateLimited,
			name,
			scopeFromOutboundContext(msg.Context),
			runtimeevents.SeverityWarn,
			ChannelOutboundPayload{
				Media: true,
				Error: err.Error(),
			},
		)
		return nil, err
	}

	// Pre-send: stop typing and clean up any placeholder before sending media.
	m.preSendMedia(ctx, name, msg, w.ch)

	var lastErr error
	var msgIDs []string
	for attempt := 0; attempt <= maxRetries; attempt++ {
		msgIDs, lastErr = ms.SendMedia(ctx, msg)
		if lastErr == nil {
			m.publishOutboundMediaSent(name, msg, msgIDs)
			return msgIDs, nil
		}

		// Permanent failures — don't retry
		if errors.Is(lastErr, ErrNotRunning) || errors.Is(lastErr, ErrSendFailed) {
			break
		}

		// Last attempt exhausted — don't sleep
		if attempt == maxRetries {
			break
		}

		// Rate limit error — honor the platform-requested delay when present
		if errors.Is(lastErr, ErrRateLimit) {
			select {
			case <-time.After(rateLimitBackoff(lastErr)):
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}

		// ErrTemporary or unknown error — exponential backoff
		backoff := min(time.Duration(float64(baseBackoff)*math.Pow(2, float64(attempt))), maxBackoff)
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	// All retries exhausted or permanent failure
	logger.ErrorCF("channels", "SendMedia failed", map[string]any{
		"channel": name,
		"chat_id": outboundMediaChatID(msg),
		"error":   lastErr.Error(),
		"retries": maxRetries,
	})
	m.publishOutboundMediaFailed(name, msg, lastErr)
	return nil, lastErr
}

// runTTLJanitor periodically scans the typingStops, placeholders, and stream
// tombstone maps and evicts entries that have exceeded their TTL. This prevents
// memory accumulation when outbound paths fail to trigger preSend (e.g. LLM errors).
func (m *Manager) runTTLJanitor(ctx context.Context) {
	interval := janitorInterval
	if cfg := m.config.Load(); cfg != nil {
		interval = cfg.Power.ScalePollInterval(interval)
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			m.typingStops.Range(func(key, value any) bool {
				if entry, ok := value.(typingEntry); ok {
					if now.Sub(entry.createdAt) > typingStopTTL {
						if _, loaded := m.typingStops.LoadAndDelete(key); loaded {
							entry.stop() // idempotent, safe
						}
					}
				}
				return true
			})
			m.reactionUndos.Range(func(key, value any) bool {
				if entry, ok := value.(reactionEntry); ok {
					if now.Sub(entry.createdAt) > typingStopTTL {
						if _, loaded := m.reactionUndos.LoadAndDelete(key); loaded {
							entry.undo() // idempotent, safe
						}
					}
				}
				return true
			})
			m.placeholders.Range(func(key, value any) bool {
				if entry, ok := value.(placeholderEntry); ok {
					if now.Sub(entry.createdAt) > placeholderTTL {
						m.placeholders.Delete(key)
					}
				}
				return true
			})
			m.streamAuxiliaryTombstones.Range(func(key, value any) bool {
				if createdAt, ok := value.(time.Time); !ok || now.Sub(createdAt) > streamAuxiliaryTombstoneTTL {
					m.streamAuxiliaryTombstones.Delete(key)
				}
				return true
			})
		}
	}
}

func (m *Manager) GetChannel(name string) (Channel, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	channel, ok := m.channels[name]
	return channel, ok
}

func (m *Manager) GetEnabledChannels() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()

	names := make([]string, 0, len(m.channels))
	for name := range m.channels {
		names = append(names, name)
	}
	return names
}

// Reload updates the config reference without restarting channels.
// This is used when channel config hasn't changed but other parts of the config have.
func (m *Manager) Reload(ctx context.Context, cfg *config.Config) error {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	type retiredInstance struct {
		name    string
		channel Channel
		worker  *channelWorker
	}

	// Snapshot the instances being retired before initChannels replaces them
	// under the same name. A channel whose settings changed appears in both
	// `removed` and `added`, so cleanup must release exactly these instances
	// and leave the replacement channel and worker untouched.
	m.mu.Lock()
	oldConfig := m.config.Load()
	added, removed := compareChannelConfigs(m.channelConfigs, cfg.Channels)
	retired := make([]retiredInstance, 0, len(removed))
	for _, name := range removed {
		retired = append(retired, retiredInstance{
			name:    name,
			channel: m.channels[name],
			worker:  m.workers[name],
		})
	}
	m.mu.Unlock()

	// Update config early: initChannel uses m.config via factory(m.config, m.bus).
	m.config.Store(cfg)

	// Build the config for the added channels before stopping anything: a
	// failure here must leave the running channels untouched, because the
	// stopped ones are never restarted on the error path.
	cc, err := toChannelConfig(cfg, added)
	if err != nil {
		logger.ErrorC("channels", fmt.Sprintf("toChannelConfig error: %v", err))
		m.config.Store(oldConfig)
		return err
	}

	deferFuncs := make([]func(), 0, len(retired)+len(added))
	for _, instance := range retired {
		name := instance.name
		channel := instance.channel
		worker := instance.worker
		logger.InfoCF("channels", "Stopping channel", map[string]any{
			"channel": name,
		})
		if channel != nil {
			if m.ipcOnly && m.mux != nil {
				m.unregisterChannelHTTPHandler(name, channel)
			}
			// Stop outside m.mu: a slow shutdown must not block outbound
			// routing for the channels that remain active.
			if stopErr := channel.Stop(ctx); stopErr != nil {
				logger.ErrorCF("channels", "Error stopping channel", map[string]any{
					"channel": name,
					"error":   stopErr.Error(),
				})
			}
		}
		deferFuncs = append(deferFuncs, func() {
			m.retireChannelInstance(name, channel, worker)
		})
	}

	// Reuse the manager lifecycle context so workers added during a reload are
	// canceled by StopAll together with the startup dispatchers. Allocating a
	// fresh context here would orphan the previous cancel func on every reload.
	// When none exists yet, detach it from ctx: that is the caller's (possibly
	// request-scoped) context, and the workers must outlive it. StopAll cancels
	// the lifecycle context through dispatchTask.
	m.mu.Lock()
	dispatchCtx := m.dispatchCtx
	var cancelCreated context.CancelFunc
	if dispatchCtx == nil {
		dispatchCtx, cancelCreated = context.WithCancel(context.WithoutCancel(ctx))
		m.dispatchCtx = dispatchCtx
		m.dispatchTask = &asyncTask{cancel: cancelCreated}
	}
	err = m.initChannels(cc)
	m.mu.Unlock()
	if err != nil {
		logger.ErrorC("channels", fmt.Sprintf("initChannels error: %v", err))
		m.config.Store(oldConfig)
		if cancelCreated != nil {
			cancelCreated()
			m.mu.Lock()
			m.dispatchCtx = nil
			m.dispatchTask = nil
			m.mu.Unlock()
		}
		return err
	}
	for _, name := range added {
		// An enabled channel can have a config hash without an instance when it
		// failed its readiness check or its factory: initChannels skips it. A
		// config-changing reload must not dereference that missing instance.
		m.mu.RLock()
		channel, ok := m.channels[name]
		m.mu.RUnlock()
		if !ok || channel == nil {
			logger.WarnCF("channels", "Channel not initialized, skipping start", map[string]any{
				"channel": name,
			})
			continue
		}
		logger.InfoCF("channels", "Starting channel", map[string]any{
			"channel": name,
		})
		// Start outside m.mu for the same reason as Stop above.
		if err := m.startChannel(ctx, dispatchCtx, name, channel); err != nil {
			logger.ErrorCF("channels", "Failed to start channel", map[string]any{
				"channel": name,
				"error":   err.Error(),
			})
			m.publishChannelEvent(
				runtimeevents.KindChannelLifecycleStartFailed,
				name,
				runtimeevents.Scope{Channel: name},
				runtimeevents.SeverityError,
				ChannelLifecyclePayload{Type: channelTypeForEvent(m, name), Error: err.Error()},
			)
			continue
		}
		// Lazily create worker only after channel starts successfully
		channelType := name
		if currentCfg := m.config.Load(); currentCfg != nil {
			if bc := currentCfg.Channels.Get(name); bc != nil && bc.Type != "" {
				channelType = bc.Type
			}
		}
		w := newChannelWorker(dispatchCtx, name, channel, channelType)
		m.mu.Lock()
		m.workers[name] = w
		m.mu.Unlock()
		m.startWorker(dispatchCtx, name, w)
		m.publishChannelEvent(
			runtimeevents.KindChannelLifecycleStarted,
			name,
			runtimeevents.Scope{Channel: name},
			runtimeevents.SeverityInfo,
			ChannelLifecyclePayload{Type: channelType},
		)
		if !m.ipcOnly {
			channelName := name
			startedChannel := channel
			deferFuncs = append(deferFuncs, func() {
				m.RegisterChannel(channelName, startedChannel)
			})
		}
	}

	// Commit config snapshot only on full success.
	m.mu.Lock()
	m.channelConfigs = cfg.Channels
	m.mu.Unlock()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				logger.ErrorCF("channels", "channel registration goroutine panic recovered",
					map[string]any{
						"panic": fmt.Sprintf("%v", r),
						"stack": string(debug.Stack()),
					})
			}
		}()
		for _, f := range deferFuncs {
			f()
		}
	}()
	return nil
}

func (m *Manager) RegisterChannel(name string, channel Channel) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.channels[name] = channel
	if m.mux != nil {
		m.registerChannelHTTPHandler(name, channel)
	}
}

// drainWorker gracefully stops a worker and waits, bounded by ctx, for both
// its outbound and media goroutines to finish. If the deadline is reached the
// worker's context is canceled so retries and rate-limit waits stop promptly;
// a Send that ignores its context can still outlive this call, but the caller
// is no longer blocked indefinitely.
func (m *Manager) drainWorker(ctx context.Context, name string, w *channelWorker) bool {
	if w == nil {
		return true
	}
	w.shutdown()
	drained := true
	if !waitWorkerPumps(ctx, w) {
		drained = false
	} else if !waitWorkerDone(ctx, w.done) {
		drained = false
	} else if !waitWorkerDone(ctx, w.mediaDone) {
		drained = false
	}
	if !drained {
		logger.WarnCF("channels", "Worker drain exceeded deadline; canceling", map[string]any{
			"channel": name,
			"timeout": channelDrainTimeout.String(),
		})
		w.forceStop()
		return false
	}
	w.forceStop() // release the per-worker context now that both loops exited
	return true
}

func waitWorkerPumps(ctx context.Context, w *channelWorker) bool {
	done := make(chan struct{})
	go func() {
		w.pumpWG.Wait()
		close(done)
	}()
	return waitWorkerDone(ctx, done)
}

func waitWorkerDone(ctx context.Context, done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}

// retireChannelInstance releases the resources of a channel instance that was
// removed or replaced during a reload. Unlike UnregisterChannel it only clears
// the manager maps when they still reference the retired instances, so a
// replacement registered under the same name (config changed) keeps its own
// channel and worker. It must run without holding m.mu: draining the retired
// worker can take as long as its in-flight send retries, and the outbound
// dispatchers need m.mu.RLock to route messages for every other channel. The
// dispatchers tolerate a worker that is shutting down: enqueue rejects messages
// for a closed pending queue and the dispatcher reports the drop, so only the
// map mutations below take the lock.
func (m *Manager) retireChannelInstance(name string, channel Channel, worker *channelWorker) {
	if worker != nil {
		drainCtx, cancel := context.WithTimeout(context.Background(), channelDrainTimeout)
		m.drainWorker(drainCtx, name, worker)
		cancel()
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if worker != nil && m.workers[name] == worker {
		delete(m.workers, name)
	}
	if channel != nil && m.channels[name] == channel {
		if m.mux != nil {
			m.unregisterChannelHTTPHandler(name, channel)
		}
		delete(m.channels, name)
	}
}

// SendMessage sends an outbound message synchronously through the channel
// worker's rate limiter and retry logic. It blocks until the message is
// delivered (or all retries are exhausted), which preserves ordering when
// a subsequent operation depends on the message having been sent.
func (m *Manager) SendMessage(ctx context.Context, msg bus.OutboundMessage) error {
	msg = bus.NormalizeOutboundMessage(msg)
	channelName := outboundMessageChannel(msg)

	m.mu.RLock()
	_, exists := m.channels[channelName]
	w, wExists := m.workers[channelName]
	m.mu.RUnlock()

	if !exists {
		return fmt.Errorf("channel %s not found", channelName)
	}
	if !wExists || w == nil {
		return fmt.Errorf("channel %s has no active worker", channelName)
	}

	maxLen := 0
	if mlp, ok := w.ch.(MessageLengthProvider); ok {
		maxLen = mlp.MaxMessageLength()
	}
	chunks := splitOutboundMessageContent(msg, maxLen)
	if len(chunks) > 1 {
		for i, chunk := range chunks {
			if i > 0 && !waitChunkSpacing(ctx) {
				return ctx.Err()
			}
			chunkMsg := msg
			chunkMsg.Content = chunk
			if _, err := m.sendWithRetry(ctx, channelName, w, chunkMsg); err != nil {
				return fmt.Errorf("send chunk %d/%d to %s:%s: %w",
					i+1, len(chunks), channelName, outboundMessageChatID(msg), err)
			}
		}
		return nil
	}
	if len(chunks) == 1 {
		msg.Content = chunks[0]
	}
	if _, err := m.sendWithRetry(ctx, channelName, w, msg); err != nil {
		return fmt.Errorf("send to %s:%s: %w", channelName, outboundMessageChatID(msg), err)
	}
	return nil
}

// SendMedia sends outbound media synchronously through the channel worker's
// rate limiter and retry logic. It blocks until the media is delivered (or all
// retries are exhausted), which preserves ordering when later agent behavior
// depends on actual media delivery.
func (m *Manager) SendMedia(ctx context.Context, msg bus.OutboundMediaMessage) error {
	msg = bus.NormalizeOutboundMediaMessage(msg)
	channelName := outboundMediaChannel(msg)

	m.mu.RLock()
	_, exists := m.channels[channelName]
	w, wExists := m.workers[channelName]
	m.mu.RUnlock()

	if !exists {
		return fmt.Errorf("channel %s not found", channelName)
	}
	if !wExists || w == nil {
		return fmt.Errorf("channel %s has no active worker", channelName)
	}

	_, err := m.sendMediaWithRetry(ctx, channelName, w, msg)
	return err
}
