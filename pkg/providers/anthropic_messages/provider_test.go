// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package anthropicmessages

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/providers/protocoltypes"
)

func TestBuildRequestBody_OmitsTemperatureForTemperatureDeprecatedModels(t *testing.T) {
	for _, model := range []string{
		"claude-sonnet-5-5",
		"claude-sonnet-5.5",
		"claude-haiku-5-5",
		"claude-opus-5",
	} {
		t.Run(model, func(t *testing.T) {
			body, err := buildRequestBody(
				[]Message{{Role: "user", Content: "hello"}},
				nil,
				model,
				map[string]any{"max_tokens": 1024, "temperature": 0.7},
			)
			if err != nil {
				t.Fatalf("buildRequestBody() error = %v", err)
			}
			if _, ok := body["temperature"]; ok {
				t.Fatalf("temperature must be omitted for %s", model)
			}
		})
	}
}

func TestBuildRequestBody_KeepsTemperatureForSupportedModel(t *testing.T) {
	body, err := buildRequestBody(
		[]Message{{Role: "user", Content: "hello"}},
		nil,
		"claude-sonnet-4-6",
		map[string]any{"max_tokens": 1024, "temperature": 0.7},
	)
	if err != nil {
		t.Fatalf("buildRequestBody() error = %v", err)
	}
	if got := body["temperature"]; got != 0.7 {
		t.Fatalf("temperature = %v, want 0.7", got)
	}
}

func TestBuildRequestBody_AutomaticPromptCaching(t *testing.T) {
	tests := []struct {
		model string
		want  bool
	}{
		{model: "claude-sonnet-5-5", want: true},
		{model: "claude-opus-4-6", want: true},
		{model: "anthropic/claude-haiku-4-5", want: true},
		{model: "test-model", want: false},
		{model: "qwen3-coder-plus", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			body, err := buildRequestBody(
				[]Message{{Role: "user", Content: "hello"}},
				nil,
				tt.model,
				map[string]any{"max_tokens": 1024},
			)
			if err != nil {
				t.Fatalf("buildRequestBody() error = %v", err)
			}
			cache, ok := body["cache_control"]
			if ok != tt.want {
				t.Fatalf("cache_control present = %v, want %v", ok, tt.want)
			}
			if tt.want && !reflect.DeepEqual(cache, map[string]any{"type": "ephemeral"}) {
				t.Fatalf("cache_control = %#v, want ephemeral", cache)
			}
		})
	}
}

func TestBuildRequestBody(t *testing.T) {
	tests := []struct {
		name     string
		messages []Message
		tools    []ToolDefinition
		model    string
		options  map[string]any
		want     map[string]any
		wantErr  bool
	}{
		{
			name: "basic user message",
			messages: []Message{
				{Role: "user", Content: "Hello, world!"},
			},
			model: "test-model",
			options: map[string]any{
				"max_tokens": 8192,
			},
			want: map[string]any{
				"model":      "test-model",
				"max_tokens": int64(8192),
				"messages": []any{
					map[string]any{
						"role":    "user",
						"content": "Hello, world!",
					},
				},
			},
		},
		{
			name: "user and assistant messages",
			messages: []Message{
				{Role: "user", Content: "What is 2+2?"},
				{Role: "assistant", Content: "4"},
			},
			model: "test-model",
			options: map[string]any{
				"max_tokens": 8192,
			},
			want: map[string]any{
				"model":      "test-model",
				"max_tokens": int64(8192),
				"messages": []any{
					map[string]any{
						"role":    "user",
						"content": "What is 2+2?",
					},
					map[string]any{
						"role": "assistant",
						"content": []any{
							map[string]any{
								"type": "text",
								"text": "4",
							},
						},
					},
				},
			},
		},
		{
			name: "with system message",
			messages: []Message{
				{Role: "system", Content: "You are a helpful assistant."},
				{Role: "user", Content: "Hello"},
			},
			model: "test-model",
			options: map[string]any{
				"max_tokens": 8192,
			},
			want: map[string]any{
				"model":      "test-model",
				"max_tokens": int64(8192),
				"system":     "You are a helpful assistant.",
				"messages": []any{
					map[string]any{
						"role":    "user",
						"content": "Hello",
					},
				},
			},
		},
		{
			name: "with custom max_tokens and temperature",
			messages: []Message{
				{Role: "user", Content: "Test"},
			},
			model: "test-model",
			options: map[string]any{
				"max_tokens":  2048,
				"temperature": 0.5,
			},
			want: map[string]any{
				"model":       "test-model",
				"max_tokens":  int64(2048),
				"temperature": 0.5,
				"messages": []any{
					map[string]any{
						"role":    "user",
						"content": "Test",
					},
				},
			},
		},
		{
			name: "missing max_tokens returns error",
			messages: []Message{
				{Role: "user", Content: "Test"},
			},
			model:   "test-model",
			options: map[string]any{},
			want:    nil,
			wantErr: true,
		},
		{
			name: "with tools",
			messages: []Message{
				{Role: "user", Content: "What's the weather?"},
			},
			tools: []ToolDefinition{
				{
					Function: ToolFunctionDefinition{
						Name:        "get_weather",
						Description: "Get current weather",
						Parameters: map[string]any{
							"type": "object",
							"properties": map[string]any{
								"location": map[string]any{
									"type":        "string",
									"description": "City name",
								},
							},
						},
					},
				},
			},
			model: "test-model",
			options: map[string]any{
				"max_tokens": 8192,
			},
			want: map[string]any{
				"model":      "test-model",
				"max_tokens": int64(8192),
				"messages": []any{
					map[string]any{
						"role":    "user",
						"content": "What's the weather?",
					},
				},
				"tools": []any{
					map[string]any{
						"name":        "get_weather",
						"description": "Get current weather",
						"input_schema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"location": map[string]any{
									"type":        "string",
									"description": "City name",
								},
							},
						},
					},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := buildRequestBody(tt.messages, tt.tools, tt.model, tt.options)
			if (err != nil) != tt.wantErr {
				t.Errorf("buildRequestBody() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				gotJSON, _ := json.MarshalIndent(got, "", "  ")
				wantJSON, _ := json.MarshalIndent(tt.want, "", "  ")
				t.Errorf("buildRequestBody() mismatch:\ngot:\n%s\nwant:\n%s", gotJSON, wantJSON)
			}
		})
	}
}

func TestParseResponseBody_CacheUsage(t *testing.T) {
	body := []byte(`{
		"id": "msg-cache",
		"type": "message",
		"role": "assistant",
		"content": [{"type": "text", "text": "cached"}],
		"stop_reason": "end_turn",
		"model": "claude-sonnet-5-5",
		"usage": {
			"input_tokens": 10,
			"output_tokens": 5,
			"cache_read_input_tokens": 80,
			"cache_creation_input_tokens": 20
		}
	}`)

	got, err := parseResponseBody(body)
	if err != nil {
		t.Fatalf("parseResponseBody() error = %v", err)
	}
	if got.Usage == nil {
		t.Fatal("Usage = nil, want non-nil")
	}
	if got.Usage.PromptTokens != 110 || got.Usage.TotalTokens != 115 {
		t.Fatalf("PromptTokens/TotalTokens = %d/%d, want 110/115",
			got.Usage.PromptTokens, got.Usage.TotalTokens)
	}
	if got.Usage.CacheReadTokens != 80 || got.Usage.CacheCreationTokens != 20 {
		t.Fatalf("cache read/creation = %d/%d, want 80/20",
			got.Usage.CacheReadTokens, got.Usage.CacheCreationTokens)
	}
}

