package openai_compat

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sipeed/picoclaw/pkg/providers/protocoltypes"
)

const (
	dsmlOpen  = "<\uFF5CDSML\uFF5C "
	dsmlClose = "</\uFF5CDSML\uFF5C "
)

func dsmlBlock(invokes ...string) string {
	return dsmlOpen + "calls>\n" + strings.Join(invokes, "\n") + "\n" + dsmlClose + "calls>"
}

func dsmlInvoke(name string, params ...string) string {
	return dsmlOpen + `invoke name="` + name + `">` + "\n" +
		strings.Join(params, "\n") + "\n" + dsmlClose + "invoke>"
}

func dsmlParam(name, value string) string {
	return dsmlOpen + `parameter name="` + name + `">` + value + dsmlClose + "parameter>"
}

func TestRecoverDSMLToolCalls(t *testing.T) {
	tests := []struct {
		name        string
		content     string
		model       string
		tools       bool
		wantCalls   []ToolCall
		wantContent string
		wantFinish  string
		wantErr     bool
	}{
		{
			name: "v41 complete block",
			content: "I'll do it now.\n" + dsmlBlock(
				dsmlInvoke("shell", dsmlParam("command", "ls -la")),
				dsmlInvoke("read_file", dsmlParam("path", "a.txt")),
			),
			model: "deepseek-v4.1-flash",
			tools: true,
			wantCalls: []ToolCall{
				{Name: "shell", Arguments: map[string]any{"command": "ls -la"}},
				{Name: "read_file", Arguments: map[string]any{"path": "a.txt"}},
			},
			wantContent: "I'll do it now.",
			wantFinish:  "tool_calls",
		},
		{
			name: "ascii and doubled pipes",
			content: "Running.\n" +
				"<||DSML|| calls>\n" +
				"<||DSML|| invoke name=\"shell\">\n" +
				"<||DSML|| parameter name=\"timeout\" string=\"false\">30</||DSML|| parameter>\n" +
				"</||DSML|| invoke>\n" +
				"</||DSML|| calls>",
			model: "deepseek-v4.1-flash",
			tools: true,
			wantCalls: []ToolCall{
				{Name: "shell", Arguments: map[string]any{"timeout": float64(30)}},
			},
			wantContent: "Running.",
			wantFinish:  "tool_calls",
		},
		{
			name:        "missing outer opener",
			content:     "Checking.\n" + dsmlInvoke("shell", dsmlParam("command", "uptime")),
			model:       "deepseek-v4.1-flash",
			tools:       true,
			wantCalls:   []ToolCall{{Name: "shell", Arguments: map[string]any{"command": "uptime"}}},
			wantContent: "Checking.",
			wantFinish:  "tool_calls",
		},
		{
			name:        "no markup",
			content:     "Just an answer.",
			model:       "deepseek-v4.1-flash",
			tools:       true,
			wantContent: "Just an answer.",
			wantFinish:  "stop",
		},
		{
			name:        "other model",
			content:     dsmlBlock(dsmlInvoke("shell", dsmlParam("command", "ls"))),
			model:       "glm-5.3",
			tools:       true,
			wantContent: dsmlBlock(dsmlInvoke("shell", dsmlParam("command", "ls"))),
			wantFinish:  "stop",
		},
		{
			name:        "no tools declared",
			content:     dsmlBlock(dsmlInvoke("shell", dsmlParam("command", "ls"))),
			model:       "deepseek-v4.1-flash",
			wantContent: dsmlBlock(dsmlInvoke("shell", dsmlParam("command", "ls"))),
			wantFinish:  "stop",
		},
		{
			name:    "orphan closers",
			content: "Done.\n" + dsmlClose + "invoke>\n" + dsmlClose + "calls>",
			model:   "deepseek-v4.1-flash",
			tools:   true,
			wantErr: true,
		},
		{
			name: "truncated invoke",
			content: "Done.\n" + dsmlOpen + `invoke name="shell">` + "\n" +
				dsmlParam("command", "rm -rf /tmp/x"),
			model:   "deepseek-v4.1-flash",
			tools:   true,
			wantErr: true,
		},
		{
			name: "unclosed parameter",
			content: "Done.\n" + dsmlOpen + `invoke name="shell">` + "\n" +
				dsmlOpen + `parameter name="command">` + "rm -rf /tmp/x\n" +
				dsmlClose + "invoke>",
			model:   "deepseek-v4.1-flash",
			tools:   true,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := recoverDSMLToolCalls(
				&LLMResponse{Content: tt.content, FinishReason: "stop"},
				tt.model,
				tt.tools,
			)
			if tt.wantErr {
				if !errors.Is(err, protocoltypes.ErrToolCallMarkup) {
					t.Fatalf("error = %v, want ErrToolCallMarkup", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("recoverDSMLToolCalls() error = %v", err)
			}
			if got.Content != tt.wantContent {
				t.Fatalf("Content = %q, want %q", got.Content, tt.wantContent)
			}
			if got.FinishReason != tt.wantFinish {
				t.Fatalf("FinishReason = %q, want %q", got.FinishReason, tt.wantFinish)
			}
			if len(got.ToolCalls) != len(tt.wantCalls) {
				t.Fatalf("len(ToolCalls) = %d, want %d", len(got.ToolCalls), len(tt.wantCalls))
			}
			seen := make(map[string]bool, len(got.ToolCalls))
			for i, want := range tt.wantCalls {
				call := got.ToolCalls[i]
				if call.Name != want.Name {
					t.Fatalf("ToolCalls[%d].Name = %q, want %q", i, call.Name, want.Name)
				}
				if !reflect.DeepEqual(call.Arguments, want.Arguments) {
					t.Fatalf("ToolCalls[%d].Arguments = %#v, want %#v", i, call.Arguments, want.Arguments)
				}
				if call.ID == "" || seen[call.ID] {
					t.Fatalf("ToolCalls[%d].ID = %q, want a unique non-empty id", i, call.ID)
				}
				seen[call.ID] = true
			}
		})
	}
}

func TestRecoverDSMLToolCallsKeepsStructuredCalls(t *testing.T) {
	structured := ToolCall{ID: "call_1", Name: "read_file", Arguments: map[string]any{"path": "x"}}
	content := "Checking.\n" + dsmlClose + "invoke>"

	got, err := recoverDSMLToolCalls(
		&LLMResponse{
			Content:      content,
			ToolCalls:    []ToolCall{structured},
			FinishReason: "tool_calls",
		},
		"deepseek-v4.1-flash",
		true,
	)
	if err != nil {
		t.Fatalf("recoverDSMLToolCalls() error = %v", err)
	}
	if len(got.ToolCalls) != 1 || got.ToolCalls[0].ID != "call_1" {
		t.Fatalf("structured tool calls were changed: %#v", got.ToolCalls)
	}
	if strings.Contains(got.Content, "DSML") {
		t.Fatalf("content still contains DSML markup: %q", got.Content)
	}
}

func TestProviderChatRecoversDSMLToolCalls(t *testing.T) {
	content := "I'll do it.\n" + dsmlBlock(dsmlInvoke("shell", dsmlParam("command", "ls")))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{
				map[string]any{
					"message":       map[string]any{"role": "assistant", "content": content},
					"finish_reason": "stop",
				},
			},
		})
	}))
	defer server.Close()

	p := NewProvider("key", server.URL, "")
	got, err := p.Chat(
		t.Context(),
		[]Message{{Role: "user", Content: "run it"}},
		[]ToolDefinition{{Type: "function"}},
		"deepseek-v4.1-flash",
		nil,
	)
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if len(got.ToolCalls) != 1 {
		t.Fatalf("len(ToolCalls) = %d, want 1", len(got.ToolCalls))
	}
	if got.Content != "I'll do it." {
		t.Fatalf("Content = %q, want %q", got.Content, "I'll do it.")
	}
}

