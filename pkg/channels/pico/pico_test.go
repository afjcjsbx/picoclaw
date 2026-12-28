package pico

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/wsutil"
)

func newTestPicoChannel(t *testing.T) *PicoChannel {
	t.Helper()

	bc := &config.Channel{Type: config.ChannelPico, Enabled: true}
	cfg := &config.PicoSettings{}
	cfg.SetToken("test-token")
	ch, err := NewPicoChannel(bc, cfg, bus.NewMessageBus())
	if err != nil {
		t.Fatalf("NewPicoChannel: %v", err)
	}

	ch.ctx = context.Background()
	return ch
}

func TestPicoChannel_CheckOriginFailsClosedWhenAllowOriginsEmpty(t *testing.T) {
	ch := newTestPicoChannel(t)

	tests := []struct {
		name    string
		origins []string
		want    bool
	}{
		{name: "no_origin_non_browser", want: true},
		{name: "foreign_browser_origin", origins: []string{"http://evil.example"}, want: false},
		{name: "same_origin_browser", origins: []string{"http://launcher.local:18800"}, want: false},
		{name: "empty_origin_header", origins: []string{""}, want: false},
		{
			name:    "multiple_origin_headers",
			origins: []string{"http://localhost:18800", "http://evil.example"},
			want:    false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://launcher.local:18800/pico/ws", nil)
			for _, origin := range tc.origins {
				req.Header.Add("Origin", origin)
			}
			if got := ch.upgrader.CheckOrigin(req); got != tc.want {
				t.Fatalf("CheckOrigin() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPicoChannel_CheckOriginUsesAllowOrigins(t *testing.T) {
	bc := &config.Channel{Type: config.ChannelPico, Enabled: true}
	cfg := &config.PicoSettings{AllowOrigins: []string{"https://allowed.example"}}
	cfg.SetToken("test-token")
	ch, err := NewPicoChannel(bc, cfg, bus.NewMessageBus())
	if err != nil {
		t.Fatalf("NewPicoChannel: %v", err)
	}

	allowed := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18790/pico/ws", nil)
	allowed.Header.Set("Origin", "https://allowed.example")
	if !ch.upgrader.CheckOrigin(allowed) {
		t.Fatal("CheckOrigin() = false for configured origin")
	}

	denied := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18790/pico/ws", nil)
	denied.Header.Set("Origin", "https://evil.example")
	if ch.upgrader.CheckOrigin(denied) {
		t.Fatal("CheckOrigin() = true for unlisted origin")
	}

	wildcardCfg := &config.PicoSettings{AllowOrigins: []string{"*"}}
	wildcardCfg.SetToken("test-token")
	wildcardCh, err := NewPicoChannel(bc, wildcardCfg, bus.NewMessageBus())
	if err != nil {
		t.Fatalf("NewPicoChannel wildcard: %v", err)
	}
	wildcard := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18790/pico/ws", nil)
	wildcard.Header.Set("Origin", "https://any.example")
	if !wildcardCh.upgrader.CheckOrigin(wildcard) {
		t.Fatal("CheckOrigin() = false for wildcard allow_origins")
	}
}

func TestHandleWebSocket_RejectsBrowserOriginWhenAllowOriginsEmpty(t *testing.T) {
	ch := newTestPicoChannel(t)
	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	server := httptest.NewServer(ch)
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/pico/ws"
	_, resp, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": {"Bearer test-token"},
		"Origin":        {"http://evil.example"},
	})
	if err == nil {
		t.Fatal("Dial() succeeded for browser origin with empty allow_origins")
	}
	if resp == nil || resp.StatusCode != http.StatusForbidden {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("status = %d, want %d", status, http.StatusForbidden)
	}
	_ = resp.Body.Close()
}

func TestHandleWebSocket_OriginAllowlistEnforcement(t *testing.T) {
	bc := &config.Channel{Type: config.ChannelPico, Enabled: true}
	cfg := &config.PicoSettings{AllowOrigins: []string{"https://allowed.example"}}
	cfg.SetToken("test-token")
	ch, err := NewPicoChannel(bc, cfg, bus.NewMessageBus())
	if err != nil {
		t.Fatalf("NewPicoChannel: %v", err)
	}
	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	server := httptest.NewServer(ch)
	defer server.Close()
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/pico/ws"

	for _, tc := range []struct {
		name    string
		origin  string
		set     bool
		wantErr bool
	}{
		{name: "configured_origin", origin: "https://allowed.example", set: true, wantErr: false},
		{name: "non_browser_missing_origin", set: false, wantErr: false},
		{name: "foreign_origin", origin: "https://evil.example", set: true, wantErr: true},
		{name: "null_origin", origin: "null", set: true, wantErr: true},
		{name: "empty_origin", origin: "", set: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			header := http.Header{"Authorization": {"Bearer test-token"}}
			if tc.set {
				header.Set("Origin", tc.origin)
			}
			conn, resp, err := websocket.DefaultDialer.Dial(wsURL, header)
			if tc.wantErr {
				if err == nil {
					_ = conn.Close()
					t.Fatal("Dial() succeeded, want origin rejection")
				}
				if resp == nil || resp.StatusCode != http.StatusForbidden {
					status := 0
					if resp != nil {
						status = resp.StatusCode
					}
					t.Fatalf("status = %d, want %d", status, http.StatusForbidden)
				}
				_ = resp.Body.Close()
				return
			}
			if err != nil {
				t.Fatalf("Dial() error = %v", err)
			}
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			_ = conn.Close()
		})
	}
}

func TestHandleMessageSend_ForwardsMessageMetadata(t *testing.T) {
	msgBus := bus.NewMessageBus()
	bc := &config.Channel{Type: config.ChannelPico, Enabled: true}
	cfg := &config.PicoSettings{}
	cfg.SetToken("test-token")
	ch, err := NewPicoChannel(bc, cfg, msgBus)
	if err != nil {
		t.Fatalf("NewPicoChannel: %v", err)
	}
	ch.ctx = context.Background()

	ch.handleMessageSend(&picoConn{id: "conn-1", sessionID: "sess-1"}, PicoMessage{
		Type:      TypeMessageSend,
		ID:        "msg-1",
		SessionID: "sess-1",
		Payload: map[string]any{
			PayloadKeyContent: "hello",
		},
	})

	select {
	case inbound := <-msgBus.InboundChan():
		if inbound.Content != "hello" {
			t.Fatalf("content = %q, want hello", inbound.Content)
		}
		if got := inbound.Context.Raw["session_id"]; got != "sess-1" {
			t.Fatalf("session_id raw = %q, want sess-1", got)
		}
	case <-time.After(time.Second):
		t.Fatal("expected inbound pico message")
	}
}

func TestHandleMessageSend_StoresAudioAttachmentWithMediaStore(t *testing.T) {
	msgBus := bus.NewMessageBus()
	bc := &config.Channel{Type: config.ChannelPico, Enabled: true}
	cfg := &config.PicoSettings{}
	cfg.SetToken("test-token")
	ch, err := NewPicoChannel(bc, cfg, msgBus)
	if err != nil {
		t.Fatalf("NewPicoChannel: %v", err)
	}
	ch.ctx = context.Background()

	store := media.NewFileMediaStore()
	ch.SetMediaStore(store)

	audioBytes := []byte("fake webm audio")
	dataURL := "data:audio/webm;base64," + base64.StdEncoding.EncodeToString(audioBytes)

	ch.handleMessageSend(&picoConn{id: "conn-audio", sessionID: "sess-audio"}, PicoMessage{
		Type:      TypeMessageSend,
		ID:        "msg-audio",
		SessionID: "sess-audio",
		Payload: map[string]any{
			PayloadKeyContent: "",
			"attachments": []any{
				map[string]any{
					"type":         "audio",
					"filename":     "voice.webm",
					"content_type": "audio/webm",
					"url":          dataURL,
				},
			},
		},
	})

	select {
	case inbound := <-msgBus.InboundChan():
		if !strings.Contains(inbound.Content, "[audio: voice.webm]") {
			t.Fatalf("content = %q, want audio annotation", inbound.Content)
		}
		if len(inbound.Media) != 1 || !strings.HasPrefix(inbound.Media[0], "media://") {
			t.Fatalf("media = %#v, want one media ref", inbound.Media)
		}

		localPath, meta, err := store.ResolveWithMeta(inbound.Media[0])
		if err != nil {
			t.Fatalf("ResolveWithMeta() error = %v", err)
		}
		data, err := os.ReadFile(localPath)
		if err != nil {
			t.Fatalf("ReadFile() error = %v", err)
		}
		if !bytes.Equal(data, audioBytes) {
			t.Fatalf("stored audio = %q, want %q", data, audioBytes)
		}
		if meta.Filename != "voice.webm" {
			t.Fatalf("filename = %q, want voice.webm", meta.Filename)
		}
		if meta.ContentType != "audio/webm" {
			t.Fatalf("content type = %q, want audio/webm", meta.ContentType)
		}
	case <-time.After(time.Second):
		t.Fatal("expected inbound pico audio message")
	}
}

func TestPicoAudioFilename(t *testing.T) {
	tests := []struct {
		name        string
		raw         string
		contentType string
		want        string
	}{
		{name: "keeps webm", raw: "voice.webm", contentType: "audio/webm", want: "voice.webm"},
		{name: "maps mp4 to m4a", raw: "voice.mp4", contentType: "audio/mp4", want: "voice.m4a"},
		{name: "defaults empty name", raw: "", contentType: "audio/ogg", want: "voice.ogg"},
		{name: "strips path and brackets", raw: "../evil[1].mp3", contentType: "audio/mpeg", want: "evil_1_.mp3"},
		{name: "strips control characters", raw: "voice\nname", contentType: "audio/wav", want: "voice_name.wav"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := picoAudioFilename(tt.raw, tt.contentType); got != tt.want {
				t.Fatalf("picoAudioFilename(%q, %q) = %q, want %q", tt.raw, tt.contentType, got, tt.want)
			}
		})
	}
}