func TestParseResponseBody(t *testing.T) {
	tests := []struct {
		name    string
		body    []byte
		want    *LLMResponse
		wantErr bool
	}{
		{
			name: "basic text response",
			body: []byte(`{
				"id": "msg-123",
				"type": "message",
				"role": "assistant",
				"content": [
					{"type": "text", "text": "Hello, how can I help?"}
				],
				"stop_reason": "end_turn",
				"model": "test-model",
				"usage": {
					"input_tokens": 10,
					"output_tokens": 5
				}
			}`),
			want: &LLMResponse{
				Content:      "Hello, how can I help?",
				ToolCalls:    []ToolCall{},
				FinishReason: "stop",
				Usage: &UsageInfo{
					PromptTokens:     10,
					CompletionTokens: 5,
					TotalTokens:      15,
				},
				Reasoning:        "",
				ReasoningDetails: nil,
			},
			wantErr: false,
		},
		{
			name: "response with tool use",
			body: []byte(`{
				"id": "msg-456",
				"type": "message",
				"role": "assistant",
				"content": [
					{"type": "text", "text": "I'll check the weather for you."},
					{
						"type": "tool_use",
						"id": "toolu-123",
						"name": "get_weather",
						"input": {"location": "Tokyo"}
					}
				],
				"stop_reason": "tool_use",
				"model": "test-model",
				"usage": {
					"input_tokens": 20,
					"output_tokens": 15
				}
			}`),
			want: &LLMResponse{
				Content: "I'll check the weather for you.",
				ToolCalls: []ToolCall{
					{
						ID:   "toolu-123",
						Name: "get_weather",
						Arguments: map[string]any{
							"location": "Tokyo",
						},
						Function: &FunctionCall{
							Name:      "get_weather",
							Arguments: `{"location":"Tokyo"}`,
						},
					},
				},
				FinishReason: "tool_calls",
				Usage: &UsageInfo{
					PromptTokens:     20,
					CompletionTokens: 15,
					TotalTokens:      35,
				},
				Reasoning:        "",
				ReasoningDetails: nil,
			},
			wantErr: false,
		},
		{
			name:    "invalid JSON",
			body:    []byte(`invalid json`),
			want:    nil,
			wantErr: true,
		},
		{
			name: "max_tokens stop reason",
			body: []byte(`{
				"id": "msg-789",
				"type": "message",
				"role": "assistant",
				"content": [
					{"type": "text", "text": "Partial response"}
				],
				"stop_reason": "max_tokens",
				"model": "test-model",
				"usage": {
					"input_tokens": 100,
					"output_tokens": 4096
				}
			}`),
			want: &LLMResponse{
				Content:      "Partial response",
				ToolCalls:    []ToolCall{},
				FinishReason: "length",
				Usage: &UsageInfo{
					PromptTokens:     100,
					CompletionTokens: 4096,
					TotalTokens:      4196,
				},
				Reasoning:        "",
				ReasoningDetails: nil,
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseResponseBody(tt.body)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseResponseBody() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if err != nil {
				return
			}

			// Compare individual fields
			if got.Content != tt.want.Content {
				t.Errorf("Content = %q, want %q", got.Content, tt.want.Content)
			}
			if got.FinishReason != tt.want.FinishReason {
				t.Errorf("FinishReason = %q, want %q", got.FinishReason, tt.want.FinishReason)
			}
			if got.Usage == nil && tt.want.Usage != nil {
				t.Errorf("Usage = nil, want non-nil")
			} else if got.Usage != nil && tt.want.Usage == nil {
				t.Errorf("Usage = non-nil, want nil")
			} else if got.Usage != nil && tt.want.Usage != nil {
				if got.Usage.PromptTokens != tt.want.Usage.PromptTokens {
					t.Errorf("Usage.PromptTokens = %d, want %d", got.Usage.PromptTokens, tt.want.Usage.PromptTokens)
				}
				if got.Usage.CompletionTokens != tt.want.Usage.CompletionTokens {
					t.Errorf("Usage.CompletionTokens = %d, want %d",
						got.Usage.CompletionTokens, tt.want.Usage.CompletionTokens)
				}
				if got.Usage.TotalTokens != tt.want.Usage.TotalTokens {
					t.Errorf("Usage.TotalTokens = %d, want %d", got.Usage.TotalTokens, tt.want.Usage.TotalTokens)
				}
			}
			if len(got.ToolCalls) != len(tt.want.ToolCalls) {
				t.Errorf(
					"ToolCalls length = %d, want %d",
					len(got.ToolCalls),
					len(tt.want.ToolCalls),
				)
			} else {
				for i := range got.ToolCalls {
					if got.ToolCalls[i].ID != tt.want.ToolCalls[i].ID {
						t.Errorf("ToolCalls[%d].ID = %q, want %q",
							i, got.ToolCalls[i].ID, tt.want.ToolCalls[i].ID)
					}
					if got.ToolCalls[i].Name != tt.want.ToolCalls[i].Name {
						t.Errorf("ToolCalls[%d].Name = %q, want %q",
							i, got.ToolCalls[i].Name, tt.want.ToolCalls[i].Name)
					}
				}
			}
		})
	}
}

func TestNewProvider(t *testing.T) {
	provider := NewProvider("test-key", "https://api.example.com", "")
	if provider == nil {
		t.Fatal("NewProvider() returned nil")
	}
	if provider.apiKey != "test-key" {
		t.Errorf("provider.apiKey = %q, want %q", provider.apiKey, "test-key")
	}
	if provider.apiBase != "https://api.example.com/v1" {
		t.Errorf("provider.apiBase = %q, want %q", provider.apiBase, "https://api.example.com/v1")
	}
}

func TestGetDefaultModel(t *testing.T) {
	provider := NewProvider("test-key", "", "")
	got := provider.GetDefaultModel()
	expected := "claude-sonnet-4.6"
	if got != expected {
		t.Errorf("GetDefaultModel() = %q, want %q", got, expected)
	}
}

