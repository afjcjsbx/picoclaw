package integrationtools

import (
	"context"
	"errors"
	"testing"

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
}

func TestReactionTool_Execute_CrossChannelRequiresChatID(t *testing.T) {
	tool := NewReactionTool()
	called := false
	tool.SetReactionCallback(func(ctx context.Context, channel, chatID, messageID string) error {
		called = true
		return nil
	})

	ctx := toolshared.WithToolInboundContext(context.Background(), "pico", "pico:session-1", "msg-1", "")
	result := tool.Execute(ctx, map[string]any{
		"channel":    "telegram",
		"message_id": "42",
	})
	if !result.IsError {
		t.Fatal("expected error when channel differs and chat_id is omitted")
	}
	if called {
		t.Fatal("reaction callback must not run for an incomplete cross-channel target")
	}
	want := `chat_id is required when targeting channel "telegram" from a different conversation`
	if result.ForLLM != want {
		t.Fatalf("ForLLM = %q, want %q", result.ForLLM, want)
	}
}

func TestReactionTool_Execute_CrossChannelWithChatID(t *testing.T) {
	tool := NewReactionTool()
	var gotChannel, gotChatID string
	tool.SetReactionCallback(func(ctx context.Context, channel, chatID, messageID string) error {
		gotChannel = channel
		gotChatID = chatID
		return nil
	})

	ctx := toolshared.WithToolInboundContext(context.Background(), "pico", "pico:session-1", "msg-1", "")
	result := tool.Execute(ctx, map[string]any{
		"channel":    "telegram",
		"chat_id":    "123456789",
		"message_id": "42",
	})
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if gotChannel != "telegram" || gotChatID != "123456789" {
		t.Fatalf("reacted on %s:%s, want telegram:123456789", gotChannel, gotChatID)
	}
}

func TestReactionTool_Execute_ResolvesOutboundTargetAlias(t *testing.T) {
	tool := NewReactionTool()
	var gotChannel, gotChatID string
	tool.SetReactionCallback(func(ctx context.Context, channel, chatID, messageID string) error {
		gotChannel = channel
		gotChatID = chatID
		return nil
	})
	tool.SetOutboundTargetResolver(func(channel, target string) (string, bool) {
		if channel == "telegram" && target == "me" {
			return "123456789", true
		}
		return target, false
	})

	ctx := toolshared.WithToolInboundContext(context.Background(), "pico", "pico:session-1", "msg-1", "")
	result := tool.Execute(ctx, map[string]any{
		"channel":    "telegram",
		"chat_id":    "me",
		"message_id": "42",
	})
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if gotChannel != "telegram" || gotChatID != "123456789" {
		t.Fatalf("reacted on %s:%s, want telegram:123456789", gotChannel, gotChatID)
	}
	if result.ForLLM != "Reaction added to telegram:me message 42" {
		t.Fatalf("ForLLM = %q, want alias target", result.ForLLM)
	}
}
