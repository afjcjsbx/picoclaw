package integrationtools

import (
	"context"
	"fmt"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type ReactionCallback func(ctx context.Context, channel, chatID, messageID string) error

type ReactionTool struct {
	reactionCallback ReactionCallback
	resolveTarget    OutboundTargetResolver
}

func NewReactionTool() *ReactionTool {
	return &ReactionTool{}
}

func (t *ReactionTool) Name() string {
	return "reaction"
}

func (t *ReactionTool) Description() string {
	return "Add a reaction to a message. Defaults to the current inbound message when message_id is omitted."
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
				"description": "Optional: target chat/user ID or a configured outbound_targets alias for the target channel. Defaults to the current conversation when channel is omitted or matches the current channel; required when targeting a different channel",
			},
		},
	}
}

func (t *ReactionTool) SetReactionCallback(callback ReactionCallback) {
	t.reactionCallback = callback
}

// SetOutboundTargetResolver configures alias-to-chat-ID resolution for the
// reaction tool's chat_id argument.
func (t *ReactionTool) SetOutboundTargetResolver(resolver OutboundTargetResolver) {
	t.resolveTarget = resolver
}

func (t *ReactionTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	channel, _ := args["channel"].(string)
	chatID, _ := args["chat_id"].(string)
	messageID, _ := args["message_id"].(string)

	channel, chatID, targetErr := resolveOutboundTarget(ctx, channel, chatID)
	if targetErr != nil {
		return &toolshared.ToolResult{ForLLM: targetErr.Error(), IsError: true}
	}
	requestedChatID := chatID
	destinationChatID := resolveConfiguredChatID(t.resolveTarget, channel, chatID)
	if messageID == "" {
		messageID = toolshared.ToolMessageID(ctx)
	}

	if messageID == "" {
		return &toolshared.ToolResult{ForLLM: "message_id is required", IsError: true}
	}
	if t.reactionCallback == nil {
		return &toolshared.ToolResult{ForLLM: "Reaction not configured", IsError: true}
	}

	if err := t.reactionCallback(ctx, channel, destinationChatID, messageID); err != nil {
		llmErr := sanitizeOutboundError(err, destinationChatID, requestedChatID)
		return &toolshared.ToolResult{
			ForLLM:  fmt.Sprintf("adding reaction: %v", llmErr),
			IsError: true,
			Err:     llmErr,
		}
	}

	return &toolshared.ToolResult{
		ForLLM: fmt.Sprintf("Reaction added to %s:%s message %s", channel, requestedChatID, messageID),
		Silent: true,
	}
}