// TestBuildRequestBodyEdgeCases tests edge cases for buildRequestBody.
func TestBuildRequestBodyEdgeCases(t *testing.T) {
	tests := []struct {
		name     string
		messages []Message
		tools    []ToolDefinition
		model    string
		options  map[string]any
		wantErr  bool
	}{
		{
			name:     "empty message list",
			messages: []Message{},
			model:    "test-model",
			options: map[string]any{
				"max_tokens": 8192,
			},
			wantErr: false,
		},
		{
			name: "very long system message",
			messages: []Message{
				{
					Role:    "system",
					Content: strings.Repeat("This is a very long system prompt. ", 1000),
				},
				{Role: "user", Content: "Hello"},
			},
			model: "test-model",
			options: map[string]any{
				"max_tokens": 8192,
			},
			wantErr: false,
		},
		{
			name: "multiple consecutive system messages",
			messages: []Message{
				{Role: "system", Content: "First system message"},
				{Role: "system", Content: "Second system message"},
				{Role: "system", Content: "Third system message"},
				{Role: "user", Content: "Hello"},
			},
			model: "test-model",
			options: map[string]any{
				"max_tokens": 8192,
			},
			wantErr: false,
		},
		{
			name: "tool result without tool call",
			messages: []Message{
				{Role: "user", Content: "Use a tool"},
				{Role: "assistant", Content: "", ToolCalls: []ToolCall{
					{ID: "tool-1", Name: "test_tool", Arguments: map[string]any{"arg": "value"}},
				}},
				{Role: "user", ToolCallID: "tool-1", Content: "Tool result"},
			},
			model: "test-model",
			options: map[string]any{
				"max_tokens": 8192,
			},
			wantErr: false,
		},
		{
			name: "skip tool calls with empty names",
			messages: []Message{
				{Role: "assistant", Content: "Calling tool", ToolCalls: []ToolCall{
					{ID: "tool-empty", Name: "", Arguments: map[string]any{"ignored": true}},
					{
						ID:        "tool-valid",
						Name:      "test_tool",
						Arguments: map[string]any{"arg": "value"},
					},
				}},
			},
			model: "test-model",
			options: map[string]any{
				"max_tokens": 8192,
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := buildRequestBody(tt.messages, tt.tools, tt.model, tt.options)
			if (err != nil) != tt.wantErr {
				t.Errorf("buildRequestBody() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if err != nil {
				return
			}

			// Verify basic structure
			if got == nil {
				t.Error("buildRequestBody() returned nil")
				return
			}
			if got["model"] != tt.model {
				t.Errorf("model = %v, want %v", got["model"], tt.model)
			}

			if tt.name == "skip tool calls with empty names" {
				messages, ok := got["messages"].([]any)
				if !ok || len(messages) != 1 {
					t.Fatalf("messages = %#v, want single assistant message", got["messages"])
				}

				assistantMsg, ok := messages[0].(map[string]any)
				if !ok {
					t.Fatalf("assistant message = %#v, want map", messages[0])
				}

				content, ok := assistantMsg["content"].([]any)
				if !ok {
					t.Fatalf("assistant content = %#v, want []any", assistantMsg["content"])
				}
				if len(content) != 2 {
					t.Fatalf("assistant content length = %d, want 2", len(content))
				}

				toolUse, ok := content[1].(map[string]any)
				if !ok {
					t.Fatalf("tool_use block = %#v, want map", content[1])
				}
				if gotName := toolUse["name"]; gotName != "test_tool" {
					t.Fatalf("tool_use name = %v, want %q", gotName, "test_tool")
				}
				if gotID := toolUse["id"]; gotID != "tool-valid" {
					t.Fatalf("tool_use id = %v, want %q", gotID, "tool-valid")
				}
			}
		})
	}
}

func TestBuildRequestBody_ConsecutiveToolResultsMerged(t *testing.T) {
	// Consecutive tool results (role "tool") should be merged into a single "user" message
	messages := []Message{
		{Role: "user", Content: "Use tools"},
		{Role: "assistant", Content: "", ToolCalls: []ToolCall{
			{ID: "t1", Name: "tool_a", Arguments: map[string]any{"x": 1}},
			{ID: "t2", Name: "tool_b", Arguments: map[string]any{"y": 2}},
		}},
		{Role: "tool", ToolCallID: "t1", Content: "result1"},
		{Role: "tool", ToolCallID: "t2", Content: "result2"},
	}

	got, err := buildRequestBody(messages, nil, "test-model", map[string]any{"max_tokens": 8192})
	if err != nil {
		t.Fatalf("buildRequestBody() error: %v", err)
	}

	apiMessages, ok := got["messages"].([]any)
	if !ok {
		t.Fatalf("messages is not []any")
	}

	// Expect: user, assistant, user (merged tool results)
	if len(apiMessages) != 3 {
		for i, m := range apiMessages {
			t.Logf("message[%d]: %+v", i, m)
		}
		t.Fatalf("expected 3 API messages, got %d", len(apiMessages))
	}

	// The third message should be a user message with 2 tool_result blocks
	toolResultMsg, ok := apiMessages[2].(map[string]any)
	if !ok {
		t.Fatalf("tool result message is not map[string]any")
	}
	if toolResultMsg["role"] != "user" {
		t.Errorf("expected role 'user', got %v", toolResultMsg["role"])
	}
	content, ok := toolResultMsg["content"].([]map[string]any)
	if !ok {
		t.Fatalf("content is not []map[string]any: %T", toolResultMsg["content"])
	}
	if len(content) != 2 {
		t.Fatalf("expected 2 tool_result blocks, got %d", len(content))
	}
	if content[0]["tool_use_id"] != "t1" {
		t.Errorf("first tool_result tool_use_id = %v, want t1", content[0]["tool_use_id"])
	}
	if content[1]["tool_use_id"] != "t2" {
		t.Errorf("second tool_result tool_use_id = %v, want t2", content[1]["tool_use_id"])
	}
}

func TestBuildRequestBody_UserToolResultsMerged(t *testing.T) {
	// Consecutive tool results using role "user" with ToolCallID should also be merged
	messages := []Message{
		{Role: "user", Content: "Use tools"},
		{Role: "assistant", Content: "", ToolCalls: []ToolCall{
			{ID: "t1", Name: "tool_a", Arguments: map[string]any{"x": 1}},
			{ID: "t2", Name: "tool_b", Arguments: map[string]any{"y": 2}},
		}},
		{Role: "user", ToolCallID: "t1", Content: "result1"},
		{Role: "user", ToolCallID: "t2", Content: "result2"},
	}

	got, err := buildRequestBody(messages, nil, "test-model", map[string]any{"max_tokens": 8192})
	if err != nil {
		t.Fatalf("buildRequestBody() error: %v", err)
	}

	apiMessages, ok := got["messages"].([]any)
	if !ok {
		t.Fatalf("messages is not []any")
	}

	// Expect: user, assistant, user (merged tool results)
	if len(apiMessages) != 3 {
		t.Fatalf("expected 3 API messages, got %d", len(apiMessages))
	}

	toolResultMsg := apiMessages[2].(map[string]any)
	content, ok := toolResultMsg["content"].([]map[string]any)
	if !ok {
		t.Fatalf("content is not []map[string]any: %T", toolResultMsg["content"])
	}
	if len(content) != 2 {
		t.Fatalf("expected 2 tool_result blocks, got %d", len(content))
	}
}

// TestBuildRequestBody_ToolCallFunctionFallback verifies that tool calls whose
// runtime-only fields were lost in a JSON round-trip through the session store
// (ToolCall.Name/Arguments are json:"-"; only ToolCall.Function survives) fall
// back to Function.Name / Function.Arguments, so the tool_use block is still
// emitted and its tool_result pair stays intact. Without the fallback the
// tool_use is skipped and the orphaned tool_result 400s at the API
// ("unexpected tool_use_id found in tool_result blocks").
func TestBuildRequestBody_ToolCallFunctionFallback(t *testing.T) {
	tests := []struct {
		name         string
		toolCall     ToolCall
		wantSkipped  bool
		wantToolName string
		wantInput    map[string]any
	}{
		{
			name: "deserialized history shape falls back to Function fields",
			toolCall: ToolCall{
				ID:        "toolu-fallback-1",
				Name:      "",
				Arguments: nil,
				Function:  &FunctionCall{Name: "x", Arguments: `{"a":1}`},
			},
			wantToolName: "x",
			wantInput:    map[string]any{"a": float64(1)},
		},
		{
			name: "runtime shape with Name set and Function nil still works",
			toolCall: ToolCall{
				ID:        "toolu-runtime-1",
				Name:      "y",
				Arguments: map[string]any{"b": 2},
			},
			wantToolName: "y",
			wantInput:    map[string]any{"b": 2},
		},
		{
			name: "both Name and Function.Name empty is skipped",
			toolCall: ToolCall{
				ID:       "toolu-empty-1",
				Name:     "",
				Function: &FunctionCall{Name: "", Arguments: `{"c":3}`},
			},
			wantSkipped: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			messages := []Message{
				{Role: "user", Content: "run the tool"},
				{Role: "assistant", Content: "", ToolCalls: []ToolCall{tt.toolCall}},
				{Role: "tool", ToolCallID: tt.toolCall.ID, Content: "result"},
			}

			got, err := buildRequestBody(
				messages,
				nil,
				"test-model",
				map[string]any{"max_tokens": 8192},
			)
			if err != nil {
				t.Fatalf("buildRequestBody() error: %v", err)
			}

			apiMessages := got["messages"].([]any)
			if len(apiMessages) != 3 {
				t.Fatalf("expected 3 API messages, got %d", len(apiMessages))
			}

			assistantMsg := apiMessages[1].(map[string]any)
			content := assistantMsg["content"].([]any)

			if tt.wantSkipped {
				if len(content) != 0 {
					t.Fatalf("assistant content = %#v, want empty (tool call skipped)", content)
				}
				// Note: matching current behavior, the orphaned tool_result is
				// still emitted in the following user message even though its
				// tool_use block was skipped.
				toolResultMsg := apiMessages[2].(map[string]any)
				blocks := toolResultMsg["content"].([]map[string]any)
				if len(blocks) != 1 || blocks[0]["tool_use_id"] != tt.toolCall.ID {
					t.Fatalf("orphaned tool_result = %#v, want single block with tool_use_id %q",
						blocks, tt.toolCall.ID)
				}
				return
			}

			// (a) tool_use block emitted with resolved name, id, and parsed input.
			if len(content) != 1 {
				t.Fatalf("assistant content length = %d, want 1 tool_use block", len(content))
			}
			toolUse := content[0].(map[string]any)
			if toolUse["type"] != "tool_use" {
				t.Fatalf("block type = %v, want tool_use", toolUse["type"])
			}
			if toolUse["name"] != tt.wantToolName {
				t.Errorf("tool_use name = %v, want %q", toolUse["name"], tt.wantToolName)
			}
			if toolUse["id"] != tt.toolCall.ID {
				t.Errorf("tool_use id = %v, want %q", toolUse["id"], tt.toolCall.ID)
			}
			if !reflect.DeepEqual(toolUse["input"], tt.wantInput) {
				t.Errorf("tool_use input = %#v, want %#v", toolUse["input"], tt.wantInput)
			}

			// (b) the following user message's tool_result references the same
			// id as the tool_use block — the pair is intact.
			toolResultMsg := apiMessages[2].(map[string]any)
			if toolResultMsg["role"] != "user" {
				t.Fatalf("message after assistant role = %v, want user", toolResultMsg["role"])
			}
			blocks := toolResultMsg["content"].([]map[string]any)
			if len(blocks) != 1 {
				t.Fatalf("tool_result blocks = %d, want 1", len(blocks))
			}
			if blocks[0]["tool_use_id"] != toolUse["id"] {
				t.Errorf("tool_result tool_use_id = %v, want %v (paired with tool_use)",
					blocks[0]["tool_use_id"], toolUse["id"])
			}
		})
	}
}

