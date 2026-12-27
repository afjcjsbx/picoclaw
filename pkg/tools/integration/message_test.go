package integrationtools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/session"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestMessageTool_Execute_Success(t *testing.T) {
	tool := NewMessageTool()

	var sentChannel, sentChatID, sentContent string
	tool.SetSendCallback(func(
		ctx context.Context,
		channel, chatID, content, replyToMessageID string,
		mediaParts []bus.MediaPart,
	) error {
		sentChannel = channel
		sentChatID = chatID
		sentContent = content
		if len(mediaParts) != 0 {
			t.Fatalf("expected no media parts, got %d", len(mediaParts))
		}
		if toolshared.ToolAgentID(ctx) != "" || toolshared.ToolSessionKey(ctx) != "" ||
			toolshared.ToolSessionScope(ctx) != nil {
			t.Fatalf("expected empty turn metadata in basic context, got agent=%q session=%q scope=%+v",
				toolshared.ToolAgentID(ctx), toolshared.ToolSessionKey(ctx), toolshared.ToolSessionScope(ctx))
		}
		return nil
	})

	ctx := toolshared.WithToolContext(context.Background(), "test-channel", "test-chat-id")
	args := map[string]any{
		"content": "Hello, world!",
	}

	result := tool.Execute(ctx, args)

	// Verify message was sent with correct parameters
	if sentChannel != "test-channel" {
		t.Errorf("Expected channel 'test-channel', got '%s'", sentChannel)
	}
	if sentChatID != "test-chat-id" {
		t.Errorf("Expected chatID 'test-chat-id', got '%s'", sentChatID)
	}
	if sentContent != "Hello, world!" {
		t.Errorf("Expected content 'Hello, world!', got '%s'", sentContent)
	}

	// Verify ToolResult meets US-011 criteria:
	// - Send success returns SilentResult (Silent=true)
	if !result.Silent {
		t.Error("Expected Silent=true for successful send")
	}

	// - ForLLM contains send status description
	if result.ForLLM != "Message sent to test-channel:test-chat-id" {
		t.Errorf("Expected ForLLM 'Message sent to test-channel:test-chat-id', got '%s'", result.ForLLM)
	}

	// - ForUser is empty (user already received message directly)
	if result.ForUser != "" {
		t.Errorf("Expected ForUser to be empty, got '%s'", result.ForUser)
	}

	// - IsError should be false
	if result.IsError {
		t.Error("Expected IsError=false for successful send")
	}
}

func TestMessageTool_Execute_WithCustomChannel(t *testing.T) {
	tool := NewMessageTool()

	var sentChannel, sentChatID string
	tool.SetSendCallback(func(
		ctx context.Context,
		channel, chatID, content, replyToMessageID string,
		mediaParts []bus.MediaPart,
	) error {
		sentChannel = channel
		sentChatID = chatID
		return nil
	})

	ctx := toolshared.WithToolContext(context.Background(), "default-channel", "default-chat-id")
	args := map[string]any{
		"content": "Test message",
		"channel": "custom-channel",
		"chat_id": "custom-chat-id",
	}

	result := tool.Execute(ctx, args)

	// Verify custom channel/chatID were used instead of defaults
	if sentChannel != "custom-channel" {
		t.Errorf("Expected channel 'custom-channel', got '%s'", sentChannel)
	}
	if sentChatID != "custom-chat-id" {
		t.Errorf("Expected chatID 'custom-chat-id', got '%s'", sentChatID)
	}

	if !result.Silent {
		t.Error("Expected Silent=true")
	}
	if result.ForLLM != "Message sent to custom-channel:custom-chat-id" {
		t.Errorf("Expected ForLLM 'Message sent to custom-channel:custom-chat-id', got '%s'", result.ForLLM)
	}
}

