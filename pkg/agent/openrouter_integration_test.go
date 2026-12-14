package agent

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/providers"
	"github.com/sipeed/picoclaw/pkg/tools"
)

func openRouterToolCallResponse(id, name, arguments string) map[string]any {
	return map[string]any{
		"id":      "chatcmpl-" + id,
		"object":  "chat.completion",
		"created": 0,
		"model":   "~z-ai/glm-latest:free",
		"choices": []any{map[string]any{
			"index": 0,
			"message": map[string]any{
				"role":    "assistant",
				"content": nil,
				"tool_calls": []any{map[string]any{
					"id":   id,
					"type": "function",
					"function": map[string]any{
						"name":      name,
						"arguments": arguments,
					},
				}},
			},
			"finish_reason": "tool_calls",
		}},
		"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110},
	}
}

func openRouterTextResponse(text string) map[string]any {
	return map[string]any{
		"id":      "chatcmpl-done",
		"object":  "chat.completion",
		"created": 0,
		"model":   "~z-ai/glm-latest:free",
		"choices": []any{map[string]any{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": text},
			"finish_reason": "stop",
		}},
		"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 5, "total_tokens": 105},
	}
}

// TestOpenRouterWireStableToolBridge runs the OpenRouter provider against a
// local OpenAI-compatible server using exactly ~z-ai/glm-latest:free. It does
// not call the live model; it verifies the provider wire path, model id and
// stable tools array used by the live OpenRouter e2e test.
func TestOpenRouterWireStableToolBridge(t *testing.T) {
	var (
		mu      sync.Mutex
		bodies  []map[string]any
		request int
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		bodies = append(bodies, body)
		request++
		current := request
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch current {
		case 1:
			_ = json.NewEncoder(w).Encode(openRouterToolCallResponse(
				"call_search", tools.ToolSearchName, `{"query":"echo"}`,
			))
		case 2:
			_ = json.NewEncoder(w).Encode(openRouterToolCallResponse(
				"call_tool", tools.ToolCallName,
				`{"name":"mcp_echo","arguments":{"text":"hello from openrouter wire"}}`,
			))
		default:
			_ = json.NewEncoder(w).Encode(openRouterTextResponse("done"))
		}
	}))
	defer server.Close()

	modelCfg := &config.ModelConfig{
		ModelName: "e2e-openrouter-wire",
		Provider:  "openrouter",
		Model:     "~z-ai/glm-latest:free",
		APIBase:   server.URL,
	}
	modelCfg.SetAPIKey("test-key")
	provider, modelID, err := providers.CreateProviderFromConfig(modelCfg)
	if err != nil {
		t.Fatalf("CreateProviderFromConfig() error = %v", err)
	}
	if modelID != "~z-ai/glm-latest:free" {
		t.Fatalf("resolved model = %q, want ~z-ai/glm-latest:free", modelID)
	}

	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()
	cfg.Agents.Defaults.ModelName = "~z-ai/glm-latest:free"
	cfg.Agents.Defaults.Provider = "openrouter"
	cfg.Agents.Defaults.MaxToolIterations = 6
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	defer al.Close()

	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		t.Fatal("default agent is nil")
	}
	agent.ContextBuilder.WithToolDiscovery(true)
	echo := &cacheIntegrationEchoTool{}
	agent.Tools.RegisterHidden(echo)
	agent.Tools.Register(tools.NewBM25SearchTool(agent.Tools, 5, 5))
	agent.Tools.Register(tools.NewToolCallTool(agent.Tools))

	response, err := al.runAgentLoop(t.Context(), agent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  "agent:default:openrouter-wire",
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
	var previous string
	for i, body := range bodies {
		if body["model"] != "~z-ai/glm-latest:free" {
			t.Fatalf("request %d model = %v, want ~z-ai/glm-latest:free", i+1, body["model"])
		}
		toolList, ok := body["tools"].([]any)
		if !ok || len(toolList) == 0 {
			t.Fatalf("request %d has no tools", i+1)
		}
		encoded, err := json.Marshal(toolList)
		if err != nil {
			t.Fatal(err)
		}
		if previous != "" && string(encoded) != previous {
			t.Fatalf("request %d changed the tools array", i+1)
		}
		previous = string(encoded)
		if !json.Valid(encoded) {
			t.Fatalf("request %d tools are invalid JSON", i+1)
		}
		names := map[string]bool{}
		for _, raw := range toolList {
			tool := raw.(map[string]any)
			fn := tool["function"].(map[string]any)
			names[fn["name"].(string)] = true
		}
		if names["mcp_echo"] {
			t.Fatalf("request %d exposed the deferred tool schema", i+1)
		}
		if !names[tools.ToolSearchName] || !names[tools.ToolCallName] {
			t.Fatalf("request %d missing the stable discovery bridge: %v", i+1, names)
		}
	}
}
