package integrationtools

import (
	"context"
	"fmt"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/channels"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// ReactionCallback adds the channel's default acknowledgment reaction.
type ReactionCallback func(ctx context.Context, channel, chatID, messageID string) error

// EmojiReactionCallback adds a caller-chosen reaction from the canonical set.
type EmojiReactionCallback func(
	ctx context.Context,
	channel, chatID, messageID string,
	emoji channels.ReactionEmoji,
) error

type ReactionTool struct {
	reactionCallback      ReactionCallback
	emojiReactionCallback EmojiReactionCallback
}

func NewReactionTool() *ReactionTool {
	return &ReactionTool{}
}

func (t *ReactionTool) Name() string {
	return "reaction"
}

func (t *ReactionTool) Description() string {
	return "Add a reaction to a message. Defaults to the current inbound message when message_id is omitted. " +
		"Optionally choose an emoji from 👍 ❤️ 😂 🎉 👀 ✅ ❌ 🙏 🔥; channels may support a subset."
}

func (t *ReactionTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"message_id": map[string]any{
				"type":        "string",
				"description": "Optional: target message ID; defaults to the current inbound message",
			},
			"channel": map[string]any{
				"type":        "string",
				"description": "Optional: target channel (telegram, whatsapp, etc.)",
			},
			"chat_id": map[string]any{
				"type":        "string",
				"description": "Optional: target chat/user ID",
			},
			"emoji": map[string]any{
				"type": "string",
				"description": "Optional: reaction emoji (👍 ❤️ 😂 🎉 👀 ✅ ❌ 🙏 🔥) or a shortcode such as " +
					":thumbsup:. Omit for the channel's default acknowledgment reaction.",
			},
		},
	}
}

// SetReactionCallback sets the callback used when no emoji is specified.
func (t *ReactionTool) SetReactionCallback(callback ReactionCallback) {
	t.reactionCallback = callback
}

// SetEmojiReactionCallback sets the callback used when the model chooses an emoji.
func (t *ReactionTool) SetEmojiReactionCallback(callback EmojiReactionCallback) {
	t.emojiReactionCallback = callback
}

func (t *ReactionTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	channel, _ := args["channel"].(string)
	chatID, _ := args["chat_id"].(string)
	messageID, _ := args["message_id"].(string)
	emojiArg, _ := args["emoji"].(string)

	if channel == "" {
		channel = toolshared.ToolChannel(ctx)
	}
	if chatID == "" {
		chatID = toolshared.ToolChatID(ctx)
	}
	if messageID == "" {
		messageID = toolshared.ToolMessageID(ctx)
	}

	if channel == "" || chatID == "" {
		return &toolshared.ToolResult{ForLLM: "No target channel/chat specified", IsError: true}
	}
	if messageID == "" {
		return &toolshared.ToolResult{ForLLM: "message_id is required", IsError: true}
	}

	var emoji channels.ReactionEmoji
	if strings.TrimSpace(emojiArg) != "" {
		normalized, ok := channels.NormalizeReactionEmoji(emojiArg)
		if !ok {
			return &toolshared.ToolResult{
				ForLLM: fmt.Sprintf(
					"unsupported emoji %q; supported: %s",
					strings.TrimSpace(emojiArg),
					supportedEmojiList(),
				),
				IsError: true,
			}
		}
		emoji = normalized
	}

	if emoji != "" {
		if t.emojiReactionCallback == nil {
			return &toolshared.ToolResult{ForLLM: "Custom reactions not configured", IsError: true}
		}
		if err := t.emojiReactionCallback(ctx, channel, chatID, messageID, emoji); err != nil {
			return &toolshared.ToolResult{
				ForLLM:  fmt.Sprintf("adding reaction: %v", err),
				IsError: true,
				Err:     err,
			}
		}
		return &toolshared.ToolResult{
			ForLLM: fmt.Sprintf("Reaction %s added to %s:%s message %s", emoji, channel, chatID, messageID),
			Silent: true,
		}
	}

	if t.reactionCallback == nil {
		return &toolshared.ToolResult{ForLLM: "Reaction not configured", IsError: true}
	}
	if err := t.reactionCallback(ctx, channel, chatID, messageID); err != nil {
		return &toolshared.ToolResult{
			ForLLM:  fmt.Sprintf("adding reaction: %v", err),
			IsError: true,
			Err:     err,
		}
	}

	return &toolshared.ToolResult{
		ForLLM: fmt.Sprintf("Reaction added to %s:%s message %s", channel, chatID, messageID),
		Silent: true,
	}
}

func supportedEmojiList() string {
	emojis := channels.SupportedReactionEmojis()
	parts := make([]string, 0, len(emojis))
	for _, emoji := range emojis {
		parts = append(parts, string(emoji))
	}
	return strings.Join(parts, " ")
}