// TestParseResponseBodyEdgeCases tests edge cases for parseResponseBody.
func TestParseResponseBodyEdgeCases(t *testing.T) {
	tests := []struct {
		name    string
		body    []byte
		wantErr bool
		check   func(*testing.T, *LLMResponse)
	}{
		{
			name: "empty content blocks",
			body: []byte(`{
				"id": "msg-empty",
				"type": "message",
				"role": "assistant",
				"content": [],
				"stop_reason": "end_turn",
				"model": "test-model",
				"usage": {"input_tokens": 5, "output_tokens": 0}
			}`),
			wantErr: false,
			check: func(t *testing.T, resp *LLMResponse) {
				if resp.Content != "" {
					t.Errorf("Content = %q, want empty string", resp.Content)
				}
				if len(resp.ToolCalls) != 0 {
					t.Errorf("ToolCalls length = %d, want 0", len(resp.ToolCalls))
				}
			},
		},
		{
			name: "multiple tool use blocks",
			body: []byte(`{
				"id": "msg-multi",
				"type": "message",
				"role": "assistant",
				"content": [
					{"type": "tool_use", "id": "tool-1", "name": "func1", "input": {"arg": "val1"}},
					{"type": "tool_use", "id": "tool-2", "name": "func2", "input": {"arg": "val2"}}
				],
				"stop_reason": "tool_use",
				"model": "test-model",
				"usage": {"input_tokens": 10, "output_tokens": 20}
			}`),
			wantErr: false,
			check: func(t *testing.T, resp *LLMResponse) {
				if len(resp.ToolCalls) != 2 {
					t.Errorf("ToolCalls length = %d, want 2", len(resp.ToolCalls))
				}
			},
		},
		{
			name:    "malformed JSON response",
			body:    []byte(`{invalid json`),
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseResponseBody(tt.body)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseResponseBody() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if tt.check != nil && err == nil {
				tt.check(t, got)
			}
		})
	}
}

// TestProviderChatErrors tests error handling in Chat.
// Note: apiBase check removed as it's dead code - normalizeBaseURL() always provides a default.
func TestProviderChatErrors(t *testing.T) {
	tests := []struct {
		name       string
		apiKey     string
		messages   []Message
		wantErrMsg string
	}{
		{
			name:       "missing API key",
			apiKey:     "",
			messages:   []Message{{Role: "user", Content: "Test"}},
			wantErrMsg: "API key not configured",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create provider using constructor to ensure proper initialization
			provider := NewProvider(tt.apiKey, "https://api.example.com", "")

			_, err := provider.Chat(context.Background(), tt.messages, nil, "test-model", nil)
			if err == nil {
				t.Fatal("Chat() expected error, got nil")
			}
			if err.Error() != tt.wantErrMsg {
				t.Errorf("Chat() error = %q, want %q", err.Error(), tt.wantErrMsg)
			}
		})
	}
}

func TestSetSessionHeader(t *testing.T) {
	p := NewProvider("key", "http://example.invalid", "")
	p.SetSessionHeader(" x-opencode-session ", "picoclaw-zen")
	if p.session.Name != "x-opencode-session" {
		t.Fatalf("session.Name = %q, want x-opencode-session", p.session.Name)
	}
	if p.session.Fallback != "picoclaw-zen" {
		t.Fatalf("session.Fallback = %q, want picoclaw-zen", p.session.Fallback)
	}
}

