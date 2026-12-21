package common

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers/protocoltypes"
)

// --- NewHTTPClient tests ---

func TestNewHTTPClient_DefaultTimeout(t *testing.T) {
	client := NewHTTPClient("")
	if client.Timeout != DefaultRequestTimeout {
		t.Errorf("timeout = %v, want %v", client.Timeout, DefaultRequestTimeout)
	}
}

func TestNewHTTPClient_WithProxy(t *testing.T) {
	client := NewHTTPClient("http://127.0.0.1:8080")
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport == nil {
		t.Fatalf("expected http.Transport with proxy, got %T", client.Transport)
	}
	req := &http.Request{URL: &url.URL{Scheme: "https", Host: "api.example.com"}}
	gotProxy, err := transport.Proxy(req)
	if err != nil {
		t.Fatalf("proxy function error: %v", err)
	}
	if gotProxy == nil || gotProxy.String() != "http://127.0.0.1:8080" {
		t.Errorf("proxy = %v, want http://127.0.0.1:8080", gotProxy)
	}
}

func TestNewHTTPClient_NoProxy(t *testing.T) {
	client := NewHTTPClient("")
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport == nil {
		t.Fatalf("expected bounded http.Transport without proxy, got %T", client.Transport)
	}
	if transport.MaxIdleConns != 4 {
		t.Errorf("MaxIdleConns = %d, want 4", transport.MaxIdleConns)
	}
	if transport.MaxIdleConnsPerHost != 2 {
		t.Errorf("MaxIdleConnsPerHost = %d, want 2", transport.MaxIdleConnsPerHost)
	}
	if transport.IdleConnTimeout != 30*time.Second {
		t.Errorf("IdleConnTimeout = %v, want 30s", transport.IdleConnTimeout)
	}
}

func TestNewHTTPClient_InvalidProxy(t *testing.T) {
	// Should not panic, just log and return client without proxy
	client := NewHTTPClient("://bad-url")
	if client == nil {
		t.Fatal("expected non-nil client even with invalid proxy")
	}
}

// --- SerializeMessages tests ---

func TestSerializeMessages_PlainText(t *testing.T) {
	messages := []Message{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "hi", ReasoningContent: "thinking..."},
	}
	result := SerializeMessages(messages)

	data, _ := json.Marshal(result)
	var msgs []map[string]any
	json.Unmarshal(data, &msgs)

	if msgs[0]["content"] != "hello" {
		t.Errorf("expected plain string content, got %v", msgs[0]["content"])
	}
	if msgs[1]["reasoning_content"] != "thinking..." {
		t.Errorf("reasoning_content not preserved, got %v", msgs[1]["reasoning_content"])
	}
}

func TestSerializeMessages_OmitsInternalUsage(t *testing.T) {
	messages := []Message{{
		Role:    "assistant",
		Content: "hi",
		Usage: &UsageInfo{
			PromptTokens:     10,
			CompletionTokens: 5,
			TotalTokens:      15,
		},
	}}
	result := SerializeMessages(messages)

	data, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var msgs []map[string]any
	if err := json.Unmarshal(data, &msgs); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if _, ok := msgs[0]["usage"]; ok {
		t.Fatalf("usage must not be sent to providers: %s", data)
	}
}

func TestSerializeMessages_WithMedia(t *testing.T) {
	messages := []Message{
		{Role: "user", Content: "describe this", Media: []string{"data:image/png;base64,abc123"}},
	}
	result := SerializeMessages(messages)

	data, _ := json.Marshal(result)
	var msgs []map[string]any
	json.Unmarshal(data, &msgs)

	content, ok := msgs[0]["content"].([]any)
	if !ok {
		t.Fatalf("expected array content for media message, got %T", msgs[0]["content"])
	}
	if len(content) != 2 {
		t.Fatalf("expected 2 content parts, got %d", len(content))
	}
}

func TestSerializeMessages_WithAudioMedia(t *testing.T) {
	messages := []Message{
		{Role: "user", Content: "transcribe this", Media: []string{"data:audio/ogg;base64,abc123"}},
	}
	result := SerializeMessages(messages)

	data, _ := json.Marshal(result)
	var msgs []map[string]any
	json.Unmarshal(data, &msgs)

	content, ok := msgs[0]["content"].([]any)
	if !ok {
		t.Fatalf("expected array content for media message, got %T", msgs[0]["content"])
	}
	if len(content) != 2 {
		t.Fatalf("expected 2 content parts, got %d", len(content))
	}

	audioPart, ok := content[1].(map[string]any)
	if !ok {
		t.Fatalf("expected audio content part to be an object, got %T", content[1])
	}
	if audioPart["type"] != "input_audio" {
		t.Fatalf("audio part type = %v, want input_audio", audioPart["type"])
	}

	inputAudio, ok := audioPart["input_audio"].(map[string]any)
	if !ok {
		t.Fatalf("expected input_audio object, got %T", audioPart["input_audio"])
	}
	if inputAudio["format"] != "ogg" {
		t.Fatalf("audio format = %v, want ogg", inputAudio["format"])
	}
	if inputAudio["data"] != "abc123" {
		t.Fatalf("audio data = %v, want abc123", inputAudio["data"])
	}
}

