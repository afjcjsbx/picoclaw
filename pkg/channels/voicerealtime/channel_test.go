package voicerealtime

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type fakeExecutor struct {
	mu     sync.Mutex
	calls  []string
	args   []map[string]any
	result *toolshared.ToolResult
	defs   []providers.ToolDefinition
}

func (f *fakeExecutor) RealtimeToolDefinitions(string) []providers.ToolDefinition { return f.defs }

func (f *fakeExecutor) ExecuteRealtimeTool(
	_ context.Context, _, _, _, _ string, name string, args map[string]any,
) *toolshared.ToolResult {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	f.args = append(f.args, args)
	f.mu.Unlock()
	if f.result != nil {
		return f.result
	}
	return toolshared.NewToolResult("tool-ok")
}

func newTestChannel(t *testing.T, upstreamURL string) (*Channel, *fakeExecutor) {
	t.Helper()
	cfg := &config.Config{ModelList: config.SecureModelList{{
		ModelName: "realtime", Model: "openai/gpt-realtime-2.1",
		APIBase: upstreamURL + "/v1", APIKeys: config.SimpleSecureStrings("test-key"),
	}}}
	settings := &config.VoiceRealtimeSettings{ModelName: "realtime"}
	settings.SetToken("test-token")
	ch, err := New(
		cfg,
		&config.Channel{Type: config.ChannelVoiceRealtime, Enabled: true},
		settings,
		bus.NewMessageBus(),
	)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	exec := &fakeExecutor{}
	ch.SetToolExecutor(exec)
	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	t.Cleanup(func() { _ = ch.Stop(context.Background()) })
	return ch, exec
}

func dialClient(t *testing.T, serverURL, token string) *websocket.Conn {
	t.Helper()
	header := http.Header{}
	if token != "" {
		header.Set("Authorization", "Bearer "+token)
	}
	conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(serverURL, "http")+"/voice/ws", header)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("dial voice websocket: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func readMsg(t *testing.T, conn *websocket.Conn) map[string]any {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read client message: %v", err)
	}
	var msg map[string]any
	if err := json.Unmarshal(data, &msg); err != nil {
		t.Fatalf("decode client message: %v", err)
	}
	return msg
}

func waitType(t *testing.T, conn *websocket.Conn, want string) map[string]any {
	t.Helper()
	for {
		if msg := readMsg(t, conn); msg["type"] == want {
			return msg
		}
	}
}

func TestStaticClientAndAuth(t *testing.T) {
	ch, _ := newTestChannel(t, "http://127.0.0.1:1")
	server := httptest.NewServer(ch)
	defer server.Close()

	resp, err := http.Get(server.URL + "/voice/")
	if err != nil {
		t.Fatalf("GET /voice/: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") ||
		resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("GET /voice/ status=%d headers=%v", resp.StatusCode, resp.Header)
	}

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/voice/ws"
	_, unauth, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if unauth != nil && unauth.Body != nil {
		_ = unauth.Body.Close()
	}
	if err == nil || unauth == nil || unauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized dial error=%v resp=%v", err, unauth)
	}
	_, badOrigin, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": {"Bearer test-token"}, "Origin": {"http://evil.example"},
	})
	if badOrigin != nil && badOrigin.Body != nil {
		_ = badOrigin.Body.Close()
	}
	if err == nil || badOrigin == nil || badOrigin.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign origin dial error=%v resp=%v", err, badOrigin)
	}
}