func TestBuildRequestBody_SystemPartsCacheControl(t *testing.T) {
	eph := &protocoltypes.CacheControl{Type: "ephemeral"}
	tools := []ToolDefinition{
		{
			Type:     "function",
			Function: ToolFunctionDefinition{Name: "a", Parameters: map[string]any{}},
		},
		{
			Type:     "function",
			Function: ToolFunctionDefinition{Name: "b", Parameters: map[string]any{}},
		},
	}

	for _, tc := range []struct {
		name              string
		systemBreakpoints int
		wantSystemMarkers int
		wantLastToolCache bool
	}{
		{name: "no system breakpoints", systemBreakpoints: 0, wantSystemMarkers: 0, wantLastToolCache: true},
		{name: "one system breakpoint", systemBreakpoints: 1, wantSystemMarkers: 1, wantLastToolCache: true},
		{name: "three system breakpoints capped", systemBreakpoints: 3, wantSystemMarkers: 2, wantLastToolCache: true},
		{name: "five system breakpoints capped", systemBreakpoints: 5, wantSystemMarkers: 2, wantLastToolCache: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parts := make([]protocoltypes.ContentBlock, 0, max(tc.systemBreakpoints, 1))
			for i := 0; i < tc.systemBreakpoints; i++ {
				parts = append(
					parts,
					protocoltypes.ContentBlock{Type: "text", Text: "s", CacheControl: eph},
				)
			}
			if tc.systemBreakpoints == 0 {
				parts = append(parts, protocoltypes.ContentBlock{Type: "text", Text: "s"})
			}

			body, err := buildRequestBody(
				[]Message{{Role: "system", SystemParts: parts}, {Role: "user", Content: "Hi"}},
				tools,
				"claude-sonnet-4-6",
				map[string]any{"max_tokens": 1024},
			)
			if err != nil {
				t.Fatalf("buildRequestBody() error = %v", err)
			}
			if _, ok := body["cache_control"]; ok {
				t.Fatal(
					"top-level automatic cache_control must be omitted with explicit system parts",
				)
			}

			system, ok := body["system"].([]any)
			if !ok {
				t.Fatalf("system = %T, want []any", body["system"])
			}
			if len(system) != max(tc.systemBreakpoints, 1) {
				t.Fatalf("len(system) = %d, want %d", len(system), max(tc.systemBreakpoints, 1))
			}
			for i, block := range system {
				blockMap, isBlock := block.(map[string]any)
				if !isBlock {
					t.Fatalf("system[%d] = %T, want map[string]any", i, block)
				}
				_, hasCache := blockMap["cache_control"]
				if want := i < tc.wantSystemMarkers; hasCache != want {
					t.Errorf("system[%d] cache_control = %v, want %v", i, hasCache, want)
				}
			}

			toolList, ok := body["tools"].([]any)
			if !ok || len(toolList) != 2 {
				t.Fatalf("tools = %#v, want two entries", body["tools"])
			}
			first := toolList[0].(map[string]any)
			last := toolList[1].(map[string]any)
			if _, ok := first["cache_control"]; ok {
				t.Error("first tool must not carry cache_control")
			}
			if _, ok := last["cache_control"]; ok != tc.wantLastToolCache {
				t.Errorf("last tool cache_control = %v, want %v", ok, tc.wantLastToolCache)
			}
		})
	}
}

func TestBuildRequestBody_NonClaudeIgnoresCacheControl(t *testing.T) {
	eph := &protocoltypes.CacheControl{Type: "ephemeral"}
	body, err := buildRequestBody(
		[]Message{{
			Role: "system",
			SystemParts: []protocoltypes.ContentBlock{
				{Type: "text", Text: "stable", CacheControl: eph},
				{Type: "text", Text: "dynamic"},
			},
		}, {Role: "user", Content: "Hi"}, {Role: "assistant", Content: "Hello"}, {Role: "user", Content: "More"}},
		[]ToolDefinition{
			{
				Type:     "function",
				Function: ToolFunctionDefinition{Name: "a", Parameters: map[string]any{}},
			},
		},
		"qwen3-coder-plus",
		map[string]any{"max_tokens": 1024},
	)
	if err != nil {
		t.Fatalf("buildRequestBody() error = %v", err)
	}
	if _, ok := body["cache_control"]; ok {
		t.Fatal("non-Claude endpoints must not receive top-level cache_control")
	}
	if _, ok := body["system"].(string); !ok {
		t.Fatalf("system = %T, want string", body["system"])
	}
	tools := body["tools"].([]any)
	if _, ok := tools[0].(map[string]any)["cache_control"]; ok {
		t.Fatal("non-Claude endpoints must not receive tool cache_control")
	}
	messages := body["messages"].([]any)
	for i, message := range messages {
		if messageMarked(message) {
			t.Fatalf("non-Claude message[%d] must not carry cache_control", i)
		}
	}
}