func TestProviderChatStreamRecoversDSMLToolCalls(t *testing.T) {
	content := "I'll do it.\n" + dsmlBlock(dsmlInvoke("shell", dsmlParam("command", "ls")))
	split := strings.Index(content, "\n") + 1
	chunks := []string{content[:split], content[split:]}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range chunks {
			payload, _ := json.Marshal(map[string]any{
				"choices": []any{
					map[string]any{
						"delta":         map[string]any{"content": chunk},
						"finish_reason": nil,
					},
				},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
		}
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`+"\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	p := NewProvider("key", server.URL, "")
	got, err := p.ChatStreamEvents(
		t.Context(),
		[]Message{{Role: "user", Content: "run it"}},
		[]ToolDefinition{{Type: "function"}},
		"deepseek-v4.1-flash",
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("ChatStreamEvents() error = %v", err)
	}
	if len(got.ToolCalls) != 1 {
		t.Fatalf("len(ToolCalls) = %d, want 1", len(got.ToolCalls))
	}
	if got.Content != "I'll do it." {
		t.Fatalf("Content = %q, want %q", got.Content, "I'll do it.")
	}
}

func TestProviderChatStreamUnrecoverableDSMLFailsLoud(t *testing.T) {
	content := "Done.\n" + dsmlClose + "invoke>\n" + dsmlClose + "calls>"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		payload, _ := json.Marshal(map[string]any{
			"choices": []any{
				map[string]any{
					"delta":         map[string]any{"content": content},
					"finish_reason": "stop",
				},
			},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	p := NewProvider("key", server.URL, "")
	_, err := p.ChatStreamEvents(
		t.Context(),
		[]Message{{Role: "user", Content: "run it"}},
		[]ToolDefinition{{Type: "function"}},
		"deepseek-v4.1-flash",
		nil,
		nil,
	)
	if !errors.Is(err, protocoltypes.ErrToolCallMarkup) {
		t.Fatalf("error = %v, want ErrToolCallMarkup", err)
	}
}

func TestProviderChatDoesNotRecoverDSMLWithoutTools(t *testing.T) {
	content := dsmlBlock(dsmlInvoke("shell", dsmlParam("command", "ls")))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{
				map[string]any{
					"message":       map[string]any{"role": "assistant", "content": content},
					"finish_reason": "stop",
				},
			},
		})
	}))
	defer server.Close()

	p := NewProvider("key", server.URL, "")
	got, err := p.Chat(
		t.Context(),
		[]Message{{Role: "user", Content: "explain"}},
		nil,
		"deepseek-v4.1-flash",
		nil,
	)
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if len(got.ToolCalls) != 0 {
		t.Fatalf("len(ToolCalls) = %d, want 0", len(got.ToolCalls))
	}
	if got.Content != content {
		t.Fatalf("Content was modified: %q", got.Content)
	}
}
