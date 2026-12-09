package integrationtools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/channels"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestReactionTool_Execute_UsesContextMessageIDByDefault(t *testing.T) {
	tool := NewReactionTool()

	var gotChannel, gotChatID, gotMessageID string
	tool.SetReactionCallback(func(ctx context.Context, channel, chatID, messageID string) error {
		gotChannel = channel
		gotChatID = chatID
		gotMessageID = messageID
		return nil
	})

	ctx := toolshared.WithToolInboundContext(context.Background(), "telegram", "chat-1", "msg-100", "")
	result := tool.Execute(ctx, map[string]any{})
	if result.IsError {
		t.Fatalf("expected success, got error: %s", result.ForLLM)
	}
	if gotChannel != "telegram" || gotChatID != "chat-1" || gotMessageID != "msg-100" {
		t.Fatalf("unexpected callback args: channel=%q chatID=%q messageID=%q", gotChannel, gotChatID, gotMessageID)
	}
}

func TestReactionTool_Execute_AllowsExplicitMessageIDOverride(t *testing.T) {
	tool := NewReactionTool()

	var gotMessageID string
	tool.SetReactionCallback(func(ctx context.Context, channel, chatID, messageID string) error {
		gotMessageID = messageID
		return nil
	})

	ctx := toolshared.WithToolInboundContext(context.Background(), "telegram", "chat-1", "msg-context", "")
	result := tool.Execute(ctx, map[string]any{"message_id": "msg-explicit"})
	if result.IsError {
		t.Fatalf("expected success, got error: %s", result.ForLLM)
	}
	if gotMessageID != "msg-explicit" {
		t.Fatalf("expected explicit message id, got %q", gotMessageID)
	}
}

func TestReactionTool_Execute_MissingMessageID(t *testing.T) {
	tool := NewReactionTool()
	tool.SetReactionCallback(func(ctx context.Context, channel, chatID, messageID string) error { return nil })

	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")
	result := tool.Execute(ctx, map[string]any{})
	if !result.IsError {
		t.Fatal("expected error")
	}
	if result.ForLLM != "message_id is required" {
		t.Fatalf("unexpected error message: %q", result.ForLLM)
	}
}

func TestReactionTool_Execute_CallbackError(t *testing.T) {
	tool := NewReactionTool()
	tool.SetReactionCallback(func(ctx context.Context, channel, chatID, messageID string) error {
		return errors.New("unsupported")
	})

	ctx := toolshared.WithToolInboundContext(context.Background(), "telegram", "chat-1", "msg-100", "")
	result := tool.Execute(ctx, map[string]any{})
	if !result.IsError {
		t.Fatal("expected error")
	}
	if result.Err == nil {
		t.Fatal("expected wrapped error")
	}
}

func TestReactionTool_Execute_EmojiNormalizedAndPassedToCallback(t *testing.T) {
	tool := NewReactionTool()

	var gotEmoji channels.ReactionEmoji
	tool.SetEmojiReactionCallback(
		func(ctx context.Context, channel, chatID, messageID string, emoji channels.ReactionEmoji) error {
			gotEmoji = emoji
			return nil
		},
	)

	ctx := toolshared.WithToolInboundContext(context.Background(), "telegram", "chat-1", "msg-100", "")
	result := tool.Execute(ctx, map[string]any{"emoji": ":fire:"})
	if result.IsError {
		t.Fatalf("expected success, got error: %s", result.ForLLM)
	}
	if gotEmoji != channels.ReactionEmojiFire {
		t.Fatalf("expected %q, got %q", channels.ReactionEmojiFire, gotEmoji)
	}
	if !strings.Contains(result.ForLLM, string(channels.ReactionEmojiFire)) {
		t.Fatalf("expected success message to mention the emoji, got %q", result.ForLLM)
	}
}

func TestReactionTool_Execute_UnsupportedEmoji(t *testing.T) {
	tool := NewReactionTool()

	called := false
	tool.SetEmojiReactionCallback(
		func(ctx context.Context, channel, chatID, messageID string, emoji channels.ReactionEmoji) error {
			called = true
			return nil
		},
	)

	ctx := toolshared.WithToolInboundContext(context.Background(), "telegram", "chat-1", "msg-100", "")
	result := tool.Execute(ctx, map[string]any{"emoji": "🚀"})
	if !result.IsError {
		t.Fatal("expected error")
	}
	if called {
		t.Fatal("callback must not run for an unsupported emoji")
	}
	if !strings.Contains(result.ForLLM, "supported:") {
		t.Fatalf("expected supported list in error, got %q", result.ForLLM)
	}
}

func TestReactionTool_Execute_EmojiWithoutCallback(t *testing.T) {
	tool := NewReactionTool()

	ctx := toolshared.WithToolInboundContext(context.Background(), "telegram", "chat-1", "msg-100", "")
	result := tool.Execute(ctx, map[string]any{"emoji": "👍"})
	if !result.IsError {
		t.Fatal("expected error")
	}
	if result.ForLLM != "Custom reactions not configured" {
		t.Fatalf("unexpected error message: %q", result.ForLLM)
	}
}

func TestReactionTool_Execute_EmojiCallbackError(t *testing.T) {
	tool := NewReactionTool()
	tool.SetEmojiReactionCallback(
		func(ctx context.Context, channel, chatID, messageID string, emoji channels.ReactionEmoji) error {
			return errors.New("telegram does not support reaction ✅")
		},
	)

	ctx := toolshared.WithToolInboundContext(context.Background(), "telegram", "chat-1", "msg-100", "")
	result := tool.Execute(ctx, map[string]any{"emoji": "✅"})
	if !result.IsError {
		t.Fatal("expected error")
	}
	if result.Err == nil {
		t.Fatal("expected wrapped error")
	}
	if !strings.Contains(result.ForLLM, "does not support reaction") {
		t.Fatalf("unexpected error message: %q", result.ForLLM)
	}
}

func TestReactionTool_Parameters(t *testing.T) {
	tool := NewReactionTool()
	params := tool.Parameters()

	props, ok := params["properties"].(map[string]any)
	if !ok {
		t.Fatal("expected properties map")
	}
	if _, ok := props["message_id"]; !ok {
		t.Fatal("expected message_id parameter")
	}
	if _, ok := props["channel"]; !ok {
		t.Fatal("expected channel parameter")
	}
	if _, ok := props["chat_id"]; !ok {
		t.Fatal("expected chat_id parameter")
	}
	if _, ok := props["emoji"]; !ok {
		t.Fatal("expected emoji parameter")
	}
}