func TestMessageTool_Execute_SendFailure(t *testing.T) {
	tool := NewMessageTool()

	sendErr := errors.New("network error")
	tool.SetSendCallback(func(
		ctx context.Context,
		channel, chatID, content, replyToMessageID string,
		mediaParts []bus.MediaPart,
	) error {
		return sendErr
	})

	ctx := toolshared.WithToolContext(context.Background(), "test-channel", "test-chat-id")
	args := map[string]any{
		"content": "Test message",
	}

	result := tool.Execute(ctx, args)

	// Verify ToolResult for send failure:
	// - Send failure returns ErrorResult (IsError=true)
	if !result.IsError {
		t.Error("Expected IsError=true for failed send")
	}

	// - ForLLM contains error description
	expectedErrMsg := "sending message: network error"
	if result.ForLLM != expectedErrMsg {
		t.Errorf("Expected ForLLM '%s', got '%s'", expectedErrMsg, result.ForLLM)
	}

	// - Err field should contain original error
	if result.Err == nil {
		t.Error("Expected Err to be set")
	}
	if result.Err != sendErr {
		t.Errorf("Expected Err to be sendErr, got %v", result.Err)
	}
}

func TestMessageTool_Execute_MissingContent(t *testing.T) {
	tool := NewMessageTool()

	ctx := toolshared.WithToolContext(context.Background(), "test-channel", "test-chat-id")
	args := map[string]any{} // content missing

	result := tool.Execute(ctx, args)

	// Verify error result for missing content/media
	if !result.IsError {
		t.Error("Expected IsError=true for missing content/media")
	}
	if result.ForLLM != "content or media is required" {
		t.Errorf("Expected ForLLM 'content or media is required', got '%s'", result.ForLLM)
	}
}

func TestMessageTool_Execute_NoTargetChannel(t *testing.T) {
	tool := NewMessageTool()
	// No WithToolContext — channel/chatID are empty

	tool.SetSendCallback(func(
		ctx context.Context,
		channel, chatID, content, replyToMessageID string,
		mediaParts []bus.MediaPart,
	) error {
		return nil
	})

	ctx := context.Background()
	args := map[string]any{
		"content": "Test message",
	}

	result := tool.Execute(ctx, args)

	// Verify error when no target channel specified
	if !result.IsError {
		t.Error("Expected IsError=true when no target channel")
	}
	if result.ForLLM != "No target channel/chat specified" {
		t.Errorf("Expected ForLLM 'No target channel/chat specified', got '%s'", result.ForLLM)
	}
}

func TestMessageTool_Execute_NotConfigured(t *testing.T) {
	tool := NewMessageTool()
	// No SetSendCallback called

	ctx := toolshared.WithToolContext(context.Background(), "test-channel", "test-chat-id")
	args := map[string]any{
		"content": "Test message",
	}

	result := tool.Execute(ctx, args)

	// Verify error when send callback not configured
	if !result.IsError {
		t.Error("Expected IsError=true when send callback not configured")
	}
	if result.ForLLM != "Message sending not configured" {
		t.Errorf("Expected ForLLM 'Message sending not configured', got '%s'", result.ForLLM)
	}
}

func TestMessageTool_Name(t *testing.T) {
	tool := NewMessageTool()
	if tool.Name() != "message" {
		t.Errorf("Expected name 'message', got '%s'", tool.Name())
	}
}

func TestMessageTool_Description(t *testing.T) {
	tool := NewMessageTool()
	desc := tool.Description()
	if desc == "" {
		t.Error("Description should not be empty")
	}
}

func TestMessageTool_Parameters(t *testing.T) {
	tool := NewMessageTool()
	params := tool.Parameters()

	// Verify parameters structure
	typ, ok := params["type"].(string)
	if !ok || typ != "object" {
		t.Error("Expected type 'object'")
	}

	props, ok := params["properties"].(map[string]any)
	if !ok {
		t.Fatal("Expected properties to be a map")
	}

	// Check required properties
	required, ok := params["required"].([]string)
	if !ok || len(required) != 1 || required[0] != "content" {
		t.Fatal("Expected content-only required schema when local media is disabled")
	}

	// Check content property
	contentProp, ok := props["content"].(map[string]any)
	if !ok {
		t.Error("Expected 'content' property")
	}
	if contentProp["type"] != "string" {
		t.Error("Expected content type to be 'string'")
	}

	if _, hasMedia := props["media"]; hasMedia {
		t.Fatal("did not expect 'media' property when local media is disabled")
	}

	// Check channel property (optional)
	channelProp, ok := props["channel"].(map[string]any)
	if !ok {
		t.Error("Expected 'channel' property")
	}
	if channelProp["type"] != "string" {
		t.Error("Expected channel type to be 'string'")
	}

	// Check chat_id property (optional)
	chatIDProp, ok := props["chat_id"].(map[string]any)
	if !ok {
		t.Error("Expected 'chat_id' property")
	}
	if chatIDProp["type"] != "string" {
		t.Error("Expected chat_id type to be 'string'")
	}

	// Check reply_to_message_id property (optional)
	replyToProp, ok := props["reply_to_message_id"].(map[string]any)
	if !ok {
		t.Error("Expected 'reply_to_message_id' property")
	}
	if replyToProp["type"] != "string" {
		t.Error("Expected reply_to_message_id type to be 'string'")
	}
}