func TestSerializeMessages_MediaWithToolCallID(t *testing.T) {
	messages := []Message{
		{Role: "tool", Content: "result", Media: []string{"data:image/png;base64,xyz"}, ToolCallID: "call_1"},
	}
	result := SerializeMessages(messages)

	data, _ := json.Marshal(result)
	var msgs []map[string]any
	json.Unmarshal(data, &msgs)

	if msgs[0]["tool_call_id"] != "call_1" {
		t.Errorf("tool_call_id not preserved, got %v", msgs[0]["tool_call_id"])
	}
}

func TestSerializeMessages_StripsSystemParts(t *testing.T) {
	messages := []Message{
		{
			Role:    "system",
			Content: "you are helpful",
			SystemParts: []protocoltypes.ContentBlock{
				{Type: "text", Text: "you are helpful"},
			},
		},
	}
	result := SerializeMessages(messages)

	data, _ := json.Marshal(result)
	if strings.Contains(string(data), "system_parts") {
		t.Error("system_parts should not appear in serialized output")
	}
}

func TestSerializeMessages_StripsInternalToolCallExtraContent(t *testing.T) {
	messages := []Message{
		{
			Role: "assistant",
			ToolCalls: []ToolCall{{
				ID:   "call_1",
				Type: "function",
				Function: &FunctionCall{
					Name:             "read_file",
					Arguments:        `{"path":"README.md"}`,
					ThoughtSignature: "sig-1",
				},
				ExtraContent: &ExtraContent{
					Google: &GoogleExtra{
						ThoughtSignature: "sig-1",
					},
					ToolFeedbackExplanation: "Read README.md first.",
				},
			}},
		},
	}

	result := SerializeMessages(messages)

	data, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	payload := string(data)
	// The internal ToolFeedbackExplanation must never leak to the wire.
	if strings.Contains(payload, "tool_feedback_explanation") {
		t.Fatalf("serialized payload should not include internal tool_feedback_explanation: %s", payload)
	}
	// The Google thought signature must be echoed back for Gemini 3.
	if !strings.Contains(payload, `"extra_content":{"google":{"thought_signature":"sig-1"}}`) {
		t.Fatalf("serialized payload should include google thought_signature in extra_content: %s", payload)
	}
}

func TestSerializeMessages_PreservesTopLevelThoughtSignature(t *testing.T) {
	messages := []Message{
		{
			Role: "assistant",
			ToolCalls: []ToolCall{{
				ID:               "call_1",
				Type:             "function",
				ThoughtSignature: "sig-1",
				Function: &FunctionCall{
					Name:      "read_file",
					Arguments: `{"path":"README.md"}`,
				},
			}},
		},
	}

	result := SerializeMessages(messages)

	data, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	payload := string(data)
	if !strings.Contains(payload, `"thought_signature":"sig-1"`) {
		t.Fatalf("serialized payload should preserve top-level thought signature: %s", payload)
	}
}

func TestSerializeMessages_PreservesGoogleExtraThoughtSignature(t *testing.T) {
	messages := []Message{
		{
			Role: "assistant",
			ToolCalls: []ToolCall{{
				ID:   "call_1",
				Type: "function",
				Function: &FunctionCall{
					Name:      "read_file",
					Arguments: `{"path":"README.md"}`,
				},
				ExtraContent: &ExtraContent{
					Google: &GoogleExtra{ThoughtSignature: "sig-1"},
				},
			}},
		},
	}

	result := SerializeMessages(messages)

	data, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	payload := string(data)
	if !strings.Contains(payload, `"extra_content":{"google":{"thought_signature":"sig-1"}}`) {
		t.Fatalf("serialized payload should include google thought signature in extra_content: %s", payload)
	}
}

// --- ParseResponse tests ---

func TestParseResponse_BasicContent(t *testing.T) {
	body := `{"choices":[{"message":{"content":"hello world"},"finish_reason":"stop"}]}`
	out, err := ParseResponse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("ParseResponse() error = %v", err)
	}
	if out.Content != "hello world" {
		t.Errorf("Content = %q, want %q", out.Content, "hello world")
	}
	if out.FinishReason != "stop" {
		t.Errorf("FinishReason = %q, want %q", out.FinishReason, "stop")
	}
}

func TestParseResponse_EmptyChoices(t *testing.T) {
	body := `{"choices":[]}`
	out, err := ParseResponse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("ParseResponse() error = %v", err)
	}
	if out.Content != "" {
		t.Errorf("Content = %q, want empty", out.Content)
	}
	if out.FinishReason != "stop" {
		t.Errorf("FinishReason = %q, want %q", out.FinishReason, "stop")
	}
}