func TestBuildRequestBody_NormalizesClaudeModelID(t *testing.T) {
	for _, tc := range []struct {
		model string
		want  string
	}{
		{model: "claude-sonnet-4.6", want: "claude-sonnet-4-6"},
		{model: "anthropic/claude-opus-4.6", want: "anthropic/claude-opus-4-6"},
		{model: "qwen3.5-coder", want: "qwen3.5-coder"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			body, err := buildRequestBody(
				[]Message{{Role: "user", Content: "hello"}},
				nil,
				tc.model,
				map[string]any{"max_tokens": 1024},
			)
			if err != nil {
				t.Fatalf("buildRequestBody() error = %v", err)
			}
			if got := body["model"]; got != tc.want {
				t.Fatalf("model = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestBuildRequestBody_ThinkingAdaptive(t *testing.T) {
	body, err := buildRequestBody(
		[]Message{{Role: "user", Content: "hello"}},
		nil,
		"claude-sonnet-4.6",
		map[string]any{
			"max_tokens":     16000,
			"temperature":    0.7,
			"thinking_level": "adaptive",
		},
	)
	if err != nil {
		t.Fatalf("buildRequestBody() error = %v", err)
	}
	if _, ok := body["temperature"]; ok {
		t.Error("temperature must be cleared when thinking is enabled")
	}
	thinking, ok := body["thinking"].(map[string]any)
	if !ok {
		t.Fatalf("thinking = %T, want map[string]any", body["thinking"])
	}
	if thinking["type"] != "adaptive" || thinking["display"] != "summarized" {
		t.Errorf("thinking = %#v, want adaptive/summarized", thinking)
	}
	outputConfig, ok := body["output_config"].(map[string]any)
	if !ok || outputConfig["effort"] != "high" {
		t.Errorf("output_config = %#v, want effort=high", body["output_config"])
	}
}

func TestBuildRequestBody_ThinkingBudgetLevels(t *testing.T) {
	for level, wantBudget := range map[string]int64{
		"low":    4096,
		"medium": 16384,
		"high":   32000,
		"xhigh":  64000,
	} {
		t.Run(level, func(t *testing.T) {
			body, err := buildRequestBody(
				[]Message{{Role: "user", Content: "hello"}},
				nil,
				"claude-sonnet-4.6",
				map[string]any{
					"max_tokens":     200000,
					"temperature":    0.5,
					"thinking_level": level,
				},
			)
			if err != nil {
				t.Fatalf("buildRequestBody() error = %v", err)
			}
			if _, ok := body["temperature"]; ok {
				t.Error("temperature must be cleared when thinking is enabled")
			}
			thinking, ok := body["thinking"].(map[string]any)
			if !ok {
				t.Fatalf("thinking = %T, want map[string]any", body["thinking"])
			}
			if thinking["type"] != "enabled" || thinking["budget_tokens"] != wantBudget {
				t.Errorf("thinking = %#v, want enabled/%d", thinking, wantBudget)
			}
			if _, ok := body["output_config"]; ok {
				t.Error("output_config must only be set for adaptive thinking")
			}
		})
	}
}

func TestBuildRequestBody_ThinkingBudgetClamp(t *testing.T) {
	body, err := buildRequestBody(
		[]Message{{Role: "user", Content: "hello"}},
		nil,
		"claude-sonnet-4.6",
		map[string]any{
			"max_tokens":     4096,
			"thinking_level": "high",
		},
	)
	if err != nil {
		t.Fatalf("buildRequestBody() error = %v", err)
	}
	thinking := body["thinking"].(map[string]any)
	if thinking["budget_tokens"] != int64(4095) {
		t.Errorf("budget_tokens = %v, want 4095", thinking["budget_tokens"])
	}
	if body["max_tokens"] != int64(4096) {
		t.Errorf("max_tokens = %v, want 4096", body["max_tokens"])
	}
}

func TestBuildRequestBody_ThinkingUnknownLevel(t *testing.T) {
	body, err := buildRequestBody(
		[]Message{{Role: "user", Content: "hello"}},
		nil,
		"claude-sonnet-4.6",
		map[string]any{
			"max_tokens":     16000,
			"thinking_level": "unknown",
		},
	)
	if err != nil {
		t.Fatalf("buildRequestBody() error = %v", err)
	}
	if _, ok := body["thinking"]; ok {
		t.Error("unknown thinking level must not set thinking")
	}
}

func TestBuildRequestBody_NoThinkingKeepsTemperature(t *testing.T) {
	body, err := buildRequestBody(
		[]Message{{Role: "user", Content: "hello"}},
		nil,
		"claude-sonnet-4-6",
		map[string]any{"max_tokens": 1024, "temperature": 0.8},
	)
	if err != nil {
		t.Fatalf("buildRequestBody() error = %v", err)
	}
	if got := body["temperature"]; got != 0.8 {
		t.Fatalf("temperature = %v, want 0.8", got)
	}
}

func TestLevelToBudget(t *testing.T) {
	for level, want := range map[string]int{
		"low":    4096,
		"medium": 16384,
		"high":   32000,
		"xhigh":  64000,
		"off":    0,
		"":       0,
	} {
		if got := levelToBudget(level); got != want {
			t.Errorf("levelToBudget(%q) = %d, want %d", level, got, want)
		}
	}
}

func TestParseResponseBody_ThinkingBlock(t *testing.T) {
	got, err := parseResponseBody([]byte(`{
		"content": [
			{"type": "thinking", "thinking": "Let me reason step by step..."},
			{"type": "text", "text": "The answer is 42."}
		],
		"stop_reason": "end_turn",
		"usage": {"input_tokens": 10, "output_tokens": 5}
	}`))
	if err != nil {
		t.Fatalf("parseResponseBody() error = %v", err)
	}
	if got.Reasoning != "Let me reason step by step..." {
		t.Errorf("Reasoning = %q, want thinking content", got.Reasoning)
	}
	if got.Content != "The answer is 42." {
		t.Errorf("Content = %q, want text content", got.Content)
	}
}

func TestProvider_ChatUsesAPIKeyHeader(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-Api-Key"); got != "test-key" {
			t.Errorf("X-API-Key = %q, want test-key", got)
		}
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("Authorization = %q, want empty", got)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decoding request: %v", err)
		}
		if _, ok := body["stream"]; ok {
			t.Error("API-key requests must not force streaming")
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"content":     []map[string]any{{"type": "text", "text": "ok"}},
			"stop_reason": "end_turn",
			"usage":       map[string]any{"input_tokens": 1, "output_tokens": 1},
		})
	}))
	defer server.Close()

	p := NewProvider("test-key", server.URL, "")
	resp, err := p.Chat(
		t.Context(),
		[]Message{{Role: "user", Content: "hello"}},
		nil,
		"claude-sonnet-4-6",
		map[string]any{"max_tokens": 1024},
	)
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if resp.Content != "ok" {
		t.Errorf("Content = %q, want ok", resp.Content)
	}
}

func TestProvider_ChatUsesTokenSource(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/v1/messages" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer refreshed-token" {
			t.Errorf("Authorization = %q, want Bearer refreshed-token", got)
		}
		if got := r.Header.Get("Anthropic-Beta"); got != anthropicOAuthBetaHeader {
			t.Errorf("Anthropic-Beta = %q, want %q", got, anthropicOAuthBetaHeader)
		}
		if got := r.Header.Get("X-Api-Key"); got != "" {
			t.Errorf("X-API-Key = %q, want empty", got)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decoding request: %v", err)
		}
		if body["stream"] != true {
			t.Errorf("stream = %v, want true", body["stream"])
		}
		writeSSE(
			w,
			`{"type":"message_start","message":{"usage":{"input_tokens":1,"output_tokens":0}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`,
			`{"type":"message_stop"}`,
		)
	}))
	defer server.Close()

	p := NewProviderWithOptions("", server.URL, "", 0, WithTokenSource(func() (string, error) {
		return "refreshed-token", nil
	}))
	resp, err := p.Chat(
		t.Context(),
		[]Message{{Role: "user", Content: "hello"}},
		nil,
		"claude-sonnet-4.6",
		map[string]any{"max_tokens": 1024},
	)
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if resp.Content != "ok" {
		t.Errorf("Content = %q, want ok", resp.Content)
	}
	if requests != 1 {
		t.Fatalf("requests = %d, want 1", requests)
	}
}

func TestProvider_ChatStreamingWithThinkingAndTools(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decoding request: %v", err)
		}
		if got := body["model"]; got != "claude-sonnet-4-6" {
			t.Errorf("model = %v, want claude-sonnet-4-6", got)
		}
		writeSSE(
			w,
			`{"type":"message_start","message":{"usage":{"input_tokens":12,"cache_read_input_tokens":3,"cache_creation_input_tokens":2,"output_tokens":0}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Let me think"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hello"}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":" world"}}`,
			`{"type":"content_block_stop","index":1}`,
			`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{}}}`,
			`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"city\":"}}`,
			`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"SF\"}"}}`,
			`{"type":"content_block_stop","index":2}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":15}}`,
			`{"type":"message_stop"}`,
		)
	}))
	defer server.Close()

	p := NewProviderWithOptions("", server.URL, "", 0, WithTokenSource(func() (string, error) {
		return "token", nil
	}))
	resp, err := p.Chat(
		t.Context(),
		[]Message{{Role: "user", Content: "hello"}},
		nil,
		"claude-sonnet-4.6",
		map[string]any{"max_tokens": 1024},
	)
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if resp.Content != "Hello world" {
		t.Errorf("Content = %q, want Hello world", resp.Content)
	}
	if resp.Reasoning != "Let me think" {
		t.Errorf("Reasoning = %q, want Let me think", resp.Reasoning)
	}
	if resp.FinishReason != "tool_calls" {
		t.Errorf("FinishReason = %q, want tool_calls", resp.FinishReason)
	}
	if resp.Usage.PromptTokens != 17 || resp.Usage.CompletionTokens != 15 ||
		resp.Usage.TotalTokens != 32 {
		t.Errorf("usage = %+v, want prompt 17 completion 15 total 32", resp.Usage)
	}
	if resp.Usage.CacheReadTokens != 3 || resp.Usage.CacheCreationTokens != 2 {
		t.Errorf("cache usage = %+v, want read 3 creation 2", resp.Usage)
	}
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("ToolCalls = %d, want 1", len(resp.ToolCalls))
	}
	call := resp.ToolCalls[0]
	if call.ID != "toolu_1" || call.Name != "get_weather" {
		t.Errorf("tool call = %+v, want toolu_1/get_weather", call)
	}
	if !reflect.DeepEqual(call.Arguments, map[string]any{"city": "SF"}) {
		t.Errorf("Arguments = %#v, want city=SF", call.Arguments)
	}
	if call.Function == nil || call.Function.Arguments != `{"city":"SF"}` {
		t.Errorf("Function = %+v, want serialized arguments", call.Function)
	}
}