func TestMessageTool_Parameters_WithLocalMediaEnabled(t *testing.T) {
	tool := NewMessageTool()
	tool.ConfigureLocalMedia(t.TempDir(), true, 1024*1024, nil)
	params := tool.Parameters()

	props, ok := params["properties"].(map[string]any)
	if !ok {
		t.Fatal("Expected properties to be a map")
	}
	mediaProp, ok := props["media"].(map[string]any)
	if !ok {
		t.Fatal("Expected 'media' property")
	}
	if mediaProp["type"] != "array" {
		t.Error("Expected media type to be 'array'")
	}
	anyOf, ok := params["anyOf"].([]map[string]any)
	if !ok || len(anyOf) != 2 {
		t.Fatal("Expected anyOf content/media requirement")
	}
	if _, ok := params["required"]; ok {
		t.Fatal("did not expect top-level required content when media is enabled")
	}
}

func TestMessageTool_Execute_WithMediaDisabled(t *testing.T) {
	tool := NewMessageTool()
	tool.SetSendCallback(func(
		ctx context.Context,
		channel, chatID, content, replyToMessageID string,
		mediaParts []bus.MediaPart,
	) error {
		t.Fatal("send callback should not run when message media is disabled")
		return nil
	})

	ctx := toolshared.WithToolContext(context.Background(), "telegram", "-1001")
	result := tool.Execute(ctx, map[string]any{
		"media": []any{
			map[string]any{"path": "photo.jpg"},
		},
	})
	if !result.IsError {
		t.Fatal("expected error when message media is disabled")
	}
	if result.ForLLM != "message media attachments are disabled; enable tools.message.media_enabled to send local media through message" {
		t.Fatalf("unexpected error: %q", result.ForLLM)
	}
}

func TestMessageTool_Execute_WithReplyToMessageID(t *testing.T) {
	tool := NewMessageTool()

	var sentReplyTo string
	tool.SetSendCallback(func(
		ctx context.Context,
		channel, chatID, content, replyToMessageID string,
		mediaParts []bus.MediaPart,
	) error {
		sentReplyTo = replyToMessageID
		return nil
	})

	ctx := toolshared.WithToolContext(context.Background(), "test-channel", "test-chat-id")
	args := map[string]any{
		"content":             "Reply test",
		"reply_to_message_id": "msg-123",
	}

	result := tool.Execute(ctx, args)
	if result.IsError {
		t.Fatalf("expected success, got error: %s", result.ForLLM)
	}
	if sentReplyTo != "msg-123" {
		t.Fatalf("expected reply_to_message_id msg-123, got %q", sentReplyTo)
	}
}