func TestFinalizeTrackedToolFeedbackMessage_StopsTrackingBeforeEdit(t *testing.T) {
	ch := &PicoChannel{
		ToolFeedbackTracker: channels.NewToolFeedbackTracker(channels.NewToolFeedbackAnimator(nil), nil),
	}
	ch.RecordToolFeedbackMessage("pico:chat-1", "msg-1", "🔧 `read_file`")

	msgIDs, handled := ch.finalizeTrackedToolFeedbackMessage(
		context.Background(),
		"pico:chat-1",
		"final reply",
		func(_ context.Context, chatID, messageID string, payload map[string]any, contextUsage *bus.ContextUsage) error {
			if _, ok := ch.CurrentToolFeedbackMessage(chatID); ok {
				t.Fatal("expected tracked tool feedback to be stopped before edit")
			}
			if chatID != "pico:chat-1" || messageID != "msg-1" {
				t.Fatalf("unexpected edit args: %s %s", chatID, messageID)
			}
			if got := payload[PayloadKeyContent]; got != "final reply" {
				t.Fatalf("unexpected content payload: %#v", got)
			}
			if contextUsage != nil {
				t.Fatalf("unexpected context usage: %+v", contextUsage)
			}
			return nil
		},
		nil,
		nil,
	)
	if !handled {
		t.Fatal("expected finalizeTrackedToolFeedbackMessage to handle tracked message")
	}
	if len(msgIDs) != 1 || msgIDs[0] != "msg-1" {
		t.Fatalf("finalizeTrackedToolFeedbackMessage() ids = %v, want [msg-1]", msgIDs)
	}
}

func TestDismissTrackedToolFeedbackMessage_DeletesProgressMessage(t *testing.T) {
	ch := &PicoChannel{
		ToolFeedbackTracker: channels.NewToolFeedbackTracker(channels.NewToolFeedbackAnimator(nil), nil),
	}
	ch.RecordToolFeedbackMessage("pico:chat-1", "msg-1", "🔧 `read_file`")

	var deleted struct {
		chatID    string
		messageID string
	}
	ch.deleteMessageFn = func(_ context.Context, chatID string, messageID string) error {
		deleted.chatID = chatID
		deleted.messageID = messageID
		return nil
	}

	ch.DismissToolFeedbackMessage(context.Background(), "pico:chat-1")

	if deleted.chatID != "pico:chat-1" || deleted.messageID != "msg-1" {
		t.Fatalf("unexpected delete target: %+v", deleted)
	}
	if _, ok := ch.CurrentToolFeedbackMessage("pico:chat-1"); ok {
		t.Fatal("expected tracked tool feedback to be cleared after dismissal")
	}
}

func TestSend_ThoughtMessageDoesNotFinalizeTrackedToolFeedback(t *testing.T) {
	ch := newTestPicoChannel(t)

	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	clientConn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{id: "conn-1", conn: clientConn, sessionID: "sess-1"})

	ch.RecordToolFeedbackMessage("pico:sess-1", "msg-progress", "🔧 `read_file`\nReading config")

	if _, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "pico:sess-1",
		Content: "thinking trace",
		Context: bus.InboundContext{
			Channel: "pico",
			ChatID:  "pico:sess-1",
			Raw: map[string]string{
				"message_kind":      MessageKindThought,
				PayloadKeyModelName: "gpt-5.4-mini",
			},
		},
	}); err != nil {
		t.Fatalf("Send(thought) error = %v", err)
	}

	select {
	case msg := <-received:
		if msg.Type != TypeMessageCreate {
			t.Fatalf("thought message type = %q, want %q", msg.Type, TypeMessageCreate)
		}
		payload := msg.Payload
		if got := payload[PayloadKeyContent]; got != "thinking trace" {
			t.Fatalf("thought content = %#v, want %q", got, "thinking trace")
		}
		if got := payload[PayloadKeyKind]; got != MessageKindThought {
			t.Fatalf("thought kind = %#v, want %q", got, MessageKindThought)
		}
		if got := payload[PayloadKeyModelName]; got != "gpt-5.4-mini" {
			t.Fatalf("thought model_name = %#v, want %q", got, "gpt-5.4-mini")
		}
		if _, ok := payload[PayloadKeyFinal]; ok {
			t.Fatal("thought message must not be marked final")
		}
		if got := payload["message_id"]; got == "msg-progress" || got == nil || got == "" {
			t.Fatalf("thought message_id = %#v, want new non-progress id", got)
		}
	case <-time.After(time.Second):
		t.Fatal("expected thought message to be delivered")
	}

	if msgID, ok := ch.CurrentToolFeedbackMessage("pico:sess-1"); !ok || msgID != "msg-progress" {
		t.Fatalf("tracked tool feedback = (%q, %v), want (msg-progress, true)", msgID, ok)
	}

	if _, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "pico:sess-1",
		Content: "final reply",
		Context: bus.InboundContext{
			Channel: "pico",
			ChatID:  "pico:sess-1",
			Raw: map[string]string{
				PayloadKeyModelName: "gpt-5.4",
				"outbound_kind":     "final",
			},
		},
		ContextUsage: &bus.ContextUsage{
			UsedTokens:       321,
			TotalTokens:      4096,
			CompressAtTokens: 3072,
			UsedPercent:      8,
		},
	}); err != nil {
		t.Fatalf("Send(final) error = %v", err)
	}

	select {
	case msg := <-received:
		if msg.Type != TypeMessageUpdate {
			t.Fatalf("final message type = %q, want %q", msg.Type, TypeMessageUpdate)
		}
		payload := msg.Payload
		if got := payload["message_id"]; got != "msg-progress" {
			t.Fatalf("final message_id = %#v, want %q", got, "msg-progress")
		}
		if got := payload[PayloadKeyContent]; got != "final reply" {
			t.Fatalf("final content = %#v, want %q", got, "final reply")
		}
		if got := payload[PayloadKeyModelName]; got != "gpt-5.4" {
			t.Fatalf("final model_name = %#v, want %q", got, "gpt-5.4")
		}
		if got := payload[PayloadKeyFinal]; got != true {
			t.Fatalf("final flag = %#v, want true", got)
		}
		rawUsage, ok := payload["context_usage"].(map[string]any)
		if !ok {
			t.Fatalf("final context_usage = %#v, want map payload", payload["context_usage"])
		}
		if got, ok := rawUsage["used_tokens"].(float64); !ok || got != 321 {
			t.Fatalf("used_tokens = %#v, want 321", rawUsage["used_tokens"])
		}
		if got, ok := rawUsage["total_tokens"].(float64); !ok || got != 4096 {
			t.Fatalf("total_tokens = %#v, want 4096", rawUsage["total_tokens"])
		}
	case <-time.After(time.Second):
		t.Fatal("expected final reply to finalize tracked tool feedback")
	}

	if _, ok := ch.CurrentToolFeedbackMessage("pico:sess-1"); ok {
		t.Fatal("expected tracked tool feedback to be cleared after final reply")
	}
}