func TestParseResponse_WithToolCalls(t *testing.T) {
	body := `{"choices":[{"message":{"content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"SF\"}"}}]},"finish_reason":"tool_calls"}]}`
	out, err := ParseResponse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("ParseResponse() error = %v", err)
	}
	if len(out.ToolCalls) != 1 {
		t.Fatalf("len(ToolCalls) = %d, want 1", len(out.ToolCalls))
	}
	if out.ToolCalls[0].Name != "get_weather" {
		t.Errorf("ToolCalls[0].Name = %q, want %q", out.ToolCalls[0].Name, "get_weather")
	}
	if out.ToolCalls[0].Arguments["city"] != "SF" {
		t.Errorf("ToolCalls[0].Arguments[city] = %v, want SF", out.ToolCalls[0].Arguments["city"])
	}
}

func TestParseResponse_WithUsage(t *testing.T) {
	body := `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`
	out, err := ParseResponse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("ParseResponse() error = %v", err)
	}
	if out.Usage == nil {
		t.Fatal("Usage is nil")
	}
	if out.Usage.PromptTokens != 10 {
		t.Errorf("PromptTokens = %d, want 10", out.Usage.PromptTokens)
	}
}

func TestParseResponse_WithCachedTokens(t *testing.T) {
	body := `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105,"prompt_tokens_details":{"cached_tokens":80,"cache_write_tokens":15}}}`
	out, err := ParseResponse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("ParseResponse() error = %v", err)
	}
	if u := out.Usage; u.PromptTokens != 100 || u.CacheReadTokens != 80 || u.CacheCreationTokens != 15 {
		t.Errorf("Usage = %+v, want PromptTokens=100 CacheReadTokens=80 CacheCreationTokens=15", u)
	}
}

func TestParseResponse_WithReasoningContent(t *testing.T) {
	body := `{"choices":[{"message":{"content":"2","reasoning_content":"Let me think... 1+1=2"},"finish_reason":"stop"}]}`
	out, err := ParseResponse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("ParseResponse() error = %v", err)
	}
	if out.ReasoningContent != "Let me think... 1+1=2" {
		t.Errorf("ReasoningContent = %q, want %q", out.ReasoningContent, "Let me think... 1+1=2")
	}
}

func TestParseResponse_WithToolFeedbackExplanationExtraContent(t *testing.T) {
	body := `{"choices":[{"message":{"content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"test_tool","arguments":"{}"},"extra_content":{"tool_feedback_explanation":"Check the current config before editing."}}]},"finish_reason":"tool_calls"}]}`
	out, err := ParseResponse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("ParseResponse() error = %v", err)
	}
	if len(out.ToolCalls) != 1 {
		t.Fatalf("len(ToolCalls) = %d, want 1", len(out.ToolCalls))
	}
	if out.ToolCalls[0].ExtraContent == nil {
		t.Fatal("ExtraContent is nil")
	}
	if out.ToolCalls[0].ExtraContent.ToolFeedbackExplanation != "Check the current config before editing." {
		t.Fatalf(
			"ToolFeedbackExplanation = %q, want %q",
			out.ToolCalls[0].ExtraContent.ToolFeedbackExplanation,
			"Check the current config before editing.",
		)
	}
}