func TestMessageTool_Execute_PropagatesTurnSessionMetadata(t *testing.T) {
	tool := NewMessageTool()

	var gotAgentID, gotSessionKey string
	var gotScope *session.SessionScope
	tool.SetSendCallback(func(
		ctx context.Context,
		channel, chatID, content, replyToMessageID string,
		mediaParts []bus.MediaPart,
	) error {
		gotAgentID = toolshared.ToolAgentID(ctx)
		gotSessionKey = toolshared.ToolSessionKey(ctx)
		gotScope = toolshared.ToolSessionScope(ctx)
		return nil
	})

	ctx := toolshared.WithToolContext(context.Background(), "test-channel", "test-chat-id")
	ctx = toolshared.WithToolSessionContext(ctx, "main", "sk_v1_tool", &session.SessionScope{
		Version:    session.ScopeVersionV1,
		AgentID:    "main",
		Channel:    "telegram",
		Dimensions: []string{"chat"},
		Values: map[string]string{
			"chat": "direct:test-chat-id",
		},
	})

	result := tool.Execute(ctx, map[string]any{"content": "Hello, world!"})
	if result.IsError {
		t.Fatalf("expected success, got error: %s", result.ForLLM)
	}
	if gotAgentID != "main" {
		t.Fatalf("ToolAgentID() = %q, want main", gotAgentID)
	}
	if gotSessionKey != "sk_v1_tool" {
		t.Fatalf("ToolSessionKey() = %q, want sk_v1_tool", gotSessionKey)
	}
	if gotScope == nil || gotScope.Values["chat"] != "direct:test-chat-id" {
		t.Fatalf("ToolSessionScope() = %+v, want chat scope", gotScope)
	}
}

func TestMessageTool_Execute_WithMedia(t *testing.T) {
	tool := NewMessageTool()
	store := media.NewFileMediaStore()
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "photo.jpg")
	if err := os.WriteFile(imgPath, []byte("fake image bytes"), 0o644); err != nil {
		t.Fatalf("write image: %v", err)
	}
	tool.ConfigureLocalMedia(dir, true, 1024*1024, []*regexp.Regexp{})
	tool.SetMediaStore(store)

	var gotContent string
	var gotParts []bus.MediaPart
	tool.SetSendCallback(func(
		ctx context.Context,
		channel, chatID, content, replyToMessageID string,
		mediaParts []bus.MediaPart,
	) error {
		gotContent = content
		gotParts = append([]bus.MediaPart(nil), mediaParts...)
		return nil
	})

	ctx := toolshared.WithToolContext(context.Background(), "telegram", "-1001")
	result := tool.Execute(ctx, map[string]any{
		"content": "Caption text",
		"media": []any{
			map[string]any{
				"path": imgPath,
			},
		},
	})
	if result.IsError {
		t.Fatalf("expected success, got error: %s", result.ForLLM)
	}
	if gotContent != "Caption text" {
		t.Fatalf("content = %q, want Caption text", gotContent)
	}
	if len(gotParts) != 1 {
		t.Fatalf("expected 1 media part, got %d", len(gotParts))
	}
	if gotParts[0].Caption != "Caption text" {
		t.Fatalf("first part caption = %q, want Caption text", gotParts[0].Caption)
	}
	if gotParts[0].Ref == "" {
		t.Fatal("expected media ref to be populated")
	}
	if gotParts[0].Type == "" {
		t.Fatal("expected media type to be inferred")
	}
}