func TestSend_ApprovalMessageCarriesInteractivePrompt(t *testing.T) {
	ch := newTestPicoChannel(t)

	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	clientConn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{id: "conn-1", conn: clientConn, sessionID: "sess-1"})
	ch.RecordToolFeedbackMessage("pico:sess-1", "msg-progress", "🔧 `exec`\nRunning")

	if _, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "pico:sess-1",
		Content: "Approval required for an unknown exec command.",
		Context: bus.InboundContext{
			Channel: "pico",
			ChatID:  "pico:sess-1",
			Raw: map[string]string{
				"message_kind":        MessageKindApproval,
				"approval_token":      "0123456789abcdef0123456789abcdef",
				"approval_command":    `"docker ps"`,
				"approval_reason":     "command is not in the risk table",
				"approval_expires_at": "1700000000000",
				PayloadKeyModelName:   "gpt-5.4",
			},
		},
	}); err != nil {
		t.Fatalf("Send(approval) error = %v", err)
	}

	select {
	case msg := <-received:
		if msg.Type != TypeMessageCreate {
			t.Fatalf("approval message type = %q, want %q", msg.Type, TypeMessageCreate)
		}
		payload := msg.Payload
		if got := payload[PayloadKeyKind]; got != MessageKindApproval {
			t.Fatalf("approval kind = %#v, want %q", got, MessageKindApproval)
		}
		approval, ok := payload[PayloadKeyApproval].(map[string]any)
		if !ok {
			t.Fatalf("approval payload = %#v, want map", payload[PayloadKeyApproval])
		}
		if got := approval[ApprovalKeyToken]; got != "0123456789abcdef0123456789abcdef" {
			t.Fatalf("approval token = %#v", got)
		}
		if got := approval[ApprovalKeyCommand]; got != `"docker ps"` {
			t.Fatalf("approval command = %#v", got)
		}
		if got := approval[ApprovalKeyReason]; got != "command is not in the risk table" {
			t.Fatalf("approval reason = %#v", got)
		}
		if got, ok := approval[ApprovalKeyExpiresAt].(float64); !ok || int64(got) != 1700000000000 {
			t.Fatalf("approval expires_at = %#v", approval[ApprovalKeyExpiresAt])
		}
		if _, ok := payload[PayloadKeyFinal]; ok {
			t.Fatal("approval message must not be marked final")
		}
	case <-time.After(time.Second):
		t.Fatal("expected approval message to be delivered")
	}

	if msgID, ok := ch.CurrentToolFeedbackMessage("pico:sess-1"); !ok || msgID != "msg-progress" {
		t.Fatalf("tracked tool feedback = (%q, %v), want (msg-progress, true)", msgID, ok)
	}
}

func TestSend_ApprovalNoticeKeepsTrackedToolFeedback(t *testing.T) {
	ch := newTestPicoChannel(t)

	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	clientConn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{id: "conn-1", conn: clientConn, sessionID: "sess-1"})
	ch.RecordToolFeedbackMessage("pico:sess-1", "msg-progress", "🔧 `exec`\nRunning")

	if _, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "pico:sess-1",
		Content: "Approval response received.",
		Context: bus.InboundContext{
			Channel: "pico",
			ChatID:  "pico:sess-1",
			Raw: map[string]string{
				"message_kind": MessageKindApprovalNotice,
			},
		},
	}); err != nil {
		t.Fatalf("Send(approval notice) error = %v", err)
	}

	select {
	case msg := <-received:
		if msg.Type != TypeMessageCreate {
			t.Fatalf("approval notice type = %q, want %q", msg.Type, TypeMessageCreate)
		}
		if got := msg.Payload[PayloadKeyKind]; got != MessageKindApprovalNotice {
			t.Fatalf("approval notice kind = %#v, want %q", got, MessageKindApprovalNotice)
		}
		if _, ok := msg.Payload[PayloadKeyFinal]; ok {
			t.Fatal("approval notice must not be marked final")
		}
	case <-time.After(time.Second):
		t.Fatal("expected approval notice to be delivered")
	}

	if msgID, ok := ch.CurrentToolFeedbackMessage("pico:sess-1"); !ok || msgID != "msg-progress" {
		t.Fatalf("tracked tool feedback = (%q, %v), want (msg-progress, true)", msgID, ok)
	}
}

func TestSend_ToolCallsMessageIncludesModelName(t *testing.T) {
	ch := newTestPicoChannel(t)

	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	clientConn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{id: "conn-1", conn: clientConn, sessionID: "sess-1"})

	if _, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "pico:sess-1",
		Content: "",
		Context: bus.InboundContext{
			Channel: "pico",
			ChatID:  "pico:sess-1",
			Raw: map[string]string{
				"message_kind":      MessageKindToolCalls,
				PayloadKeyModelName: "gpt-5.4",
				PayloadKeyToolCalls: `[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"README.md\"}"}}]`,
			},
		},
	}); err != nil {
		t.Fatalf("Send(tool_calls) error = %v", err)
	}

	select {
	case msg := <-received:
		if msg.Type != TypeMessageCreate {
			t.Fatalf("tool_calls message type = %q, want %q", msg.Type, TypeMessageCreate)
		}
		payload := msg.Payload
		if got := payload[PayloadKeyKind]; got != MessageKindToolCalls {
			t.Fatalf("tool_calls kind = %#v, want %q", got, MessageKindToolCalls)
		}
		if got := payload[PayloadKeyModelName]; got != "gpt-5.4" {
			t.Fatalf("tool_calls model_name = %#v, want %q", got, "gpt-5.4")
		}
		if _, ok := payload[PayloadKeyToolCalls].([]any); !ok {
			t.Fatalf("tool_calls payload = %#v, want parsed array", payload[PayloadKeyToolCalls])
		}
	case <-time.After(time.Second):
		t.Fatal("expected tool_calls message to be delivered")
	}
}

func TestSend_ModelFailoverCarriesStructuredDetails(t *testing.T) {
	ch := newTestPicoChannel(t)

	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	clientConn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{id: "conn-1", conn: clientConn, sessionID: "sess-1"})

	if _, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "pico:sess-1",
		Content: "Model fallback: deepseek failed",
		Context: bus.InboundContext{
			Channel: "pico",
			ChatID:  "pico:sess-1",
			Raw: map[string]string{
				"message_kind": MessageKindModelFailover,
				PayloadKeyModelFailover: `{"failures":[{"provider":"opencode-go",` +
					`"model":"deepseek-v4.1-flash","reason":"auth","status":401,` +
					`"message":"Invalid credential"}],` +
					`"fallback_provider":"openrouter",` +
					`"fallback_model":"nvidia/nemotron-3-ultra-550b-a55b:free"}`,
			},
		},
	}); err != nil {
		t.Fatalf("Send(model_failover) error = %v", err)
	}

	select {
	case msg := <-received:
		payload := msg.Payload
		if got := payload[PayloadKeyKind]; got != MessageKindModelFailover {
			t.Fatalf("model_failover kind = %#v, want %q", got, MessageKindModelFailover)
		}
		failover, ok := payload[PayloadKeyModelFailover].(map[string]any)
		if !ok {
			t.Fatalf("model_failover payload = %#v, want parsed object", payload[PayloadKeyModelFailover])
		}
		failures, ok := failover["failures"].([]any)
		if !ok || len(failures) != 1 {
			t.Fatalf("failures = %#v, want one", failover["failures"])
		}
		if _, ok := payload[PayloadKeyFinal]; ok {
			t.Fatal("model_failover message must not be marked final")
		}
	case <-time.After(time.Second):
		t.Fatal("expected model_failover message to be delivered")
	}
}

func TestSend_ToolResultMessageIncludesCallIDAndOutput(t *testing.T) {
	ch := newTestPicoChannel(t)

	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	clientConn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{id: "conn-1", conn: clientConn, sessionID: "sess-1"})

	if _, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "pico:sess-1",
		Content: "test result",
		Context: bus.InboundContext{
			Channel: "pico",
			ChatID:  "pico:sess-1",
			Raw: map[string]string{
				"message_kind":       MessageKindToolResult,
				PayloadKeyToolCallID: "call_1",
			},
		},
	}); err != nil {
		t.Fatalf("Send(tool_result) error = %v", err)
	}

	select {
	case msg := <-received:
		if msg.Type != TypeMessageCreate {
			t.Fatalf("tool_result message type = %q, want %q", msg.Type, TypeMessageCreate)
		}
		if got := msg.Payload[PayloadKeyKind]; got != MessageKindToolResult {
			t.Fatalf("kind = %#v, want %q", got, MessageKindToolResult)
		}
		if got := msg.Payload[PayloadKeyToolCallID]; got != "call_1" {
			t.Fatalf("tool_call_id = %#v, want call_1", got)
		}
		if got := msg.Payload[PayloadKeyContent]; got != "test result" {
			t.Fatalf("content = %#v, want test result", got)
		}
	case <-time.After(time.Second):
		t.Fatal("expected tool_result message to be delivered")
	}
}