func TestProvider_ChatStreamingHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusUnauthorized)
	}))
	defer server.Close()

	p := NewProviderWithOptions("", server.URL, "", 0, WithTokenSource(func() (string, error) {
		return "token", nil
	}))
	_, err := p.Chat(
		t.Context(),
		[]Message{{Role: "user", Content: "hello"}},
		nil,
		"claude-sonnet-4-6",
		map[string]any{"max_tokens": 1024},
	)
	if err == nil || !strings.Contains(err.Error(), "authentication failed (401)") {
		t.Fatalf("Chat() error = %v, want authentication failed", err)
	}
}

func TestProvider_TokenSourceError(t *testing.T) {
	p := NewProviderWithOptions(
		"",
		"http://example.invalid",
		"",
		0,
		WithTokenSource(func() (string, error) {
			return "", errors.New("token expired")
		}),
	)
	_, err := p.Chat(
		context.Background(),
		[]Message{{Role: "user", Content: "hello"}},
		nil,
		"claude-sonnet-4-6",
		map[string]any{"max_tokens": 1024},
	)
	if err == nil || !strings.Contains(err.Error(), "refreshing token") {
		t.Fatalf("Chat() error = %v, want refreshing token", err)
	}
}

func TestParseStreamResponse_APIErrorEvent(t *testing.T) {
	_, err := parseStreamResponse(context.Background(), strings.NewReader(
		"data: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"busy\"}}\n\n",
	))
	if err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("parseStreamResponse() error = %v, want busy", err)
	}
}

func TestParseStreamResponse_InvalidToolJSON(t *testing.T) {
	resp, err := parseStreamResponse(context.Background(), strings.NewReader(
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"broken"}}`+"\n\n"+
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"not-json"}}`+"\n\n"+
			`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":1}}`+"\n\n"+
			`data: {"type":"message_stop"}`+"\n\n",
	))
	if err != nil {
		t.Fatalf("parseStreamResponse() error = %v", err)
	}
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("ToolCalls = %d, want 1", len(resp.ToolCalls))
	}
	if got := resp.ToolCalls[0].Arguments["raw"]; got != "not-json" {
		t.Errorf("Arguments[raw] = %v, want not-json", got)
	}
}

func TestParseStreamResponse_EmptyStream(t *testing.T) {
	if _, err := parseStreamResponse(context.Background(), strings.NewReader("")); err == nil {
		t.Fatal("parseStreamResponse() error = nil, want empty-stream error")
	}
}

func TestParseStreamResponse_EventLinesAndCRLF(t *testing.T) {
	stream := "event: message_start\r\n" +
		"data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":2}}}\r\n\r\n" +
		"event: content_block_delta\r\n" +
		"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\r\n\r\n" +
		"event: message_delta\r\n" +
		"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\r\n\r\n" +
		"event: message_stop\r\n" +
		"data: {\"type\":\"message_stop\"}\r\n\r\n"
	resp, err := parseStreamResponse(context.Background(), strings.NewReader(stream))
	if err != nil {
		t.Fatalf("parseStreamResponse() error = %v", err)
	}
	if resp.Content != "ok" {
		t.Fatalf("Content = %q, want ok", resp.Content)
	}
	if resp.Usage.PromptTokens != 2 || resp.Usage.CompletionTokens != 1 {
		t.Fatalf("usage = %+v, want prompt 2 completion 1", resp.Usage)
	}
}