func TestMessageTool_Execute_RejectsProtectedMedia(t *testing.T) {
	tool := NewMessageTool()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("TOP_SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool.ConfigureLocalMedia(dir, true, 1024*1024, nil)
	tool.SetMediaStore(media.NewFileMediaStore())
	called := false
	tool.SetSendCallback(func(context.Context, string, string, string, string, []bus.MediaPart) error {
		called = true
		return nil
	})
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat")
	result := tool.Execute(ctx, map[string]any{"media": []any{map[string]any{"path": ".env"}}})
	if !result.IsError || !strings.Contains(result.ForLLM, "access denied") || called {
		t.Fatalf("protected media was sent: %+v, callback called: %v", result, called)
	}
}

func TestMessageTool_Execute_CrossChannelRequiresChatID(t *testing.T) {
	tool := NewMessageTool()
	tool.SetSendCallback(func(
		ctx context.Context,
		channel, chatID, content, replyToMessageID string,
		mediaParts []bus.MediaPart,
	) error {
		t.Fatalf("send must not run without a chat_id, got %s:%s", channel, chatID)
		return nil
	})

	ctx := toolshared.WithToolContext(context.Background(), "pico", "pico:session-1")
	result := tool.Execute(ctx, map[string]any{"content": "hi", "channel": "telegram"})

	if !result.IsError {
		t.Fatal("expected error for a cross-channel send without chat_id")
	}
	if !strings.Contains(result.ForLLM, `chat_id is required when targeting channel "telegram"`) {
		t.Fatalf("unexpected error: %q", result.ForLLM)
	}
	if strings.Contains(result.ForLLM, "pico:session-1") {
		t.Fatalf("error leaked the current chat ID: %q", result.ForLLM)
	}
}

func TestMessageTool_Execute_SameChannelInheritsChatID(t *testing.T) {
	tool := NewMessageTool()
	var gotChannel, gotChatID string
	tool.SetSendCallback(func(
		ctx context.Context,
		channel, chatID, content, replyToMessageID string,
		mediaParts []bus.MediaPart,
	) error {
		gotChannel, gotChatID = channel, chatID
		return nil
	})

	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")
	result := tool.Execute(ctx, map[string]any{"content": "hi", "channel": "telegram"})

	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if gotChannel != "telegram" || gotChatID != "chat-1" {
		t.Fatalf("sent to %s:%s, want telegram:chat-1", gotChannel, gotChatID)
	}
}

func TestMessageTool_Execute_CrossChannelWithChatID(t *testing.T) {
	tool := NewMessageTool()
	var gotChannel, gotChatID string
	tool.SetSendCallback(func(
		ctx context.Context,
		channel, chatID, content, replyToMessageID string,
		mediaParts []bus.MediaPart,
	) error {
		gotChannel, gotChatID = channel, chatID
		return nil
	})

	ctx := toolshared.WithToolContext(context.Background(), "pico", "pico:session-1")
	result := tool.Execute(ctx, map[string]any{"content": "hi", "channel": "telegram", "chat_id": "42"})

	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if gotChannel != "telegram" || gotChatID != "42" {
		t.Fatalf("sent to %s:%s, want telegram:42", gotChannel, gotChatID)
	}
}

func newTargetMessageTool(send SendCallbackWithContext) *MessageTool {
	tool := NewMessageTool()
	tool.SetTargets(map[string]config.MessageTarget{
		"me": {Channel: "telegram", ChatID: "-1001234567890/8", From: []string{"pico"}},
	})
	tool.SetSendCallback(send)
	return tool
}

func TestMessageTool_Execute_TargetResolvesAndHidesChatID(t *testing.T) {
	var gotChannel, gotChatID string
	tool := newTargetMessageTool(func(
		ctx context.Context,
		channel, chatID, content, replyToMessageID string,
		mediaParts []bus.MediaPart,
	) error {
		gotChannel, gotChatID = channel, chatID
		return nil
	})

	ctx := toolshared.WithToolContext(context.Background(), "pico", "pico:session-1")
	ctx = toolshared.WithToolSessionContext(ctx, "main", "sess-1", nil)
	result := tool.Execute(ctx, map[string]any{"content": "hi", "target": "me"})

	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if gotChannel != "telegram" || gotChatID != "-1001234567890/8" {
		t.Fatalf("sent to %s:%s, want telegram:-1001234567890/8", gotChannel, gotChatID)
	}
	if result.ForLLM != `Message sent to target "me"` {
		t.Fatalf("ForLLM = %q", result.ForLLM)
	}
	if !tool.HasSentTo("sess-1", "telegram", "-1001234567890/8") {
		t.Fatal("the send must be tracked under the resolved destination")
	}
}

func TestMessageTool_Execute_TargetErrorHidesChatID(t *testing.T) {
	cause := errors.New("send to telegram:-1001234567890/8: parsing \"-1001234567890\": invalid")
	tool := newTargetMessageTool(func(
		ctx context.Context,
		channel, chatID, content, replyToMessageID string,
		mediaParts []bus.MediaPart,
	) error {
		return cause
	})

	ctx := toolshared.WithToolContext(context.Background(), "pico", "pico:session-1")
	result := tool.Execute(ctx, map[string]any{"content": "hi", "target": "me"})

	if !result.IsError {
		t.Fatal("expected error")
	}
	if strings.Contains(result.ForLLM, "1001234567890") || !strings.Contains(result.ForLLM, `target "me"`) {
		t.Fatalf("ForLLM = %q, want the alias and no chat ID", result.ForLLM)
	}
	if !errors.Is(result.Err, cause) {
		t.Fatalf("Err = %v, want the original cause kept for the gateway log", result.Err)
	}
}

func TestMessageTool_Execute_TargetAuthorization(t *testing.T) {
	tests := []struct {
		name    string
		channel string
		chatID  string
		allowed bool
	}{
		{"listed channel", "pico", "pico:s1", true},
		{"internal channel", "cli", "direct", true},
		{"destination chat itself", "telegram", "-1001234567890/8", true},
		{"unlisted channel", "discord", "999", false},
		{"other chat of the destination channel", "telegram", "555", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sent := false
			tool := newTargetMessageTool(func(
				ctx context.Context,
				channel, chatID, content, replyToMessageID string,
				mediaParts []bus.MediaPart,
			) error {
				sent = true
				return nil
			})

			ctx := toolshared.WithToolContext(context.Background(), tt.channel, tt.chatID)
			result := tool.Execute(ctx, map[string]any{"content": "hi", "target": "me"})

			if tt.allowed {
				if result.IsError || !sent {
					t.Fatalf("want delivery, got error=%v sent=%v %q", result.IsError, sent, result.ForLLM)
				}
				return
			}
			if !result.IsError || sent {
				t.Fatalf("want rejection, got error=%v sent=%v", result.IsError, sent)
			}
			if result.ForLLM != `unknown message target "me"` {
				t.Fatalf("ForLLM = %q, want the same answer as for a missing target", result.ForLLM)
			}
		})
	}
}