func TestSend_IncludesOutboundTokenUsage(t *testing.T) {
	ch := newTestPicoChannel(t)

	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	clientConn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{id: "conn-1", conn: clientConn, sessionID: "sess-1"})

	if _, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "pico:sess-1",
		Content: "answer",
		Usage: &bus.TokenUsage{
			InputTokens:         1234,
			OutputTokens:        567,
			TotalTokens:         1801,
			CacheReadTokens:     120,
			CacheCreationTokens: 80,
			CostUSD:             0.0123,
			DurationMS:          3800,
		},
	}); err != nil {
		t.Fatalf("Send() error = %v", err)
	}

	select {
	case msg := <-received:
		rawUsage, ok := msg.Payload[PayloadKeyUsage].(map[string]any)
		if !ok {
			t.Fatalf("usage payload = %#v, want map", msg.Payload[PayloadKeyUsage])
		}
		assertUsagePayloadNumber(t, rawUsage, "input_tokens", 1234)
		assertUsagePayloadNumber(t, rawUsage, "output_tokens", 567)
		assertUsagePayloadNumber(t, rawUsage, "total_tokens", 1801)
		assertUsagePayloadNumber(t, rawUsage, "cache_read_tokens", 120)
		assertUsagePayloadNumber(t, rawUsage, "cache_creation_tokens", 80)
		assertUsagePayloadNumber(t, rawUsage, "cost_usd", 0.0123)
		assertUsagePayloadNumber(t, rawUsage, "duration_ms", 3800)
	case <-time.After(time.Second):
		t.Fatal("expected answer message to be delivered")
	}
}

func assertUsagePayloadNumber(t *testing.T, payload map[string]any, key string, want float64) {
	t.Helper()
	got, ok := payload[key].(float64)
	if !ok || got != want {
		t.Fatalf("%s = %#v, want %v", key, payload[key], want)
	}
}

func TestSendPlaceholder_EmitsNormalMessageWithoutKind(t *testing.T) {
	ch := newTestPicoChannel(t)
	ch.bc.Placeholder.Enabled = true

	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	clientConn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{id: "conn-1", conn: clientConn, sessionID: "sess-1"})

	msgID, err := ch.SendPlaceholder(context.Background(), "pico:sess-1")
	if err != nil {
		t.Fatalf("SendPlaceholder() error = %v", err)
	}
	if msgID == "" {
		t.Fatal("expected placeholder message id")
	}

	select {
	case msg := <-received:
		if msg.Type != TypeMessageCreate {
			t.Fatalf("placeholder message type = %q, want %q", msg.Type, TypeMessageCreate)
		}
		payload := msg.Payload
		if got := payload["message_id"]; got != msgID {
			t.Fatalf("placeholder message_id = %#v, want %q", got, msgID)
		}
		if got := payload[PayloadKeyContent]; got != "Thinking..." {
			t.Fatalf("placeholder content = %#v, want %q", got, "Thinking...")
		}
		if got := payload[PayloadKeyPlaceholder]; got != true {
			t.Fatalf("placeholder marker = %#v, want true", got)
		}
		if got, ok := payload[PayloadKeyKind]; ok {
			t.Fatalf("placeholder kind = %#v, want absent", got)
		}
	case <-time.After(time.Second):
		t.Fatal("expected placeholder message to be delivered")
	}
}

func TestBeginStream_CreatesAndUpdatesSameMessage(t *testing.T) {
	ch := newTestPicoChannel(t)
	ch.config.Streaming = config.StreamingConfig{
		Enabled:         true,
		ThrottleSeconds: 1,
		MinGrowthChars:  1,
	}
	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	clientConn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{id: "conn-1", conn: clientConn, sessionID: "sess-1"})

	streamer, err := ch.BeginStream(context.Background(), "pico:sess-1")
	if err != nil {
		t.Fatalf("BeginStream() error = %v", err)
	}
	if setter, ok := streamer.(interface{ SetModelName(modelName string) }); ok {
		setter.SetModelName("gpt-5.4")
	}
	if err := streamer.Update(context.Background(), "hello"); err != nil {
		t.Fatalf("Update(first) error = %v", err)
	}
	first := mustReceivePicoMessage(t, received)
	if first.Type != TypeMessageCreate {
		t.Fatalf("first type = %q, want %q", first.Type, TypeMessageCreate)
	}
	msgID, _ := first.Payload["message_id"].(string)
	if msgID == "" {
		t.Fatalf("first message_id = %#v, want non-empty", first.Payload["message_id"])
	}
	if got := first.Payload[PayloadKeyContent]; got != "hello" {
		t.Fatalf("first content = %#v, want hello", got)
	}
	if got := first.Payload[PayloadKeyModelName]; got != "gpt-5.4" {
		t.Fatalf("first model_name = %#v, want %q", got, "gpt-5.4")
	}

	rawStreamer := streamer.(*picoStreamer)
	rawStreamer.mu.Lock()
	rawStreamer.lastAt = time.Now().Add(-2 * time.Second)
	rawStreamer.mu.Unlock()
	secondContent := "hello world with enough growth to pass the default streaming threshold"
	if err := streamer.Update(context.Background(), secondContent); err != nil {
		t.Fatalf("Update(second) error = %v", err)
	}
	second := mustReceivePicoMessage(t, received)
	if second.Type != TypeMessageUpdate {
		t.Fatalf("second type = %q, want %q", second.Type, TypeMessageUpdate)
	}
	if got := second.Payload["message_id"]; got != msgID {
		t.Fatalf("second message_id = %#v, want %q", got, msgID)
	}
	if got := second.Payload[PayloadKeyContent]; got != secondContent {
		t.Fatalf("second content = %#v, want %q", got, secondContent)
	}
	if got := second.Payload[PayloadKeyModelName]; got != "gpt-5.4" {
		t.Fatalf("second model_name = %#v, want %q", got, "gpt-5.4")
	}
}

func TestBeginStream_DefaultStreamingShowsSmallIncrements(t *testing.T) {
	ch := newTestPicoChannel(t)
	ch.config.Streaming = config.StreamingConfig{Enabled: true}
	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	clientConn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{id: "conn-1", conn: clientConn, sessionID: "sess-1"})

	streamer, err := ch.BeginStream(context.Background(), "pico:sess-1")
	if err != nil {
		t.Fatalf("BeginStream() error = %v", err)
	}
	if err := streamer.Update(context.Background(), "h"); err != nil {
		t.Fatalf("Update(first) error = %v", err)
	}
	first := mustReceivePicoMessage(t, received)
	if first.Type != TypeMessageCreate {
		t.Fatalf("first type = %q, want %q", first.Type, TypeMessageCreate)
	}
	msgID, _ := first.Payload["message_id"].(string)
	if msgID == "" {
		t.Fatalf("first message_id = %#v, want non-empty", first.Payload["message_id"])
	}

	if err := streamer.Update(context.Background(), "he"); err != nil {
		t.Fatalf("Update(second) error = %v", err)
	}
	second := mustReceivePicoMessage(t, received)
	if second.Type != TypeMessageUpdate {
		t.Fatalf("second type = %q, want %q", second.Type, TypeMessageUpdate)
	}
	if got := second.Payload["message_id"]; got != msgID {
		t.Fatalf("second message_id = %#v, want %q", got, msgID)
	}
	if got := second.Payload[PayloadKeyContent]; got != "he" {
		t.Fatalf("second content = %#v, want he", got)
	}
}

func TestBeginStream_StreamsReasoningAsThoughtUpdates(t *testing.T) {
	ch := newTestPicoChannel(t)
	ch.config.Streaming = config.StreamingConfig{Enabled: true}
	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	clientConn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{id: "conn-1", conn: clientConn, sessionID: "sess-1"})

	streamer, err := ch.BeginStream(context.Background(), "pico:sess-1")
	if err != nil {
		t.Fatalf("BeginStream() error = %v", err)
	}
	reasoningStreamer, ok := streamer.(bus.ReasoningStreamer)
	if !ok {
		t.Fatal("pico stream should support reasoning updates")
	}
	if setter, ok := streamer.(interface{ SetModelName(modelName string) }); ok {
		setter.SetModelName("gpt-5.4-mini")
	}
	if err := reasoningStreamer.UpdateReasoning(context.Background(), "thinking"); err != nil {
		t.Fatalf("UpdateReasoning(first) error = %v", err)
	}
	first := mustReceivePicoMessage(t, received)
	if first.Type != TypeMessageCreate {
		t.Fatalf("first type = %q, want %q", first.Type, TypeMessageCreate)
	}
	msgID, _ := first.Payload["message_id"].(string)
	if msgID == "" {
		t.Fatalf("first message_id = %#v, want non-empty", first.Payload["message_id"])
	}
	if got := first.Payload[PayloadKeyKind]; got != MessageKindThought {
		t.Fatalf("first kind = %#v, want %q", got, MessageKindThought)
	}
	if got := first.Payload[PayloadKeyContent]; got != "thinking" {
		t.Fatalf("first content = %#v, want thinking", got)
	}
	if got := first.Payload[PayloadKeyModelName]; got != "gpt-5.4-mini" {
		t.Fatalf("first model_name = %#v, want %q", got, "gpt-5.4-mini")
	}

	if err := reasoningStreamer.UpdateReasoning(context.Background(), "thinking more"); err != nil {
		t.Fatalf("UpdateReasoning(second) error = %v", err)
	}
	second := mustReceivePicoMessage(t, received)
	if second.Type != TypeMessageUpdate {
		t.Fatalf("second type = %q, want %q", second.Type, TypeMessageUpdate)
	}
	if got := second.Payload["message_id"]; got != msgID {
		t.Fatalf("second message_id = %#v, want %q", got, msgID)
	}
	if got := second.Payload[PayloadKeyKind]; got != MessageKindThought {
		t.Fatalf("second kind = %#v, want %q", got, MessageKindThought)
	}
	if got := second.Payload[PayloadKeyContent]; got != "thinking more" {
		t.Fatalf("second content = %#v, want thinking more", got)
	}
	if got := second.Payload[PayloadKeyModelName]; got != "gpt-5.4-mini" {
		t.Fatalf("second model_name = %#v, want %q", got, "gpt-5.4-mini")
	}
}

