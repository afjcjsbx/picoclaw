package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	anthropicmessages "github.com/afjcjsbx/picoclaw/pkg/providers/anthropic_messages"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type cacheIntegrationEchoTool struct{ calls int }

func (*cacheIntegrationEchoTool) Name() string { return "mcp_echo" }
func (*cacheIntegrationEchoTool) Description() string {
	return "Echo text back to the caller."
}

func (*cacheIntegrationEchoTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"text": map[string]any{"type": "string"},
		},
		"required": []string{"text"},
	}
}

func (t *cacheIntegrationEchoTool) Execute(_ context.Context, args map[string]any) *toolshared.ToolResult {
	t.calls++
	text, _ := args["text"].(string)
	return toolshared.NewToolResult("echo: " + text)
}

func anthropicToolUse(w http.ResponseWriter, id, name string, input map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id":          "msg_" + id,
		"type":        "message",
		"role":        "assistant",
		"model":       "claude-sonnet-4.6",
		"stop_reason": "tool_use",
		"content": []any{map[string]any{
			"type": "tool_use", "id": id, "name": name, "input": input,
		}},
		"usage": map[string]any{"input_tokens": 100, "output_tokens": 10},
	})
}

func anthropicText(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id":          "msg_done",
		"type":        "message",
		"role":        "assistant",
		"model":       "claude-sonnet-4.6",
		"stop_reason": "end_turn",
		"content":     []any{map[string]any{"type": "text", "text": text}},
		"usage":       map[string]any{"input_tokens": 100, "output_tokens": 5},
	})
}

func anthropicMessageMarked(message any) bool {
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

// TestAgentLoop_StableToolBridgeAndPromptCachePlan is the end-to-end cache
// integration test for the native Anthropic wire path. It verifies that a
// deferred tool discovery leaves the provider tools array byte-identical and
// that system, tools and conversation markers stay within Anthropic's four-slot
// budget.
func TestAgentLoop_StableToolBridgeAndPromptCachePlan(t *testing.T) {
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, "memory"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "memory", "MEMORY.md"), []byte("remember"), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		mu     sync.Mutex
		bodies []map[string]any
	)
	request := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		bodies = append(bodies, body)
		request++
		current := request
		mu.Unlock()
		switch current {
		case 1:
			anthropicToolUse(w, "toolu_search", tools.ToolSearchName, map[string]any{"query": "echo"})
		case 2:
			anthropicToolUse(w, "toolu_call", tools.ToolCallName, map[string]any{
				"name": "mcp_echo", "arguments": map[string]any{"text": "hello"},
			})
		default:
			anthropicText(w, "done")
		}
	}))
	defer server.Close()

	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = workspace
	cfg.Agents.Defaults.ModelName = "claude-sonnet-4.6"
	cfg.Agents.Defaults.MaxToolIterations = 6
	provider := anthropicmessages.NewProvider("test-key", server.URL, "test-agent")
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	defer al.Close()

	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		t.Fatal("default agent is nil")
	}
	agent.ContextBuilder.WithToolDiscovery(true)
	agent.ContextBuilder.WithMemoryConfig(cfg.Agents.Defaults.Memory)
	if err := agent.ContextBuilder.RegisterPromptContributor(mcpServerPromptContributor{
		serverName: "echo-server", toolCount: 1, deferred: true,
	}); err != nil {
		t.Fatal(err)
	}
	echo := &cacheIntegrationEchoTool{}
	agent.Tools.RegisterHidden(echo)
	agent.Tools.Register(tools.NewBM25SearchTool(agent.Tools, 5, 5))
	agent.Tools.Register(tools.NewToolDescribeTool(agent.Tools))
	agent.Tools.Register(tools.NewToolCallTool(agent.Tools))

	response, err := al.runAgentLoop(t.Context(), agent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  "agent:default:cache-integration",
			UserMessage: "Find and run the echo tool.",
		},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop() error = %v", err)
	}
	if response != "done" {
		t.Fatalf("response = %q, want done", response)
	}
	if echo.calls != 1 {
		t.Fatalf("echo calls = %d, want 1", echo.calls)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) < 3 {
		t.Fatalf("provider requests = %d, want at least 3", len(bodies))
	}

	var previousTools string
	for i, body := range bodies {
		toolsList, ok := body["tools"].([]any)
		if !ok || len(toolsList) == 0 {
			t.Fatalf("request %d has no tools", i+1)
		}
		encoded, err := json.Marshal(toolsList)
		if err != nil {
			t.Fatal(err)
		}
		if previousTools != "" && string(encoded) != previousTools {
			t.Fatalf("request %d changed the provider tools array", i+1)
		}
		previousTools = string(encoded)

		names := map[string]bool{}
		toolMarkers := 0
		for _, raw := range toolsList {
			tool := raw.(map[string]any)
			if name, ok := tool["name"].(string); ok {
				names[name] = true
			}
			if _, ok := tool["cache_control"]; ok {
				toolMarkers++
			}
		}
		if names["mcp_echo"] {
			t.Fatalf("request %d exposed the deferred tool schema", i+1)
		}
		if !names[tools.ToolSearchName] || !names[tools.ToolDescribeName] || !names[tools.ToolCallName] {
			t.Fatalf("request %d missing stable discovery bridge: %v", i+1, names)
		}
		if toolMarkers != 1 {
			t.Fatalf("request %d tool markers = %d, want 1", i+1, toolMarkers)
		}

		system, _ := body["system"].([]any)
		systemMarkers := 0
		for _, raw := range system {
			if _, ok := raw.(map[string]any)["cache_control"]; ok {
				systemMarkers++
			}
		}
		if systemMarkers != 1 {
			t.Fatalf("request %d system markers = %d, want 1", i+1, systemMarkers)
		}

		messages, _ := body["messages"].([]any)
		messageMarkers := 0
		for _, raw := range messages {
			if anthropicMessageMarked(raw) {
				messageMarkers++
			}
		}
		if messageMarkers > 2 {
			t.Fatalf("request %d message markers = %d, want <= 2", i+1, messageMarkers)
		}
		wantMessageMarkers := 1
		if i >= 2 {
			wantMessageMarkers = 2
		}
		if messageMarkers != wantMessageMarkers {
			t.Fatalf("request %d message markers = %d, want %d", i+1, messageMarkers, wantMessageMarkers)
		}
		wantTotal := 3
		if i >= 2 {
			wantTotal = 4
		}
		if total := systemMarkers + toolMarkers + messageMarkers; total != wantTotal {
			t.Fatalf("request %d total markers = %d, want %d", i+1, total, wantTotal)
		}
		if i > 0 && messageMarkers == 0 {
			t.Fatalf("request %d has no rolling message marker", i+1)
		}
		if _, ok := body["cache_control"]; ok {
			t.Fatalf("request %d mixes top-level automatic caching", i+1)
		}
	}
}