func TestMessageTool_Execute_UnknownTarget(t *testing.T) {
	tool := newTargetMessageTool(func(
		ctx context.Context,
		channel, chatID, content, replyToMessageID string,
		mediaParts []bus.MediaPart,
	) error {
		t.Fatal("send must not run")
		return nil
	})

	ctx := toolshared.WithToolContext(context.Background(), "pico", "pico:session-1")
	for _, name := range []string{"Me", "mee", "-1001234567890/8"} {
		result := tool.Execute(ctx, map[string]any{"content": "hi", "target": name})
		if !result.IsError || !strings.Contains(result.ForLLM, "unknown message target") {
			t.Fatalf("target %q: want unknown target error, got %q", name, result.ForLLM)
		}
	}
}

func TestMessageTool_Execute_TargetCannotMixWithChannelOrChatID(t *testing.T) {
	tool := newTargetMessageTool(func(
		ctx context.Context,
		channel, chatID, content, replyToMessageID string,
		mediaParts []bus.MediaPart,
	) error {
		t.Fatal("send must not run")
		return nil
	})

	ctx := toolshared.WithToolContext(context.Background(), "pico", "pico:session-1")
	for _, extra := range []map[string]any{{"channel": "telegram"}, {"chat_id": "42"}} {
		args := map[string]any{"content": "hi", "target": "me"}
		for k, v := range extra {
			args[k] = v
		}
		result := tool.Execute(ctx, args)
		if !result.IsError || !strings.Contains(result.ForLLM, "cannot be combined") {
			t.Fatalf("args %v: got %q", args, result.ForLLM)
		}
	}
}

func TestMessageTool_Parameters_AdvertisesTargetOnlyWhenConfigured(t *testing.T) {
	plain := NewMessageTool().Parameters()["properties"].(map[string]any)
	if _, ok := plain["target"]; ok {
		t.Fatal("target must not be advertised without configured targets")
	}

	tool := newTargetMessageTool(nil)
	tool.SetTargets(map[string]config.MessageTarget{
		"ops": {Channel: "slack", ChatID: "C0123456789"},
		"me":  {Channel: "telegram", ChatID: "-1001234567890/8"},
	})
	target, ok := tool.Parameters()["properties"].(map[string]any)["target"].(map[string]any)
	if !ok {
		t.Fatal("target must be advertised when targets are configured")
	}
	description, _ := target["description"].(string)
	if !strings.HasSuffix(description, "Available: me, ops") {
		t.Fatalf("description = %q, want sorted alias names", description)
	}
	for _, secret := range []string{"C0123456789", "1001234567890"} {
		if strings.Contains(description, secret) {
			t.Fatalf("description leaked %q: %q", secret, description)
		}
	}
}