func TestBeginStream_ThrottlesIntermediateUpdatesAndFinalFlushes(t *testing.T) {
	ch := newTestPicoChannel(t)
	ch.config.Streaming = config.StreamingConfig{
		Enabled:         true,
		ThrottleSeconds: 60,
		MinGrowthChars:  100,
	}
	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	clientConn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{id: "conn-1", conn: clientConn, sessionID: "sess-1"})

	streamer, err := ch.BeginStream(context.Background(), "pico:sess-1")
	if err != nil {
		t.Fatalf("BeginStream() error = %v", err)
	}
	if err := streamer.Update(context.Background(), "first"); err != nil {
		t.Fatalf("Update(first) error = %v", err)
	}
	if err := streamer.Update(context.Background(), "first plus short growth"); err != nil {
		t.Fatalf("Update(throttled) error = %v", err)
	}
	if err := streamer.Update(context.Background(), "first"+strings.Repeat("x", 120)); err != nil {
		t.Fatalf("Update(enough growth too soon) error = %v", err)
	}

	first := mustReceivePicoMessage(t, received)
	if first.Type != TypeMessageCreate {
		t.Fatalf("first type = %q, want %q", first.Type, TypeMessageCreate)
	}
	if _, ok := first.Payload[PayloadKeyFinal]; ok {
		t.Fatal("stream update must not be marked final")
	}
	msgID, _ := first.Payload["message_id"].(string)
	assertNoPicoMessage(t, received)

	rawStreamer := streamer.(*picoStreamer)
	rawStreamer.mu.Lock()
	rawStreamer.lastAt = time.Now().Add(-61 * time.Second)
	rawStreamer.mu.Unlock()
	if err := streamer.Update(context.Background(), "first plus small growth"); err != nil {
		t.Fatalf("Update(enough time too little growth) error = %v", err)
	}
	assertNoPicoMessage(t, received)

	if err := streamer.Finalize(context.Background(), "first plus final text"); err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}
	final := mustReceivePicoMessage(t, received)
	if final.Type != TypeMessageUpdate {
		t.Fatalf("final type = %q, want %q", final.Type, TypeMessageUpdate)
	}
	if got := final.Payload["message_id"]; got != msgID {
		t.Fatalf("final message_id = %#v, want %q", got, msgID)
	}
	if got := final.Payload[PayloadKeyContent]; got != "first plus final text" {
		t.Fatalf("final content = %#v, want final text", got)
	}
	if got := final.Payload[PayloadKeyFinal]; got != true {
		t.Fatalf("final flag = %#v, want true", got)
	}
	assertNoPicoMessage(t, received)
}

func TestBeginStream_FinalizeIncludesContextUsage(t *testing.T) {
	ch := newTestPicoChannel(t)
	ch.config.Streaming = config.StreamingConfig{
		Enabled:         true,
		ThrottleSeconds: 0,
		MinGrowthChars:  0,
	}
	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	clientConn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{id: "conn-1", conn: clientConn, sessionID: "sess-1"})

	streamer, err := ch.BeginStream(context.Background(), "pico:sess-1")
	if err != nil {
		t.Fatalf("BeginStream() error = %v", err)
	}
	if setter, ok := streamer.(interface{ SetModelName(modelName string) }); ok {
		setter.SetModelName("gpt-5.4")
	}
	if err := streamer.Update(context.Background(), "partial"); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	first := mustReceivePicoMessage(t, received)
	msgID, _ := first.Payload["message_id"].(string)

	contextStreamer, ok := streamer.(interface {
		FinalizeWithContext(ctx context.Context, content string, usage *bus.ContextUsage) error
	})
	if !ok {
		t.Fatal("streamer should support FinalizeWithContext")
	}
	if err := contextStreamer.FinalizeWithContext(context.Background(), "final", &bus.ContextUsage{
		UsedTokens:        10,
		TotalTokens:       100,
		HistoryTokens:     5,
		CompressAtTokens:  80,
		SummarizeAtTokens: 60,
		UsedPercent:       10,
	}); err != nil {
		t.Fatalf("FinalizeWithContext() error = %v", err)
	}

	final := mustReceivePicoMessage(t, received)
	if final.Type != TypeMessageUpdate {
		t.Fatalf("final type = %q, want %q", final.Type, TypeMessageUpdate)
	}
	if got := final.Payload["message_id"]; got != msgID {
		t.Fatalf("final message_id = %#v, want %q", got, msgID)
	}
	if got := final.Payload[PayloadKeyModelName]; got != "gpt-5.4" {
		t.Fatalf("final model_name = %#v, want %q", got, "gpt-5.4")
	}
	rawUsage, ok := final.Payload["context_usage"].(map[string]any)
	if !ok {
		t.Fatalf("final context_usage = %#v, want map", final.Payload["context_usage"])
	}
	if got := rawUsage["used_tokens"]; got != float64(10) {
		t.Fatalf("used_tokens = %#v, want 10", got)
	}
	if got := rawUsage["history_tokens"]; got != float64(5) {
		t.Fatalf("history_tokens = %#v, want 5", got)
	}
	if got := rawUsage["summarize_at_tokens"]; got != float64(60) {
		t.Fatalf("summarize_at_tokens = %#v, want 60", got)
	}
}

func TestCreateAndAddConnection_RespectsMaxConnectionsConcurrently(t *testing.T) {
	ch := newTestPicoChannel(t)

	const (
		maxConns   = 5
		goroutines = 64
		sessionID  = "session-a"
	)

	var wg sync.WaitGroup
	var mu sync.Mutex
	successCount := 0
	errCount := 0

	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()

			pc, err := ch.createAndAddConnection(nil, sessionID, maxConns)
			mu.Lock()
			defer mu.Unlock()

			if err == nil {
				successCount++
				if pc == nil {
					t.Errorf("pc is nil on success")
				}
				return
			}
			if !errors.Is(err, channels.ErrTemporary) {
				t.Errorf("unexpected error: %v", err)
				return
			}
			errCount++
		}()
	}
	wg.Wait()

	if successCount > maxConns {
		t.Fatalf("successCount=%d > maxConns=%d", successCount, maxConns)
	}
	if successCount+errCount != goroutines {
		t.Fatalf("success=%d err=%d total=%d want=%d", successCount, errCount, successCount+errCount, goroutines)
	}
	if got := ch.currentConnCount(); got != maxConns {
		t.Fatalf("currentConnCount=%d want=%d", got, maxConns)
	}
}

func TestRemoveConnection_CleansBothIndexes(t *testing.T) {
	ch := newTestPicoChannel(t)

	pc, err := ch.createAndAddConnection(nil, "session-cleanup", 10)
	if err != nil {
		t.Fatalf("createAndAddConnection: %v", err)
	}

	removed := ch.removeConnection(pc.id)
	if removed == nil {
		t.Fatal("removeConnection returned nil")
	}

	ch.connsMu.RLock()
	defer ch.connsMu.RUnlock()

	if _, ok := ch.connections[pc.id]; ok {
		t.Fatalf("connID %s still exists in connections", pc.id)
	}
	if _, ok := ch.sessionConnections[pc.sessionID]; ok {
		t.Fatalf("session %s still exists in sessionConnections", pc.sessionID)
	}
	if got := len(ch.connections); got != 0 {
		t.Fatalf("len(connections)=%d want=0", got)
	}
}

func TestBroadcastToSession_TargetsOnlyRequestedSession(t *testing.T) {
	ch := newTestPicoChannel(t)

	target := &picoConn{id: "target", sessionID: "s-target"}
	target.closed.Store(true)
	ch.addConnForTest(target)

	other := &picoConn{id: "other", sessionID: "s-other"}
	ch.addConnForTest(other)

	err := ch.broadcastToSession("pico:s-target", newMessage(TypeMessageCreate, map[string]any{"content": "hello"}))
	if err == nil {
		t.Fatal("expected send failure due to closed target connection")
	}
	if !errors.Is(err, channels.ErrSendFailed) {
		t.Fatalf("expected ErrSendFailed, got %v", err)
	}
}

