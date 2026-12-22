package integrationtools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// OutboundTargetResolver maps a configured destination alias for channel to
// the real platform chat ID. ok is false when target is not a configured alias.
type OutboundTargetResolver func(channel, target string) (string, bool)

// resolveOutboundTarget resolves the destination for outbound tools from the
// explicit arguments and the current conversation context. Omitted arguments
// default to the current conversation, but the current chat ID is only
// inherited when the target channel matches the current conversation's
// channel: chat IDs are channel-scoped, so a cross-channel send must provide
// its own destination chat_id.
func resolveOutboundTarget(ctx context.Context, channel, chatID string) (string, string, error) {
	ctxChannel := toolshared.ToolChannel(ctx)
	if channel == "" {
		channel = ctxChannel
	}
	if chatID == "" && channel == ctxChannel {
		chatID = toolshared.ToolChatID(ctx)
	}
	if channel == "" || chatID == "" {
		if channel != "" && channel != ctxChannel {
			return "", "", fmt.Errorf(
				"chat_id is required when targeting channel %q from a different conversation",
				channel,
			)
		}
		return "", "", fmt.Errorf("No target channel/chat specified")
	}
	return channel, chatID, nil
}

// resolveConfiguredChatID maps a configured alias to its destination chat ID.
// Non-alias values (raw chat IDs) pass through unchanged.
func resolveConfiguredChatID(resolver OutboundTargetResolver, channel, target string) string {
	if resolver == nil {
		return target
	}
	if mapped, ok := resolver(channel, target); ok && strings.TrimSpace(mapped) != "" {
		return mapped
	}
	return target
}

// sanitizeOutboundError keeps resolved destination IDs out of model-visible tool
// errors when the caller addressed the destination through an alias.
func sanitizeOutboundError(err error, destination, display string) error {
	if err == nil || destination == "" || display == "" || destination == display {
		return err
	}
	cleaned := strings.ReplaceAll(err.Error(), destination, display)
	if cleaned == err.Error() {
		return err
	}
	return errors.New(cleaned)
}