func writeSSE(w http.ResponseWriter, payloads ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	for _, payload := range payloads {
		_, _ = w.Write([]byte("data: " + payload + "\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	}
}

func TestBuildRequestBody_SystemBreakpointCapReservesSlots(t *testing.T) {
	eph := &protocoltypes.CacheControl{Type: "ephemeral"}
	parts := make([]protocoltypes.ContentBlock, 0, 5)
	for i := 0; i < 5; i++ {
		parts = append(parts, protocoltypes.ContentBlock{
			Type: "text", Text: "system part", CacheControl: eph,
		})
	}
	body, err := buildRequestBody(
		[]Message{{Role: "system", SystemParts: parts}, {Role: "user", Content: "Hi"}},
		[]ToolDefinition{
			{Type: "function", Function: ToolFunctionDefinition{Name: "a", Parameters: map[string]any{}}},
			{Type: "function", Function: ToolFunctionDefinition{Name: "b", Parameters: map[string]any{}}},
		},
		"claude-sonnet-4-6",
		map[string]any{"max_tokens": 1024},
	)
	if err != nil {
		t.Fatalf("buildRequestBody() error = %v", err)
	}

	system := body["system"].([]any)
	systemMarkers := 0
	for i, block := range system {
		_, has := block.(map[string]any)["cache_control"]
		if has {
			systemMarkers++
		}
		if i >= maxSystemCacheBreakpoints && has {
			t.Fatalf("system[%d] carries a marker beyond the cap", i)
		}
	}
	if systemMarkers != maxSystemCacheBreakpoints {
		t.Fatalf("system markers = %d, want %d", systemMarkers, maxSystemCacheBreakpoints)
	}
	tools := body["tools"].([]any)
	toolMarkers := 0
	for _, tool := range tools {
		if _, has := tool.(map[string]any)["cache_control"]; has {
			toolMarkers++
		}
	}
	if toolMarkers != 1 {
		t.Fatalf("tool markers = %d, want 1", toolMarkers)
	}
	if total := systemMarkers + toolMarkers; total > maxCacheBreakpoints {
		t.Fatalf("total markers = %d, want <= %d", total, maxCacheBreakpoints)
	}
}

func TestBuildRequestBody_ReservesToolCacheBreakpoint(t *testing.T) {
	tools := []ToolDefinition{
		{Type: "function", Function: ToolFunctionDefinition{Name: "a", Parameters: map[string]any{}}},
		{Type: "function", Function: ToolFunctionDefinition{Name: "b", Parameters: map[string]any{}}},
	}

	t.Run("plain system string", func(t *testing.T) {
		body, err := buildRequestBody(
			[]Message{{Role: "system", Content: "stable"}, {Role: "user", Content: "Hi"}},
			tools,
			"claude-sonnet-4-6",
			map[string]any{"max_tokens": 1024},
		)
		if err != nil {
			t.Fatal(err)
		}
		toolList := body["tools"].([]any)
		last := toolList[len(toolList)-1].(map[string]any)
		if _, ok := last["cache_control"]; !ok {
			t.Fatal("last tool must carry the reserved tool-array breakpoint")
		}
		if _, ok := body["cache_control"]; ok {
			t.Fatal("explicit tool/message markers must not mix top-level automatic caching")
		}
		messages := body["messages"].([]any)
		if len(messages) != 1 {
			t.Fatalf("messages = %d, want 1", len(messages))
		}
		user := messages[0].(map[string]any)
		blocks := user["content"].([]any)
		if _, ok := blocks[len(blocks)-1].(map[string]any)["cache_control"]; !ok {
			t.Fatal("last completed user endpoint must carry a rolling message marker")
		}
	})

	t.Run("explicit system parts", func(t *testing.T) {
		body, err := buildRequestBody(
			[]Message{{
				Role: "system",
				SystemParts: []protocoltypes.ContentBlock{
					{Type: "text", Text: "stable", CacheControl: &protocoltypes.CacheControl{Type: "ephemeral"}},
				},
			}, {Role: "user", Content: "Hi"}},
			tools,
			"claude-sonnet-4-6",
			map[string]any{"max_tokens": 1024},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := body["cache_control"]; ok {
			t.Fatal("explicit system parts must not mix top-level automatic caching")
		}
		toolList := body["tools"].([]any)
		last := toolList[len(toolList)-1].(map[string]any)
		if _, ok := last["cache_control"]; !ok {
			t.Fatal("last tool must carry the reserved tool-array breakpoint")
		}
	})

	t.Run("no tools", func(t *testing.T) {
		body, err := buildRequestBody(
			[]Message{{Role: "user", Content: "Hi"}},
			nil,
			"claude-sonnet-4-6",
			map[string]any{"max_tokens": 1024},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := body["tools"]; ok {
			t.Fatal("tools must be absent")
		}
	})

	t.Run("non-Claude", func(t *testing.T) {
		body, err := buildRequestBody(
			[]Message{{Role: "system", Content: "stable"}, {Role: "user", Content: "Hi"}},
			tools,
			"qwen3-coder-plus",
			map[string]any{"max_tokens": 1024},
		)
		if err != nil {
			t.Fatal(err)
		}
		toolList := body["tools"].([]any)
		for _, tool := range toolList {
			if _, ok := tool.(map[string]any)["cache_control"]; ok {
				t.Fatal("non-Claude endpoints must not receive tool cache_control")
			}
		}
	})
}

func TestBuildRequestBody_RollingMessageBreakpoints(t *testing.T) {
	body, err := buildRequestBody(
		[]Message{
			{Role: "system", SystemParts: []protocoltypes.ContentBlock{
				{Type: "text", Text: "stable", CacheControl: &protocoltypes.CacheControl{Type: "ephemeral"}},
			}},
			{Role: "user", Content: "first"},
			{Role: "assistant", Content: "answer one"},
			{Role: "user", Content: "second"},
			{Role: "assistant", ToolCalls: []ToolCall{{
				ID: "call_1", Type: "function", Name: "read_file",
				Arguments: map[string]any{"path": "a"},
			}}},
			{Role: "tool", ToolCallID: "call_1", Content: "file contents"},
			{Role: "assistant", Content: "answer two"},
			{Role: "user", Content: "third"},
		},
		[]ToolDefinition{
			{Type: "function", Function: ToolFunctionDefinition{Name: "read_file", Parameters: map[string]any{}}},
			{Type: "function", Function: ToolFunctionDefinition{Name: "tool_search", Parameters: map[string]any{}}},
		},
		"claude-sonnet-4-6",
		map[string]any{"max_tokens": 1024},
	)
	if err != nil {
		t.Fatal(err)
	}

	system := body["system"].([]any)
	systemMarkers := 0
	for _, block := range system {
		if _, ok := block.(map[string]any)["cache_control"]; ok {
			systemMarkers++
		}
	}
	tools := body["tools"].([]any)
	toolMarkers := 0
	for _, tool := range tools {
		if _, ok := tool.(map[string]any)["cache_control"]; ok {
			toolMarkers++
		}
	}
	if systemMarkers != 1 || toolMarkers != 1 {
		t.Fatalf("system/tool markers = %d/%d, want 1/1", systemMarkers, toolMarkers)
	}

	messages := body["messages"].([]any)
	if len(messages) != 7 {
		t.Fatalf("messages = %d, want 7", len(messages))
	}
	marked := 0
	for i, raw := range messages {
		msg := raw.(map[string]any)
		switch content := msg["content"].(type) {
		case []any:
			for _, block := range content {
				if _, ok := block.(map[string]any)["cache_control"]; ok {
					marked++
				}
			}
		}
		// The last two completed endpoints are assistant "answer two" (index 5)
		// and the final user "third" (index 6).
		has := messageMarked(raw)
		want := i == len(messages)-2 || i == len(messages)-1
		if has != want {
			t.Fatalf("message[%d] marked = %v, want %v (%#v)", i, has, want, msg)
		}
	}
	if marked != 2 {
		t.Fatalf("message markers = %d, want 2", marked)
	}
	if total := systemMarkers + toolMarkers + marked; total != maxCacheBreakpoints {
		t.Fatalf("total markers = %d, want %d", total, maxCacheBreakpoints)
	}
	if _, ok := body["cache_control"]; ok {
		t.Fatal("explicit layout must not mix top-level automatic caching")
	}
}

func messageMarked(message any) bool {
	msg, ok := message.(map[string]any)
	if !ok {
		return false
	}
	switch content := msg["content"].(type) {
	case []any:
		for _, block := range content {
			if _, ok := block.(map[string]any)["cache_control"]; ok {
				return true
			}
		}
	case []map[string]any:
		for _, block := range content {
			if _, ok := block["cache_control"]; ok {
				return true
			}
		}
	}
	return false
}

func TestBuildRequestBody_MarksToolResultEndpoint(t *testing.T) {
	body, err := buildRequestBody(
		[]Message{
			{Role: "system", SystemParts: []protocoltypes.ContentBlock{
				{Type: "text", Text: "stable", CacheControl: &protocoltypes.CacheControl{Type: "ephemeral"}},
			}},
			{Role: "user", Content: "read it"},
			{Role: "assistant", ToolCalls: []ToolCall{{
				ID: "call_1", Type: "function", Name: "read_file",
				Arguments: map[string]any{"path": "a"},
			}}},
			{Role: "tool", ToolCallID: "call_1", Content: "file contents"},
		},
		nil,
		"claude-sonnet-4-6",
		map[string]any{"max_tokens": 1024},
	)
	if err != nil {
		t.Fatal(err)
	}
	messages := body["messages"].([]any)
	if len(messages) != 3 {
		t.Fatalf("messages = %d, want 3", len(messages))
	}
	toolResult := messages[2].(map[string]any)
	blocks, ok := toolResult["content"].([]map[string]any)
	if !ok || len(blocks) == 0 {
		t.Fatalf("tool result content = %#v, want blocks", toolResult["content"])
	}
	if _, ok := blocks[len(blocks)-1]["cache_control"]; !ok {
		t.Fatal("last tool_result block must carry the rolling marker")
	}
	for i := 0; i < 2; i++ {
		if messageMarked(messages[i]) {
			t.Fatalf("message[%d] must not be marked", i)
		}
	}
}

func TestBuildRequestBody_DoesNotMarkIncompleteAssistant(t *testing.T) {
	body, err := buildRequestBody(
		[]Message{
			{Role: "system", SystemParts: []protocoltypes.ContentBlock{
				{Type: "text", Text: "stable", CacheControl: &protocoltypes.CacheControl{Type: "ephemeral"}},
			}},
			{Role: "user", Content: "question"},
			{Role: "assistant", Content: ""},
		},
		nil,
		"claude-sonnet-4-6",
		map[string]any{"max_tokens": 1024},
	)
	if err != nil {
		t.Fatal(err)
	}
	messages := body["messages"].([]any)
	for i, message := range messages {
		if messageMarked(message) {
			t.Fatalf("message[%d] must not be marked when the assistant turn is incomplete", i)
		}
	}
}