func TestBroadcastToSession_SendsActivityToAllSessionsObserver(t *testing.T) {
	ch := newTestPicoChannel(t)
	observerConn, observerMessages, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{
		id:        "observer",
		conn:      observerConn,
		sessionID: allSessionsSessionID,
	})

	err := ch.broadcastToSession("pico:s-target", newMessage(TypeMessageCreate, map[string]any{
		PayloadKeyContent: "secret",
	}))
	if !errors.Is(err, channels.ErrSendFailed) {
		t.Fatalf("broadcastToSession() error = %v, want ErrSendFailed", err)
	}

	activity := mustReceivePicoMessage(t, observerMessages)
	if activity.Type != TypeSessionActivity {
		t.Fatalf("activity type = %q, want %q", activity.Type, TypeSessionActivity)
	}
	if activity.SessionID != "s-target" {
		t.Fatalf("activity session_id = %q, want %q", activity.SessionID, "s-target")
	}
	if got := activity.Payload[PayloadKeyEvent]; got != TypeMessageCreate {
		t.Fatalf("activity event = %#v, want %q", got, TypeMessageCreate)
	}
	if _, exists := activity.Payload[PayloadKeyContent]; exists {
		t.Fatal("activity payload must not include message content")
	}
}

func TestBroadcastToSession_ToolCardsDoNotEmitSessionActivity(t *testing.T) {
	ch := newTestPicoChannel(t)
	observerConn, observerMessages, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{
		id:        "observer",
		conn:      observerConn,
		sessionID: allSessionsSessionID,
	})

	for _, kind := range []string{MessageKindToolCalls, MessageKindToolResult} {
		_ = ch.broadcastToSession("pico:s-target", newMessage(TypeMessageCreate, map[string]any{
			PayloadKeyKind: kind,
		}))
	}

	select {
	case activity := <-observerMessages:
		t.Fatalf("tool card emitted session activity: %+v", activity)
	default:
	}
}

func TestSetCompactionState_BroadcastsSessionCompaction(t *testing.T) {
	ch := newTestPicoChannel(t)

	var (
		gotChatID string
		gotMsg    PicoMessage
	)
	ch.broadcastFn = func(chatID string, msg PicoMessage) error {
		gotChatID = chatID
		gotMsg = msg
		return nil
	}

	if err := ch.SetCompactionState(
		context.Background(),
		"pico:sess-1",
		channels.CompactionStateCompleted,
	); err != nil {
		t.Fatalf("SetCompactionState() error = %v", err)
	}

	if gotChatID != "pico:sess-1" {
		t.Fatalf("chatID = %q, want pico:sess-1", gotChatID)
	}
	if gotMsg.Type != TypeSessionCompaction {
		t.Fatalf("type = %q, want %q", gotMsg.Type, TypeSessionCompaction)
	}
	if got := gotMsg.Payload[PayloadKeyCompactionPhase]; got != string(channels.CompactionStateCompleted) {
		t.Fatalf("phase = %#v, want completed", got)
	}
}

func TestSetContextUsage_BroadcastsContextUsage(t *testing.T) {
	ch := newTestPicoChannel(t)

	var (
		gotChatID string
		gotMsg    PicoMessage
	)
	ch.broadcastFn = func(chatID string, msg PicoMessage) error {
		gotChatID = chatID
		gotMsg = msg
		return nil
	}

	usage := &bus.ContextUsage{
		UsedTokens:        1200,
		TotalTokens:       8000,
		HistoryTokens:     900,
		CompressAtTokens:  6000,
		SummarizeAtTokens: 4500,
		UsedPercent:       20,
	}
	if err := ch.SetContextUsage(context.Background(), "pico:sess-usage", usage); err != nil {
		t.Fatalf("SetContextUsage() error = %v", err)
	}

	if gotChatID != "pico:sess-usage" {
		t.Fatalf("chatID = %q, want pico:sess-usage", gotChatID)
	}
	if gotMsg.Type != TypeContextUsage {
		t.Fatalf("type = %q, want %q", gotMsg.Type, TypeContextUsage)
	}
	rawUsage, ok := gotMsg.Payload["context_usage"].(map[string]any)
	if !ok {
		t.Fatalf("context_usage = %#v, want map payload", gotMsg.Payload["context_usage"])
	}
	if rawUsage["used_tokens"] != 1200 || rawUsage["total_tokens"] != 8000 {
		t.Fatalf("context_usage = %#v, want 1200/8000 tokens", rawUsage)
	}
}

func TestSetContextUsage_DoesNotEmitSessionActivity(t *testing.T) {
	ch := newTestPicoChannel(t)
	observerConn, observerMessages, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{
		id:        "observer",
		conn:      observerConn,
		sessionID: allSessionsSessionID,
	})

	_ = ch.broadcastToSession("pico:s-target", newMessage(TypeContextUsage, map[string]any{
		"context_usage": map[string]any{"used_tokens": 1, "total_tokens": 2},
	}))

	select {
	case activity := <-observerMessages:
		t.Fatalf("context usage emitted session activity: %+v", activity)
	default:
	}
}

func TestStartTyping_EmitsActivityWithoutSessionClient(t *testing.T) {
	ch := newTestPicoChannel(t)
	observerConn, observerMessages, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{
		id:        "observer",
		conn:      observerConn,
		sessionID: allSessionsSessionID,
	})

	stop, err := ch.StartTyping(context.Background(), "pico:s-target")
	if err != nil {
		t.Fatalf("StartTyping() error = %v", err)
	}
	if stop == nil {
		t.Fatal("StartTyping() returned a nil stop function")
	}

	started := mustReceivePicoMessage(t, observerMessages)
	if started.Type != TypeSessionActivity {
		t.Fatalf("activity type = %q, want %q", started.Type, TypeSessionActivity)
	}
	if got := started.Payload[PayloadKeyEvent]; got != TypeTypingStart {
		t.Fatalf("activity event = %#v, want %q", got, TypeTypingStart)
	}
	if startedAt, ok := started.Payload[PayloadKeyStartedAt].(float64); !ok || startedAt <= 0 {
		t.Fatalf("started_at = %#v, want positive epoch milliseconds", started.Payload[PayloadKeyStartedAt])
	}

	stop()

	stopped := mustReceivePicoMessage(t, observerMessages)
	if got := stopped.Payload[PayloadKeyEvent]; got != TypeTypingStop {
		t.Fatalf("activity event = %#v, want %q", got, TypeTypingStop)
	}
}

func TestTypingSnapshotReplaysActiveTurnToNewConnections(t *testing.T) {
	ch := newTestPicoChannel(t)
	stop, err := ch.StartTyping(context.Background(), "pico:s-target")
	if err != nil {
		t.Fatalf("StartTyping() error = %v", err)
	}

	sessionConn, sessionMessages, sessionCleanup := newTestPicoWebSocket(t)
	defer sessionCleanup()
	sessionPC := &picoConn{id: "session", conn: sessionConn, sessionID: "s-target"}
	ch.sendTypingSnapshot(sessionPC)

	started := mustReceivePicoMessage(t, sessionMessages)
	if started.Type != TypeTypingStart {
		t.Fatalf("type = %q, want %q", started.Type, TypeTypingStart)
	}
	if started.SessionID != "s-target" {
		t.Fatalf("session_id = %q, want s-target", started.SessionID)
	}
	if startedAt, ok := started.Payload[PayloadKeyStartedAt].(float64); !ok || startedAt <= 0 {
		t.Fatalf("started_at = %#v, want positive epoch milliseconds", started.Payload[PayloadKeyStartedAt])
	}

	observerConn, observerMessages, observerCleanup := newTestPicoWebSocket(t)
	defer observerCleanup()
	observerPC := &picoConn{id: "observer", conn: observerConn, sessionID: allSessionsSessionID}
	ch.sendTypingSnapshot(observerPC)

	activity := mustReceivePicoMessage(t, observerMessages)
	if activity.Type != TypeSessionActivity {
		t.Fatalf("type = %q, want %q", activity.Type, TypeSessionActivity)
	}
	if activity.SessionID != "s-target" {
		t.Fatalf("session_id = %q, want s-target", activity.SessionID)
	}
	if got := activity.Payload[PayloadKeyEvent]; got != TypeTypingStart {
		t.Fatalf("activity event = %#v, want %q", got, TypeTypingStart)
	}

	stop()

	ch.sendTypingSnapshot(sessionPC)
	assertNoPicoMessage(t, sessionMessages)
}

func TestBroadcastToSession_ActivityCarriesFinalFlag(t *testing.T) {
	ch := newTestPicoChannel(t)
	observerConn, observerMessages, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{
		id:        "observer",
		conn:      observerConn,
		sessionID: allSessionsSessionID,
	})

	_ = ch.broadcastToSession("pico:s-target", newMessage(TypeMessageCreate, map[string]any{
		PayloadKeyContent: "secret",
		PayloadKeyFinal:   true,
	}))

	activity := mustReceivePicoMessage(t, observerMessages)
	if activity.Type != TypeSessionActivity {
		t.Fatalf("activity type = %q, want %q", activity.Type, TypeSessionActivity)
	}
	if got := activity.Payload[PayloadKeyFinal]; got != true {
		t.Fatalf("activity final = %#v, want true", got)
	}
	if _, exists := activity.Payload[PayloadKeyContent]; exists {
		t.Fatal("activity payload must not include message content")
	}
}