func TestParseResponse_InvalidJSON(t *testing.T) {
	_, err := ParseResponse(strings.NewReader("not json"))
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

// --- DecodeToolCallArguments tests ---

func TestDecodeToolCallArguments_ObjectJSON(t *testing.T) {
	raw := json.RawMessage(`{"city":"Seattle","units":"metric"}`)
	args := DecodeToolCallArguments(raw, "test")
	if args["city"] != "Seattle" {
		t.Errorf("city = %v, want Seattle", args["city"])
	}
	if args["units"] != "metric" {
		t.Errorf("units = %v, want metric", args["units"])
	}
}

func TestDecodeToolCallArguments_ObjectJSON_NewlineEscape(t *testing.T) {
	raw := json.RawMessage(`{"content":"line1\nline2"}`)
	args := DecodeToolCallArguments(raw, "write_file")
	if args["content"] != "line1\nline2" {
		t.Errorf("content = %q, want newline-expanded string", args["content"])
	}
}

func TestDecodeToolCallArguments_ObjectJSON_LiteralBackslashN(t *testing.T) {
	raw := json.RawMessage(`{"content":"line1\\nline2"}`)
	args := DecodeToolCallArguments(raw, "write_file")
	if args["content"] != `line1\nline2` {
		t.Errorf("content = %q, want literal backslash-n", args["content"])
	}
}

func TestDecodeToolCallArguments_StringJSON(t *testing.T) {
	raw := json.RawMessage(`"{\"city\":\"SF\"}"`)
	args := DecodeToolCallArguments(raw, "test")
	if args["city"] != "SF" {
		t.Errorf("city = %v, want SF", args["city"])
	}
}

func TestDecodeToolCallArguments_StringJSON_NewlineEscape(t *testing.T) {
	raw := json.RawMessage(`"{\"content\":\"line1\\nline2\"}"`)
	args := DecodeToolCallArguments(raw, "write_file")
	if args["content"] != "line1\nline2" {
		t.Errorf("content = %q, want newline-expanded string", args["content"])
	}
}

func TestDecodeToolCallArguments_StringJSON_LiteralBackslashN(t *testing.T) {
	raw := json.RawMessage(`"{\"content\":\"line1\\\\nline2\"}"`)
	args := DecodeToolCallArguments(raw, "write_file")
	if args["content"] != `line1\nline2` {
		t.Errorf("content = %q, want literal backslash-n", args["content"])
	}
}

func TestDecodeToolCallArguments_EmptyInput(t *testing.T) {
	args := DecodeToolCallArguments(nil, "test")
	if len(args) != 0 {
		t.Errorf("expected empty map, got %v", args)
	}
}

func TestDecodeToolCallArguments_NullInput(t *testing.T) {
	args := DecodeToolCallArguments(json.RawMessage(`null`), "test")
	if len(args) != 0 {
		t.Errorf("expected empty map, got %v", args)
	}
}

func TestDecodeToolCallArguments_InvalidJSON(t *testing.T) {
	args := DecodeToolCallArguments(json.RawMessage(`not-json`), "test")
	if _, ok := args["raw"]; !ok {
		t.Error("expected 'raw' fallback key for invalid JSON")
	}
}

func TestDecodeToolCallArguments_EmptyStringJSON(t *testing.T) {
	args := DecodeToolCallArguments(json.RawMessage(`"  "`), "test")
	if len(args) != 0 {
		t.Errorf("expected empty map for whitespace string, got %v", args)
	}
}

// --- HandleErrorResponse tests ---

func TestHandleErrorResponse_JSONError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"bad request"}`))
	}))
	defer server.Close()

	resp, err := http.Get(server.URL)
	if err != nil {
		t.Fatalf("http.Get() error = %v", err)
	}
	defer resp.Body.Close()
	err = HandleErrorResponse(resp, server.URL)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "400") {
		t.Errorf("error should contain status code, got %v", err)
	}
	if strings.Contains(err.Error(), "HTML") {
		t.Errorf("should not mention HTML for JSON error, got %v", err)
	}
}

func TestHandleErrorResponse_KeepsLongJSONReason(t *testing.T) {
	reason := "google/gemini-2.5-flash-lite is temporarily rate-limited upstream, please retry shortly"
	body := `{"error":{"message":"Provider returned error","code":429,"metadata":{"raw":"` +
		strings.Repeat("x", 400) + reason + `"}}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(body))
	}))
	defer server.Close()

	resp, err := http.Get(server.URL)
	if err != nil {
		t.Fatalf("http.Get() error = %v", err)
	}
	defer resp.Body.Close()
	err = HandleErrorResponse(resp, server.URL)
	if err == nil || !strings.Contains(err.Error(), reason) {
		t.Fatalf("upstream reason lost from error: %v", err)
	}
}

func TestHandleErrorResponse_HTMLError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte("<!DOCTYPE html><html><body>bad gateway</body></html>"))
	}))
	defer server.Close()

	resp, err := http.Get(server.URL)
	if err != nil {
		t.Fatalf("http.Get() error = %v", err)
	}
	defer resp.Body.Close()
	err = HandleErrorResponse(resp, server.URL)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "HTML instead of JSON") {
		t.Errorf("expected HTML error message, got %v", err)
	}
}

// --- ReadAndParseResponse tests ---

func TestReadAndParseResponse_ValidJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()

	resp, err := http.Get(server.URL)
	if err != nil {
		t.Fatalf("http.Get() error = %v", err)
	}
	defer resp.Body.Close()
	out, err := ReadAndParseResponse(resp, server.URL)
	if err != nil {
		t.Fatalf("ReadAndParseResponse() error = %v", err)
	}
	if out.Content != "ok" {
		t.Errorf("Content = %q, want %q", out.Content, "ok")
	}
}

func TestReadAndParseResponse_HTMLResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<!DOCTYPE html><html><body>login page</body></html>"))
	}))
	defer server.Close()

	resp, err := http.Get(server.URL)
	if err != nil {
		t.Fatalf("http.Get() error = %v", err)
	}
	defer resp.Body.Close()
	_, err = ReadAndParseResponse(resp, server.URL)
	if err == nil {
		t.Fatal("expected error for HTML response")
	}
	if !strings.Contains(err.Error(), "HTML instead of JSON") {
		t.Errorf("expected HTML error, got %v", err)
	}
}

// --- LooksLikeHTML tests ---

func TestLooksLikeHTML_ContentTypeHTML(t *testing.T) {
	if !LooksLikeHTML(nil, "text/html; charset=utf-8") {
		t.Error("expected true for text/html content type")
	}
}

func TestLooksLikeHTML_ContentTypeXHTML(t *testing.T) {
	if !LooksLikeHTML(nil, "application/xhtml+xml") {
		t.Error("expected true for xhtml content type")
	}
}

func TestLooksLikeHTML_BodyPrefix(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"doctype", "<!DOCTYPE html><html>"},
		{"html tag", "<html><body>"},
		{"head tag", "<head><title>"},
		{"body tag", "<body>content"},
		{"whitespace before", "  \n\t<!DOCTYPE html>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !LooksLikeHTML([]byte(tt.body), "application/json") {
				t.Errorf("expected true for body %q", tt.body)
			}
		})
	}
}

func TestLooksLikeHTML_NotHTML(t *testing.T) {
	if LooksLikeHTML([]byte(`{"error":"bad"}`), "application/json") {
		t.Error("expected false for JSON body")
	}
}

// --- ResponsePreview tests ---

func TestResponsePreview_Short(t *testing.T) {
	got := ResponsePreview([]byte("hello"), 128)
	if got != "hello" {
		t.Errorf("got %q, want %q", got, "hello")
	}
}

func TestResponsePreview_Truncated(t *testing.T) {
	body := strings.Repeat("a", 200)
	got := ResponsePreview([]byte(body), 128)
	if len(got) != 131 { // 128 + "..."
		t.Errorf("len = %d, want 131", len(got))
	}
	if !strings.HasSuffix(got, "...") {
		t.Error("expected ... suffix")
	}
}

func TestResponsePreview_Empty(t *testing.T) {
	got := ResponsePreview([]byte(""), 128)
	if got != "<empty>" {
		t.Errorf("got %q, want %q", got, "<empty>")
	}
}

func TestResponsePreview_Whitespace(t *testing.T) {
	got := ResponsePreview([]byte("  \n\t  "), 128)
	if got != "<empty>" {
		t.Errorf("got %q, want %q for whitespace-only body", got, "<empty>")
	}
}

// --- AsInt tests ---

func TestAsInt(t *testing.T) {
	tests := []struct {
		name string
		val  any
		want int
		ok   bool
	}{
		{"int", 42, 42, true},
		{"int64", int64(99), 99, true},
		{"float64", float64(512), 512, true},
		{"float32", float32(256), 256, true},
		{"string", "nope", 0, false},
		{"nil", nil, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := AsInt(tt.val)
			if ok != tt.ok || got != tt.want {
				t.Errorf("AsInt(%v) = (%d, %v), want (%d, %v)", tt.val, got, ok, tt.want, tt.ok)
			}
		})
	}
}

// --- AsFloat tests ---

func TestAsFloat(t *testing.T) {
	tests := []struct {
		name string
		val  any
		want float64
		ok   bool
	}{
		{"float64", float64(0.7), 0.7, true},
		{"float32", float32(0.5), float64(float32(0.5)), true},
		{"int", 1, 1.0, true},
		{"int64", int64(100), 100.0, true},
		{"string", "nope", 0, false},
		{"nil", nil, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := AsFloat(tt.val)
			if ok != tt.ok || got != tt.want {
				t.Errorf("AsFloat(%v) = (%f, %v), want (%f, %v)", tt.val, got, ok, tt.want, tt.ok)
			}
		})
	}
}

// --- ParseDataAudioURL tests ---

func TestParseDataAudioURL(t *testing.T) {
	tests := []struct {
		name       string
		mediaURL   string
		wantFormat string
		wantData   string
		wantOK     bool
	}{
		{"valid mp3", "data:audio/mp3;base64,SGVsbG8=", "mp3", "SGVsbG8=", true},
		{"valid wav", "data:audio/wav;base64,AAAA", "wav", "AAAA", true},
		{"not audio", "data:image/png;base64,abc", "", "", false},
		{"no comma", "data:audio/mp3;base64", "", "", false},
		{"empty data", "data:audio/mp3;base64,", "", "", false},
		{"empty string", "", "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			format, data, ok := ParseDataAudioURL(tt.mediaURL)
			if ok != tt.wantOK || format != tt.wantFormat || data != tt.wantData {
				t.Errorf(
					"ParseDataAudioURL(%q) = (%q, %q, %v), want (%q, %q, %v)",
					tt.mediaURL, format, data, ok,
					tt.wantFormat, tt.wantData, tt.wantOK,
				)
			}
		})
	}
}

// --- WrapHTMLResponseError tests ---

func TestWrapHTMLResponseError(t *testing.T) {
	err := WrapHTMLResponseError(502, []byte("<html>bad</html>"), "text/html", "https://api.example.com")
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "502") {
		t.Errorf("expected status code in error, got %v", msg)
	}
	if !strings.Contains(msg, "https://api.example.com") {
		t.Errorf("expected api base in error, got %v", msg)
	}
	if !strings.Contains(msg, "HTML instead of JSON") {
		t.Errorf("expected HTML mention in error, got %v", msg)
	}
}

// --- HandleErrorResponse with read failure ---

func TestHandleErrorResponse_EmptyBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		// empty body
	}))
	defer server.Close()

	resp, err := http.Get(server.URL)
	if err != nil {
		t.Fatalf("http.Get() error = %v", err)
	}
	defer resp.Body.Close()
	err = HandleErrorResponse(resp, server.URL)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("expected status code, got %v", err)
	}
}

// --- ReadAndParseResponse with invalid JSON ---

func TestReadAndParseResponse_InvalidJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("not valid json"))
	}))
	defer server.Close()

	resp, err := http.Get(server.URL)
	if err != nil {
		t.Fatalf("http.Get() error = %v", err)
	}
	defer resp.Body.Close()
	_, err = ReadAndParseResponse(resp, server.URL)
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

// --- ParseResponse with thought_signature (Google/Gemini) ---

func TestParseResponse_WithThoughtSignature(t *testing.T) {
	body := `{"choices":[{"message":{"content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"test_tool","arguments":"{}"},"extra_content":{"google":{"thought_signature":"sig123"}}}]},"finish_reason":"tool_calls"}]}`
	out, err := ParseResponse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("ParseResponse() error = %v", err)
	}
	if len(out.ToolCalls) != 1 {
		t.Fatalf("len(ToolCalls) = %d, want 1", len(out.ToolCalls))
	}
	if out.ToolCalls[0].ThoughtSignature != "sig123" {
		t.Errorf("ThoughtSignature = %q, want %q", out.ToolCalls[0].ThoughtSignature, "sig123")
	}
	if out.ToolCalls[0].ExtraContent == nil || out.ToolCalls[0].ExtraContent.Google == nil {
		t.Fatal("ExtraContent.Google is nil")
	}
	if out.ToolCalls[0].ExtraContent.Google.ThoughtSignature != "sig123" {
		t.Errorf("ExtraContent.Google.ThoughtSignature = %q, want %q",
			out.ToolCalls[0].ExtraContent.Google.ThoughtSignature, "sig123")
	}
}

func TestParseResponse_WithFunctionThoughtSignature(t *testing.T) {
	body := `{"choices":[{"message":{"content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"test_tool","arguments":"{}","thought_signature":"sig456"}}]},"finish_reason":"tool_calls"}]}`
	out, err := ParseResponse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("ParseResponse() error = %v", err)
	}
	if len(out.ToolCalls) != 1 {
		t.Fatalf("len(ToolCalls) = %d, want 1", len(out.ToolCalls))
	}
	if out.ToolCalls[0].ThoughtSignature != "sig456" {
		t.Fatalf("ThoughtSignature = %q, want %q", out.ToolCalls[0].ThoughtSignature, "sig456")
	}
	if out.ToolCalls[0].ExtraContent == nil || out.ToolCalls[0].ExtraContent.Google == nil {
		t.Fatal("ExtraContent.Google is nil")
	}
	if out.ToolCalls[0].ExtraContent.Google.ThoughtSignature != "sig456" {
		t.Fatalf(
			"ExtraContent.Google.ThoughtSignature = %q, want %q",
			out.ToolCalls[0].ExtraContent.Google.ThoughtSignature,
			"sig456",
		)
	}
}

// --- NewStreamingJSONReader tests ---

func TestNewStreamingJSONReader_RoundTrip(t *testing.T) {
	payload := map[string]any{
		"model":    "test-model",
		"messages": []any{map[string]any{"role": "user", "content": strings.Repeat("z", 64*1024)}},
		"n":        float64(3),
	}

	data, err := io.ReadAll(NewStreamingJSONReader(payload))
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}

	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("produced invalid JSON: %v", err)
	}
	if got["model"] != "test-model" {
		t.Fatalf("model = %v, want test-model", got["model"])
	}
	if got["n"] != float64(3) {
		t.Fatalf("n = %v, want 3", got["n"])
	}
}

func TestNewStreamingJSONReader_EncodeErrorReachesReader(t *testing.T) {
	_, err := io.ReadAll(NewStreamingJSONReader(map[string]any{"bad": make(chan int)}))
	if err == nil {
		t.Fatal("expected an encoding error from the reader")
	}
	if !strings.Contains(err.Error(), "serializing request body") {
		t.Errorf("error %q lacks the serializing request body context", err)
	}
	var unsupported *json.UnsupportedTypeError
	if !errors.As(err, &unsupported) {
		t.Errorf("error %q does not wrap *json.UnsupportedTypeError", err)
	}
}

func TestNewStreamingJSONReader_EncodeErrorFailsRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	req, err := NewJSONRequest(context.Background(), http.MethodPost, server.URL, map[string]any{"bad": make(chan int)})
	if err != nil {
		t.Fatalf("NewJSONRequest: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatal("expected Do to fail on an unencodable body")
	}
	if !strings.Contains(err.Error(), "serializing request body") {
		t.Errorf("Do error %q lacks the serializing request body context", err)
	}
}

func TestNewStreamingJSONReader_HTTPBody(t *testing.T) {
	var received map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("server read: %v", err)
		}
		if err := json.Unmarshal(body, &received); err != nil {
			t.Errorf("server got invalid JSON: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	payload := map[string]any{"hello": "world"}
	req, err := http.NewRequest(http.MethodPost, server.URL, NewStreamingJSONReader(payload))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	resp.Body.Close()

	if received["hello"] != "world" {
		t.Fatalf("server received %v, want map[hello:world]", received)
	}
}

// --- NewJSONRequest tests ---

func TestNewJSONRequest_GetBodyReplaysBody(t *testing.T) {
	payload := map[string]any{"model": "m", "text": strings.Repeat("a", 4096)}

	req, err := NewJSONRequest(context.Background(), http.MethodPost, "http://example.invalid", payload)
	if err != nil {
		t.Fatalf("NewJSONRequest: %v", err)
	}
	if req.GetBody == nil {
		t.Fatal("GetBody is nil; transport could not replay the body")
	}

	first, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	replay, err := req.GetBody()
	if err != nil {
		t.Fatalf("GetBody: %v", err)
	}
	second, err := io.ReadAll(replay)
	if err != nil {
		t.Fatalf("read replayed body: %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Fatalf("replayed body differs from the original")
	}
}

func TestNewJSONRequest_BuildFailureDoesNotLeakEncoder(t *testing.T) {
	baseline := runtime.NumGoroutine()

	// An unparsable URL makes http.NewRequestWithContext fail after the encoder
	// goroutine has already been started.
	if _, err := NewJSONRequest(
		context.Background(),
		http.MethodPost,
		"http://[::1",
		map[string]any{"a": 1},
	); err == nil {
		t.Fatal("expected an error for an invalid URL")
	}

	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > baseline {
		if time.Now().After(deadline) {
			t.Fatalf("encoder goroutine still running after request build failed: %d goroutines, baseline %d",
				runtime.NumGoroutine(), baseline)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestNewJSONRequest_FollowsTemporaryRedirect(t *testing.T) {
	var received map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/old", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/new", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/new", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &received); err != nil {
			t.Errorf("redirect target got invalid JSON %q: %v", body, err)
		}
		w.WriteHeader(http.StatusOK)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	req, err := NewJSONRequest(
		context.Background(),
		http.MethodPost,
		server.URL+"/old",
		map[string]any{"hello": "world"},
	)
	if err != nil {
		t.Fatalf("NewJSONRequest: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (307 was not followed)", resp.StatusCode)
	}
	if received["hello"] != "world" {
		t.Fatalf("redirect target received %v, want map[hello:world]", received)
	}
}

func TestSetOpenRouterAttribution(t *testing.T) {
	cases := map[string]bool{
		"https://openrouter.ai/api/v1/chat/completions": true,
		"https://OpenRouter.ai/api/v1/images":           true,
		"https://api.openai.com/v1/chat/completions":    false,
		"http://localhost:8080/openrouter.ai":           false,
	}
	for rawURL, want := range cases {
		req, err := http.NewRequest(http.MethodPost, rawURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		SetOpenRouterAttribution(req)
		if got := req.Header.Get("X-Openrouter-Title") == "PicoClaw" &&
			req.Header.Get("Http-Referer") != ""; got != want {
			t.Errorf("%s: attribution set = %v, want %v", rawURL, got, want)
		}
	}
}

// --- Gemini thought_signature wire serialization tests ---

// Gemini 3 rejects requests where the thought_signature is only sent under
// function.thought_signature; it must be echoed back inside
// extra_content.google.thought_signature.
func TestSerializeMessages_ToolCallEmitsExtraContentGoogleThoughtSignature(t *testing.T) {
	messages := []Message{
		{
			Role: "assistant",
			ToolCalls: []ToolCall{
				{
					ID:   "call_1",
					Type: "function",
					Function: &FunctionCall{
						Name:             "get_weather",
						Arguments:        `{"city":"Caracas"}`,
						ThoughtSignature: "sig-abc",
					},
					ExtraContent:     &ExtraContent{Google: &GoogleExtra{ThoughtSignature: "sig-abc"}},
					ThoughtSignature: "sig-abc",
				},
			},
		},
	}

	data, err := json.Marshal(SerializeMessages(messages))
	if err != nil {
		t.Fatalf("marshal error = %v", err)
	}
	got := string(data)

	if !strings.Contains(got, `"extra_content":{"google":{"thought_signature":"sig-abc"}}`) {
		t.Fatalf("expected extra_content.google.thought_signature in wire payload, got %s", got)
	}
}

// The signature must be echoed even when only the internal ThoughtSignature
// field is populated (e.g. after a streaming round that never built
// ExtraContent explicitly).
func TestSerializeMessages_ToolCallSignatureFromTopLevelField(t *testing.T) {
	messages := []Message{
		{
			Role: "assistant",
			ToolCalls: []ToolCall{
				{
					ID:               "call_2",
					Type:             "function",
					Name:             "search",
					Arguments:        map[string]any{"q": "go"},
					ThoughtSignature: "sig-top",
				},
			},
		},
	}

	data, err := json.Marshal(SerializeMessages(messages))
	if err != nil {
		t.Fatalf("marshal error = %v", err)
	}
	got := string(data)

	if !strings.Contains(got, `"extra_content":{"google":{"thought_signature":"sig-top"}}`) {
		t.Fatalf("expected extra_content.google.thought_signature from top-level field, got %s", got)
	}
}

// A tool call with no signature must not emit an empty extra_content block.
func TestSerializeMessages_ToolCallWithoutSignatureOmitsExtraContent(t *testing.T) {
	messages := []Message{
		{
			Role: "assistant",
			ToolCalls: []ToolCall{
				{
					ID:        "call_3",
					Type:      "function",
					Name:      "ping",
					Arguments: map[string]any{},
				},
			},
		},
	}

	data, err := json.Marshal(SerializeMessages(messages))
	if err != nil {
		t.Fatalf("marshal error = %v", err)
	}
	if strings.Contains(string(data), "extra_content") {
		t.Fatalf("did not expect extra_content for signature-less tool call, got %s", string(data))
	}
}

// When a tool call has no captured signature (e.g. the turn started on another
// provider and later fell back to Gemini), the serializer must inject the
// documented sentinel inside extra_content.google.thought_signature so Gemini 3
// accepts the request instead of returning HTTP 400.
func TestSerializeMessagesWithOptions_GeminiFallbackInjectsSentinel(t *testing.T) {
	messages := []Message{
		{
			Role: "assistant",
			ToolCalls: []ToolCall{
				{
					ID:        "call_9",
					Type:      "function",
					Name:      "get_weather",
					Arguments: map[string]any{"city": "Caracas"},
				},
			},
		},
	}

	data, err := json.Marshal(SerializeMessagesWithOptions(
		messages,
		SerializeOptions{GeminiThoughtSignatureFallback: true},
	))
	if err != nil {
		t.Fatalf("marshal error = %v", err)
	}
	got := string(data)

	want := `"extra_content":{"google":{"thought_signature":"` + GeminiThoughtSignatureSentinel + `"}}`
	if !strings.Contains(got, want) {
		t.Fatalf("expected sentinel extra_content %s in wire payload, got %s", want, got)
	}
}

// A real captured signature must never be replaced by the sentinel.
func TestSerializeMessagesWithOptions_GeminiFallbackKeepsRealSignature(t *testing.T) {
	messages := []Message{
		{
			Role: "assistant",
			ToolCalls: []ToolCall{
				{
					ID:   "call_10",
					Type: "function",
					Function: &FunctionCall{
						Name:             "get_weather",
						Arguments:        `{"city":"Caracas"}`,
						ThoughtSignature: "real-sig",
					},
				},
			},
		},
	}

	data, err := json.Marshal(SerializeMessagesWithOptions(
		messages,
		SerializeOptions{GeminiThoughtSignatureFallback: true},
	))
	if err != nil {
		t.Fatalf("marshal error = %v", err)
	}
	got := string(data)

	if !strings.Contains(got, `"thought_signature":"real-sig"`) {
		t.Fatalf("expected real signature preserved, got %s", got)
	}
	if strings.Contains(got, GeminiThoughtSignatureSentinel) {
		t.Fatalf("sentinel must not override a real signature, got %s", got)
	}
}

// Without the option the legacy behavior is preserved: no signature, no
// extra_content block.
func TestSerializeMessagesWithOptions_NoGeminiFallbackOmitsExtraContent(t *testing.T) {
	messages := []Message{
		{
			Role: "assistant",
			ToolCalls: []ToolCall{
				{
					ID:        "call_11",
					Type:      "function",
					Name:      "ping",
					Arguments: map[string]any{},
				},
			},
		},
	}

	data, err := json.Marshal(SerializeMessagesWithOptions(messages, SerializeOptions{}))
	if err != nil {
		t.Fatalf("marshal error = %v", err)
	}
	if strings.Contains(string(data), "extra_content") {
		t.Fatalf("did not expect extra_content without Gemini fallback, got %s", string(data))
	}
}

func TestWireUsageInfoReadsReasoningTokens(t *testing.T) {
	var u WireUsage
	body := `{"prompt_tokens":10,"completion_tokens":30,"total_tokens":40,` +
		`"completion_tokens_details":{"reasoning_tokens":12}}`
	if err := json.Unmarshal([]byte(body), &u); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	info := u.Info()
	if info.CompletionTokens != 30 || info.ReasoningTokens != 12 {
		t.Fatalf("Info() = %+v, want 30 completion tokens including 12 reasoning", info)
	}
}
