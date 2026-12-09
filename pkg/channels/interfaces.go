package channels

import (
	"context"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
)

// TypingCapable — channels that can show a typing/thinking indicator.
// StartTyping begins the indicator and returns a stop function.
// The stop function MUST be idempotent and safe to call multiple times.
type TypingCapable interface {
	StartTyping(ctx context.Context, chatID string) (stop func(), err error)
}

// CompactionState is the lifecycle state reported for an in-conversation
// context-compaction indicator.
type CompactionState string

const (
	// CompactionStateRunning means context summarization is in progress.
	CompactionStateRunning CompactionState = "running"
	// CompactionStateCompleted means a compaction finished and changed the
	// stored context.
	CompactionStateCompleted CompactionState = "completed"
	// CompactionStateIdle means the compaction finished without producing a
	// summary (nothing to compact, throttled, or failed).
	CompactionStateIdle CompactionState = "idle"
)

// CompactionStateCapable — channels that can render an in-conversation
// context-compaction indicator. The agent forwards compaction lifecycle
// updates only to channels implementing this interface; other channels are
// unaffected and never receive the state update as a chat message.
type CompactionStateCapable interface {
	SetCompactionState(ctx context.Context, chatID string, state CompactionState) error
}

// ContextUsageCapable — channels that can render live context-window usage.
// The agent forwards these snapshots only to channels implementing this
// interface; they are UI state updates and never become chat messages.
type ContextUsageCapable interface {
	SetContextUsage(ctx context.Context, chatID string, usage *bus.ContextUsage) error
}

// MessageEditor — channels that can edit an existing message.
// messageID is always string; channels convert platform-specific types internally.
type MessageEditor interface {
	EditMessage(ctx context.Context, chatID string, messageID string, content string) error
}

// MessageEditorWithPayload extends MessageEditor for channels that can update
// structured message metadata in addition to plain text content.
type MessageEditorWithPayload interface {
	EditMessageWithPayload(
		ctx context.Context,
		chatID string,
		messageID string,
		payload map[string]any,
	) error
}

// MessageDeleter — channels that can delete a message by ID.
type MessageDeleter interface {
	DeleteMessage(ctx context.Context, chatID string, messageID string) error
}

// ReactionCapable — channels that can add a reaction (e.g. 👀) to an inbound message.
// ReactToMessage adds a reaction and returns an undo function to remove it.
// The undo function MUST be idempotent and safe to call multiple times.
type ReactionCapable interface {
	ReactToMessage(ctx context.Context, chatID, messageID string) (undo func(), err error)
}

// EmojiReactionCapable — optional extension of ReactionCapable for channels
// that can add a caller-chosen reaction. Implementations MUST return an error
// for emojis they cannot represent instead of silently substituting a
// different one. ReactToMessage keeps using the channel's acknowledgment
// reaction and does not need to delegate to this method.
type EmojiReactionCapable interface {
	ReactToMessageWithEmoji(ctx context.Context, chatID, messageID string, emoji ReactionEmoji) (undo func(), err error)
}

// PlaceholderCapable — channels that can send a placeholder message
// (e.g. "Thinking... 💭") that will later be edited to the actual response.
// The channel MUST also implement MessageEditor for the placeholder to be useful.
// SendPlaceholder returns the platform message ID of the placeholder so that
// Manager.preSend can later edit it via MessageEditor.EditMessage.
type PlaceholderCapable interface {
	SendPlaceholder(ctx context.Context, chatID string) (messageID string, err error)
}

// StreamingCapable — channels that can show partial LLM output in real-time.
// The channel SHOULD gracefully degrade if the platform rejects streaming
// (e.g. Telegram bot without forum mode). In that case, Update becomes a no-op
// and Finalize still delivers the final message.
type StreamingCapable interface {
	BeginStream(ctx context.Context, chatID string) (Streamer, error)
}

// Streamer is defined in pkg/bus to avoid circular imports.
// This alias keeps channel implementations using channels.Streamer unchanged.
type Streamer = bus.Streamer

// PlaceholderRecorder is injected into channels by Manager.
// Channels call these methods on inbound to register typing/placeholder state.
// Manager uses the registered state on outbound to stop typing and edit placeholders.
type PlaceholderRecorder interface {
	RecordPlaceholder(channel, chatID, placeholderID string)
	RecordTypingStop(channel, chatID string, stop func())
	RecordReactionUndo(channel, chatID string, undo func())
}