func TestBroadcastToSession_EmitsTypingStartWithoutSessionClient(t *testing.T) {
	ch := newTestPicoChannel(t)
	observerConn, observerMessages, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{
		id:        "observer",
		conn:      observerConn,
		sessionID: allSessionsSessionID,
	})

	_ = ch.broadcastToSession("pico:s-target", newMessage(TypeTypingStart, nil))

	activity := mustReceivePicoMessage(t, observerMessages)
	if activity.Type != TypeSessionActivity {
		t.Fatalf("activity type = %q, want %q", activity.Type, TypeSessionActivity)
	}
	if activity.SessionID != "s-target" {
		t.Fatalf("activity session_id = %q, want %q", activity.SessionID, "s-target")
	}
	if got := activity.Payload[PayloadKeyEvent]; got != TypeTypingStart {
		t.Fatalf("activity event = %#v, want %q", got, TypeTypingStart)
	}
}

func TestHandleWebSocket_AllSessionsObserverReceivesActivity(t *testing.T) {
	ch := newTestPicoChannel(t)
	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	server := httptest.NewServer(ch)
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/pico/ws?all_sessions=1"
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": {"Bearer test-token"},
	})
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	defer resp.Body.Close()
	defer conn.Close()

	deadline := time.Now().Add(time.Second)
	for ch.currentConnCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := ch.currentConnCount(); got != 1 {
		t.Fatalf("currentConnCount() = %d, want 1", got)
	}

	_ = ch.broadcastToSession("pico:s-target", newMessage(TypeMessageCreate, map[string]any{
		PayloadKeyContent: "secret",
	}))

	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	var activity PicoMessage
	if err := conn.ReadJSON(&activity); err != nil {
		t.Fatalf("ReadJSON() error = %v", err)
	}
	if activity.Type != TypeSessionActivity {
		t.Fatalf("activity type = %q, want %q", activity.Type, TypeSessionActivity)
	}
	if activity.SessionID != "s-target" {
		t.Fatalf("activity session_id = %q, want %q", activity.SessionID, "s-target")
	}
	if got := activity.Payload[PayloadKeyEvent]; got != TypeMessageCreate {
		t.Fatalf("activity event = %#v, want %q", got, TypeMessageCreate)
	}
}

func TestHandleMessageSend_RejectsAllSessionsConnection(t *testing.T) {
	ch := newTestPicoChannel(t)
	conn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()

	pc := &picoConn{id: "observer", conn: conn, sessionID: allSessionsSessionID}
	ch.handleMessageSend(pc, newMessage(TypeMessageSend, map[string]any{
		PayloadKeyContent: "hello",
	}))

	errMsg := mustReceivePicoMessage(t, received)
	if errMsg.Type != TypeError {
		t.Fatalf("message type = %q, want %q", errMsg.Type, TypeError)
	}
	if got := errMsg.Payload["code"]; got != "read_only" {
		t.Fatalf("error code = %#v, want %q", got, "read_only")
	}
}

func TestBroadcastToSession_EmitsTypingStartWithSessionClient(t *testing.T) {
	ch := newTestPicoChannel(t)

	observerConn, observerMessages, observerCleanup := newTestPicoWebSocket(t)
	defer observerCleanup()
	ch.addConnForTest(&picoConn{
		id:        "observer",
		conn:      observerConn,
		sessionID: allSessionsSessionID,
	})

	targetConn, targetMessages, targetCleanup := newTestPicoWebSocket(t)
	defer targetCleanup()
	ch.addConnForTest(&picoConn{
		id:        "target",
		conn:      targetConn,
		sessionID: "s-target",
	})

	if err := ch.broadcastToSession("pico:s-target", newMessage(TypeTypingStart, nil)); err != nil {
		t.Fatalf("broadcastToSession() error = %v", err)
	}

	direct := mustReceivePicoMessage(t, targetMessages)
	if direct.Type != TypeTypingStart {
		t.Fatalf("direct type = %q, want %q", direct.Type, TypeTypingStart)
	}

	activity := mustReceivePicoMessage(t, observerMessages)
	if activity.Type != TypeSessionActivity {
		t.Fatalf("activity type = %q, want %q", activity.Type, TypeSessionActivity)
	}
	if got := activity.Payload[PayloadKeyEvent]; got != TypeTypingStart {
		t.Fatalf("activity event = %#v, want %q", got, TypeTypingStart)
	}
}