func TestAudioAndTranscriptForwarding(t *testing.T) {
	var mu sync.Mutex
	var sessionUpdate map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" || r.URL.Path != "/v1/realtime" {
			t.Errorf("upstream request = %s auth=%q", r.URL, r.Header.Get("Authorization"))
		}
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade upstream: %v", err)
			return
		}
		defer conn.Close()
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Errorf("read session.update: %v", err)
			return
		}
		var update map[string]any
		if decodeErr := json.Unmarshal(data, &update); decodeErr != nil {
			t.Errorf("decode session.update: %v", decodeErr)
			return
		}
		mu.Lock()
		sessionUpdate = update
		mu.Unlock()
		_ = conn.WriteJSON(
			map[string]any{"type": "session.updated", "session": map[string]any{"model": "gpt-realtime-2.1"}},
		)
		_, data, err = conn.ReadMessage()
		if err != nil {
			t.Errorf("read audio append: %v", err)
			return
		}
		var appendMsg map[string]any
		_ = json.Unmarshal(data, &appendMsg)
		if appendMsg["type"] != "input_audio_buffer.append" || appendMsg["audio"] != "AAAA" {
			t.Errorf("append message = %v", appendMsg)
			return
		}
		_ = conn.WriteJSON(
			map[string]any{
				"type":  "response.output_audio.delta",
				"delta": base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4}),
			},
		)
		_ = conn.WriteJSON(map[string]any{"type": "response.output_audio_transcript.delta", "delta": "hello"})
		_ = conn.WriteJSON(map[string]any{"type": "response.output_audio_transcript.done", "transcript": "hello world"})
		_ = conn.WriteJSON(
			map[string]any{
				"type":     "response.done",
				"response": map[string]any{"status": "completed", "output": []any{}},
			},
		)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer upstream.Close()

	ch, _ := newTestChannel(t, upstream.URL)
	server := httptest.NewServer(ch)
	defer server.Close()
	conn := dialClient(t, server.URL, "test-token")
	if ready := waitType(t, conn, "ready"); ready["model"] != "gpt-realtime-2.1" {
		t.Fatalf("ready = %v", ready)
	}
	mu.Lock()
	update := sessionUpdate
	mu.Unlock()
	session := update["session"].(map[string]any)
	if session["model"] != "gpt-realtime-2.1" || session["output_modalities"].([]any)[0] != "audio" {
		t.Fatalf("session.update = %v", session)
	}
	if err := conn.WriteJSON(map[string]any{"type": "audio", "audio": "AAAA"}); err != nil {
		t.Fatalf("write audio: %v", err)
	}
	var gotAudio, gotDelta, gotDone bool
	for !(gotAudio && gotDelta && gotDone) {
		msg := readMsg(t, conn)
		switch msg["type"] {
		case "audio":
			gotAudio = msg["audio"] == base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4})
		case "transcript":
			if msg["role"] == "assistant" && msg["final"] == false && msg["text"] == "hello" {
				gotDelta = true
			}
			if msg["role"] == "assistant" && msg["final"] == true && msg["text"] == "hello world" {
				gotDone = true
			}
		}
	}
}

func TestToolCallExecution(t *testing.T) {
	var mu sync.Mutex
	var toolOutput string
	var responseRequested bool
	var toolCount int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade upstream: %v", err)
			return
		}
		defer conn.Close()
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Errorf("read session.update: %v", err)
			return
		}
		var update map[string]any
		_ = json.Unmarshal(data, &update)
		if session, ok := update["session"].(map[string]any); ok {
			if tools, ok := session["tools"].([]any); ok {
				mu.Lock()
				toolCount = len(tools)
				mu.Unlock()
			}
		}
		_ = conn.WriteJSON(
			map[string]any{"type": "session.updated", "session": map[string]any{"model": "gpt-realtime-2.1"}},
		)
		_ = conn.WriteJSON(map[string]any{"type": "response.created"})
		_ = conn.WriteJSON(map[string]any{
			"type":      "response.function_call_arguments.done",
			"call_id":   "call_1",
			"name":      "echo",
			"arguments": `{"text":"hi"}`,
		})
		_ = conn.WriteJSON(map[string]any{"type": "response.done", "response": map[string]any{
			"status": "completed",
			"output": []any{
				map[string]any{
					"type":      "function_call",
					"call_id":   "call_1",
					"name":      "echo",
					"arguments": `{"text":"hi"}`,
				},
			},
		}})
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			_ = conn.SetReadDeadline(deadline)
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var msg map[string]any
			_ = json.Unmarshal(data, &msg)
			switch msg["type"] {
			case "conversation.item.create":
				if item, _ := msg["item"].(map[string]any); item != nil && item["type"] == "function_call_output" {
					mu.Lock()
					toolOutput, _ = item["output"].(string)
					mu.Unlock()
				}
			case "response.create":
				mu.Lock()
				responseRequested = true
				mu.Unlock()
				return
			}
		}
	}))
	defer upstream.Close()

	ch, exec := newTestChannel(t, upstream.URL)
	exec.defs = []providers.ToolDefinition{{
		Type: "function",
		Function: providers.ToolFunctionDefinition{
			Name:        "echo",
			Description: "Echo text",
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"text": map[string]any{"type": "string"}},
			},
		},
	}}
	exec.result = toolshared.NewToolResult("echoed: hi")
	server := httptest.NewServer(ch)
	defer server.Close()
	conn := dialClient(t, server.URL, "test-token")
	waitType(t, conn, "ready")

	var gotCall, gotResult bool
	for !(gotCall && gotResult) {
		msg := readMsg(t, conn)
		switch msg["type"] {
		case "tool_call":
			gotCall = msg["name"] == "echo"
		case "tool_result":
			gotResult = msg["output"] == "echoed: hi" && msg["is_error"] != true
		}
	}
	exec.mu.Lock()
	calls, args := append([]string(nil), exec.calls...), append([]map[string]any(nil), exec.args...)
	exec.mu.Unlock()
	if len(calls) != 1 || calls[0] != "echo" || len(args) != 1 || args[0]["text"] != "hi" {
		t.Fatalf("executor calls=%v args=%v", calls, args)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		output, requested, count := toolOutput, responseRequested, toolCount
		mu.Unlock()
		if output != "" && requested {
			if output != "echoed: hi" || count != 1 {
				t.Fatalf("upstream output=%q tools=%d", output, count)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for tool output=%q response.create=%v", output, requested)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