func TestSendMedia_ResolvesMediaBeforeDelivery(t *testing.T) {
	ch := newTestPicoChannel(t)
	store := media.NewFileMediaStore()
	ch.SetMediaStore(store)

	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	localPath := filepath.Join(t.TempDir(), "report.txt")
	if err := os.WriteFile(localPath, []byte("attachment body"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	ref, err := store.Store(localPath, media.MediaMeta{
		Filename:    "report.txt",
		ContentType: "text/plain",
	}, "test-scope")
	if err != nil {
		t.Fatalf("Store() error = %v", err)
	}

	closedConn := &picoConn{id: "closed", sessionID: "sess-1"}
	closedConn.closed.Store(true)
	ch.addConnForTest(closedConn)

	_, err = ch.SendMedia(context.Background(), bus.OutboundMediaMessage{
		ChatID: "pico:sess-1",
		Parts: []bus.MediaPart{{
			Ref:         ref,
			Type:        "file",
			Filename:    "report.txt",
			ContentType: "text/plain",
		}},
	})
	if !errors.Is(err, channels.ErrSendFailed) {
		t.Fatalf("SendMedia() error = %v, want ErrSendFailed", err)
	}
}

func TestSendMedia_DismissesTrackedToolFeedbackMessage(t *testing.T) {
	ch := newTestPicoChannel(t)
	store := media.NewFileMediaStore()
	ch.SetMediaStore(store)

	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	clientConn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{id: "conn-1", conn: clientConn, sessionID: "sess-1"})

	localPath := filepath.Join(t.TempDir(), "report.txt")
	if err := os.WriteFile(localPath, []byte("attachment body"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	ref, err := store.Store(localPath, media.MediaMeta{
		Filename:    "report.txt",
		ContentType: "text/plain",
	}, "test-scope")
	if err != nil {
		t.Fatalf("Store() error = %v", err)
	}

	ch.RecordToolFeedbackMessage("pico:sess-1", "msg-progress", "🔧 `read_file`")

	var deleted struct {
		chatID    string
		messageID string
	}
	ch.deleteMessageFn = func(_ context.Context, chatID string, messageID string) error {
		deleted.chatID = chatID
		deleted.messageID = messageID
		return nil
	}

	_, err = ch.SendMedia(context.Background(), bus.OutboundMediaMessage{
		ChatID: "pico:sess-1",
		Parts: []bus.MediaPart{{
			Ref:         ref,
			Type:        "file",
			Filename:    "report.txt",
			ContentType: "text/plain",
		}},
	})
	if err != nil {
		t.Fatalf("SendMedia() error = %v", err)
	}

	select {
	case msg := <-received:
		if msg.Type != TypeMessageCreate {
			t.Fatalf("message type = %q, want %q", msg.Type, TypeMessageCreate)
		}
	case <-time.After(time.Second):
		t.Fatal("expected media message to be delivered")
	}

	if deleted.chatID != "pico:sess-1" || deleted.messageID != "msg-progress" {
		t.Fatalf("unexpected delete target: %+v", deleted)
	}
	if _, ok := ch.CurrentToolFeedbackMessage("pico:sess-1"); ok {
		t.Fatal("expected tracked tool feedback to be cleared after media delivery")
	}
}

func TestSendMedia_IncludesCaptionAndAttachmentsInSinglePayload(t *testing.T) {
	ch := newTestPicoChannel(t)
	store := media.NewFileMediaStore()
	ch.SetMediaStore(store)

	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	clientConn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{id: "conn-1", conn: clientConn, sessionID: "sess-1"})

	localPath := filepath.Join(t.TempDir(), "photo.png")
	if err := os.WriteFile(localPath, []byte("png-body"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	ref, err := store.Store(localPath, media.MediaMeta{
		Filename:    "photo.png",
		ContentType: "image/png",
	}, "test-scope")
	if err != nil {
		t.Fatalf("Store() error = %v", err)
	}

	_, err = ch.SendMedia(context.Background(), bus.OutboundMediaMessage{
		ChatID: "pico:sess-1",
		Parts: []bus.MediaPart{{
			Ref:         ref,
			Type:        "image",
			Filename:    "photo.png",
			ContentType: "image/png",
			Caption:     "recipe translation",
		}},
	})
	if err != nil {
		t.Fatalf("SendMedia() error = %v", err)
	}

	select {
	case msg := <-received:
		if msg.Type != TypeMessageCreate {
			t.Fatalf("message type = %q, want %q", msg.Type, TypeMessageCreate)
		}
		payload := msg.Payload
		if got := payload[PayloadKeyContent]; got != "recipe translation" {
			t.Fatalf("content = %#v, want %q", got, "recipe translation")
		}
		rawAttachments, ok := payload["attachments"].([]any)
		if !ok || len(rawAttachments) != 1 {
			t.Fatalf("attachments = %#v, want 1 attachment", payload["attachments"])
		}
		attachment, ok := rawAttachments[0].(map[string]any)
		if !ok {
			t.Fatalf("attachment = %#v, want map", rawAttachments[0])
		}
		if got := attachment["type"]; got != "image" {
			t.Fatalf("attachment type = %#v, want image", got)
		}
		if got := attachment["filename"]; got != "photo.png" {
			t.Fatalf("attachment filename = %#v, want photo.png", got)
		}
	case <-time.After(time.Second):
		t.Fatal("expected media payload to be delivered")
	}
}

func TestPicoDownloadURLForRef(t *testing.T) {
	got, err := picoDownloadURLForRef("media://attachment-1")
	if err != nil {
		t.Fatalf("picoDownloadURLForRef() error = %v", err)
	}
	if got != "/pico/media/attachment-1" {
		t.Fatalf("picoDownloadURLForRef() = %q, want %q", got, "/pico/media/attachment-1")
	}
}

func TestHandleMediaDownload_ServesStoredFile(t *testing.T) {
	ch := newTestPicoChannel(t)
	store := media.NewFileMediaStore()
	ch.SetMediaStore(store)

	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	localPath := filepath.Join(t.TempDir(), "report.txt")
	if err := os.WriteFile(localPath, []byte("downloadable"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	ref, err := store.Store(localPath, media.MediaMeta{
		Filename:    "report.txt",
		ContentType: "text/plain",
	}, "test-scope")
	if err != nil {
		t.Fatalf("Store() error = %v", err)
	}

	refID := strings.TrimPrefix(ref, "media://")
	req := httptest.NewRequest("GET", "/pico/media/"+refID, nil)
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()

	ch.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if body := rec.Body.String(); body != "downloadable" {
		t.Fatalf("body = %q, want %q", body, "downloadable")
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain" {
		t.Fatalf("Content-Type = %q, want %q", got, "text/plain")
	}
}

func TestSend_StructuredErrorEmitsErrorKindMessageCreate(t *testing.T) {
	ch := newTestPicoChannel(t)
	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	clientConn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{id: "conn-1", conn: clientConn, sessionID: "sess-1"})

	const safeContent = "The model provider could not complete the request. Please try again."
	if _, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "pico:sess-1",
		Content: safeContent,
		Context: bus.InboundContext{
			Channel:          "pico",
			ChatID:           "pico:sess-1",
			MessageID:        "req-123",
			ReplyToMessageID: "req-123",
			Raw:              map[string]string{"outbound_kind": "final"},
		},
		Error: &bus.OutboundError{Code: bus.OutboundErrorProvider, Retryable: true},
	}); err != nil {
		t.Fatalf("Send(error) error = %v", err)
	}

	msg := mustReceivePicoMessage(t, received)
	if msg.Type != TypeMessageCreate {
		t.Fatalf("message type = %q, want %q", msg.Type, TypeMessageCreate)
	}
	if msg.SessionID != "sess-1" {
		t.Fatalf("session_id = %q, want sess-1", msg.SessionID)
	}
	if got := msg.Payload[PayloadKeyKind]; got != MessageKindError {
		t.Fatalf("kind = %#v, want %q", got, MessageKindError)
	}
	if got := msg.Payload[PayloadKeyFinal]; got != true {
		t.Fatalf("final = %#v, want true", got)
	}
	if got := msg.Payload[PayloadKeyContent]; got != safeContent {
		t.Fatalf("content = %#v, want %q", got, safeContent)
	}
	errorPayload, ok := msg.Payload[PayloadKeyError].(map[string]any)
	if !ok {
		t.Fatalf("error payload = %#v, want map", msg.Payload[PayloadKeyError])
	}
	if got := errorPayload["code"]; got != string(bus.OutboundErrorProvider) {
		t.Fatalf("error code = %#v, want %q", got, bus.OutboundErrorProvider)
	}
	if got := errorPayload["request_id"]; got != "req-123" {
		t.Fatalf("request_id = %#v, want req-123", got)
	}
	if got := errorPayload["retryable"]; got != true {
		t.Fatalf("retryable = %#v, want true", got)
	}
	if len(errorPayload) != 3 {
		t.Fatalf("unexpected error payload keys: %#v", errorPayload)
	}
}

func TestSend_StructuredErrorWithoutRequestIDStaysStructured(t *testing.T) {
	ch := newTestPicoChannel(t)
	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer ch.Stop(context.Background())

	clientConn, received, cleanup := newTestPicoWebSocket(t)
	defer cleanup()
	ch.addConnForTest(&picoConn{id: "conn-1", conn: clientConn, sessionID: "sess-1"})

	const safeContent = "The model provider is rate limiting requests. Please try again shortly."
	if _, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "pico:sess-1",
		Content: safeContent,
		Context: bus.InboundContext{
			Channel: "pico",
			ChatID:  "pico:sess-1",
		},
		Error: &bus.OutboundError{Code: bus.OutboundErrorRateLimit, Retryable: true},
	}); err != nil {
		t.Fatalf("Send(error without request id) error = %v", err)
	}

	msg := mustReceivePicoMessage(t, received)
	if msg.Type != TypeMessageCreate {
		t.Fatalf("message type = %q, want %q", msg.Type, TypeMessageCreate)
	}
	if got := msg.Payload[PayloadKeyKind]; got != MessageKindError {
		t.Fatalf("kind = %#v, want %q", got, MessageKindError)
	}
	if got := msg.Payload[PayloadKeyFinal]; got != true {
		t.Fatalf("final = %#v, want true", got)
	}
	if got := msg.Payload[PayloadKeyContent]; got != safeContent {
		t.Fatalf("content = %#v, want %q", got, safeContent)
	}
	errorPayload, ok := msg.Payload[PayloadKeyError].(map[string]any)
	if !ok {
		t.Fatalf("error payload = %#v, want map", msg.Payload[PayloadKeyError])
	}
	if got := errorPayload["code"]; got != string(bus.OutboundErrorRateLimit) {
		t.Fatalf("error code = %#v, want %q", got, bus.OutboundErrorRateLimit)
	}
	if got := errorPayload["retryable"]; got != true {
		t.Fatalf("retryable = %#v, want true", got)
	}
	if _, exists := errorPayload["request_id"]; exists {
		t.Fatalf("unexpected request_id in error payload: %#v", errorPayload)
	}
}

func mustReceivePicoMessage(t *testing.T, received <-chan PicoMessage) PicoMessage {
	t.Helper()
	select {
	case msg := <-received:
		return msg
	case <-time.After(time.Second):
		t.Fatal("expected pico message")
	}
	return PicoMessage{}
}

func assertNoPicoMessage(t *testing.T, received <-chan PicoMessage) {
	t.Helper()
	select {
	case msg := <-received:
		t.Fatalf("unexpected pico message: %+v", msg)
	case <-time.After(150 * time.Millisecond):
	}
}

func (c *PicoChannel) addConnForTest(pc *picoConn) {
	c.connsMu.Lock()
	defer c.connsMu.Unlock()
	if c.connections == nil {
		c.connections = make(map[string]*picoConn)
	}
	if c.sessionConnections == nil {
		c.sessionConnections = make(map[string]map[string]*picoConn)
	}
	if _, exists := c.connections[pc.id]; exists {
		panic(fmt.Sprintf("duplicate conn id in test: %s", pc.id))
	}
	c.connections[pc.id] = pc
	bySession, ok := c.sessionConnections[pc.sessionID]
	if !ok {
		bySession = make(map[string]*picoConn)
		c.sessionConnections[pc.sessionID] = bySession
	}
	bySession[pc.id] = pc
}

func newTestPicoWebSocket(t *testing.T) (*wsutil.Conn, <-chan PicoMessage, func()) {
	t.Helper()

	received := make(chan PicoMessage, 4)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("Upgrade() error = %v", err)
			return
		}
		defer conn.Close()
		for {
			var msg PicoMessage
			if err := conn.ReadJSON(&msg); err != nil {
				return
			}
			received <- msg
		}
	}))

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
	clientConn, err := wsutil.Dial(context.Background(), wsURL, nil, 0)
	if err != nil {
		server.Close()
		t.Fatalf("Dial() error = %v", err)
	}

	cleanup := func() {
		_ = clientConn.Close()
		server.Close()
	}
	return clientConn, received, cleanup
}
