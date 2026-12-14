package agent

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/providers"
	"github.com/sipeed/picoclaw/pkg/tools"
	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

// cacheRecordingProvider records the model-facing tool array of every call while
// delegating the actual request to a live provider.
type cacheRecordingProvider struct {
	inner providers.LLMProvider

	mu        sync.Mutex
	toolBytes []string
	models    []string
}

func (p *cacheRecordingProvider) Chat(
	ctx context.Context,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	options map[string]any,
) (*providers.LLMResponse, error) {
	encoded, _ := json.Marshal(tools)
	p.mu.Lock()
	p.toolBytes = append(p.toolBytes, string(encoded))
	p.models = append(p.models, model)
	p.mu.Unlock()
	return p.inner.Chat(ctx, messages, tools, model, options)
}

func (p *cacheRecordingProvider) GetDefaultModel() string {
	return p.inner.GetDefaultModel()
}

type openCodeGoEchoTool struct {
	calls int
}

func (*openCodeGoEchoTool) Name() string { return "mcp_echo" }
func (*openCodeGoEchoTool) Description() string {
	return "Echo text back to the caller. Use this for end-to-end tool discovery verification."
}

func (*openCodeGoEchoTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"text": map[string]any{"type": "string", "description": "Text to echo."},
		},
		"required": []string{"text"},
	}
}

func (t *openCodeGoEchoTool) Execute(_ context.Context, args map[string]any) *toolshared.ToolResult {
	t.calls++
	text, _ := args["text"].(string)
	return toolshared.NewToolResult("echo: " + text)
}

// TestOpenCodeGoGLM53FlashDeferredToolE2E is a live end-to-end test. Set
// PICOCLAW_E2E_OPENCODE_GO_KEY to run it; it is skipped in normal CI.
//
// The test deliberately uses only the OpenCode Go provider and the
// glm-5.3-flash model.
func TestOpenCodeGoGLM53FlashDeferredToolE2E(t *testing.T) {
	apiKey := strings.TrimSpace(os.Getenv("PICOCLAW_E2E_OPENCODE_GO_KEY"))
	if apiKey == "" {
		t.Skip("set PICOCLAW_E2E_OPENCODE_GO_KEY to run the live OpenCode Go e2e test")
	}

	modelCfg := &config.ModelConfig{
		ModelName: "e2e-opencode-go",
		Provider:  "opencode-go",
		Model:     "glm-5.3-flash",
	}
	modelCfg.SetAPIKey(apiKey)
	liveProvider, modelID, err := providers.CreateProviderFromConfig(modelCfg)
	if err != nil {
		t.Fatalf("CreateProviderFromConfig() error = %v", err)
	}
	defer func() {
		if closer, ok := liveProvider.(interface{ Close() }); ok {
			closer.Close()
		}
	}()
	if modelID != "glm-5.3-flash" {
		t.Fatalf("resolved model = %q, want glm-5.3-flash", modelID)
	}

	recorder := &cacheRecordingProvider{inner: liveProvider}
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()
	cfg.Agents.Defaults.ModelName = "glm-5.3-flash"
	cfg.Agents.Defaults.Provider = "opencode-go"
	cfg.Agents.Defaults.MaxToolIterations = 8
	al := NewAgentLoop(cfg, bus.NewMessageBus(), recorder)
	defer al.Close()

	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		t.Fatal("default agent is nil")
	}
	agent.ContextBuilder.WithToolDiscovery(true)
	echo := &openCodeGoEchoTool{}
	agent.Tools.RegisterHidden(echo)
	agent.Tools.Register(tools.NewBM25SearchTool(agent.Tools, 5, 5))
	agent.Tools.Register(tools.NewToolCallTool(agent.Tools))

	response, err := al.runAgentLoop(t.Context(), agent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey: "agent:default:opencode-go-e2e",
			UserMessage: "Use tool_search with the query 'echo text'. Then invoke the discovered mcp_echo tool through tool_call " +
				"with arguments {\"text\":\"hello from e2e\"}. Finally reply with the echoed text.",
		},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop() error = %v", err)
	}
	if echo.calls != 1 {
		t.Fatalf("echo calls = %d, want 1; response = %q", echo.calls, response)
	}
	if !strings.Contains(response, "hello from e2e") {
		t.Fatalf("response = %q, want echoed text", response)
	}

	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	if len(recorder.toolBytes) < 2 {
		t.Fatalf("provider calls = %d, want at least 2", len(recorder.toolBytes))
	}
	for i, encoded := range recorder.toolBytes {
		if strings.Contains(encoded, `"mcp_echo"`) {
			t.Fatalf("provider call %d exposed the deferred tool schema", i+1)
		}
		if !strings.Contains(encoded, `"tool_search"`) || !strings.Contains(encoded, `"tool_call"`) {
			t.Fatalf("provider call %d missing the stable discovery bridge", i+1)
		}
		if i > 0 && encoded != recorder.toolBytes[0] {
			t.Fatalf("provider call %d changed the tools array", i+1)
		}
	}
	for i, model := range recorder.models {
		if model != "glm-5.3-flash" {
			t.Fatalf("provider call %d used model %q, want glm-5.3-flash", i+1, model)
		}
	}
}

// TestOpenRouterGLMLatestFreeDeferredToolE2E is the OpenRouter live
// counterpart. Set PICOCLAW_E2E_OPENROUTER_KEY to run it; it is skipped in
// normal CI. It uses only the ~z-ai/glm-latest:free model.
func TestOpenRouterGLMLatestFreeDeferredToolE2E(t *testing.T) {
	apiKey := strings.TrimSpace(os.Getenv("PICOCLAW_E2E_OPENROUTER_KEY"))
	if apiKey == "" {
		t.Skip("set PICOCLAW_E2E_OPENROUTER_KEY to run the live OpenRouter e2e test")
	}

	modelCfg := &config.ModelConfig{
		ModelName: "e2e-openrouter",
		Provider:  "openrouter",
		Model:     "~z-ai/glm-latest:free",
	}
	modelCfg.SetAPIKey(apiKey)
	liveProvider, modelID, err := providers.CreateProviderFromConfig(modelCfg)
	if err != nil {
		t.Fatalf("CreateProviderFromConfig() error = %v", err)
	}
	defer func() {
		if closer, ok := liveProvider.(interface{ Close() }); ok {
			closer.Close()
		}
	}()
	if modelID != "~z-ai/glm-latest:free" {
		t.Fatalf("resolved model = %q, want ~z-ai/glm-latest:free", modelID)
	}

	recorder := &cacheRecordingProvider{inner: liveProvider}
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()
	cfg.Agents.Defaults.ModelName = "~z-ai/glm-latest:free"
	cfg.Agents.Defaults.Provider = "openrouter"
	cfg.Agents.Defaults.MaxToolIterations = 8
	// The shared free pool is frequently rate-limited; retry longer than the
	// production default so the live test can still exercise the full turn.
	cfg.Agents.Defaults.MaxLLMRetries = 8
	cfg.Agents.Defaults.LLMRetryBackoffSecs = 5
	al := NewAgentLoop(cfg, bus.NewMessageBus(), recorder)
	defer al.Close()

	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		t.Fatal("default agent is nil")
	}
	agent.ContextBuilder.WithToolDiscovery(true)
	echo := &openCodeGoEchoTool{}
	agent.Tools.RegisterHidden(echo)
	agent.Tools.Register(tools.NewBM25SearchTool(agent.Tools, 5, 5))
	agent.Tools.Register(tools.NewToolCallTool(agent.Tools))

	response, err := al.runAgentLoop(t.Context(), agent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey: "agent:default:openrouter-e2e",
			UserMessage: "Use tool_search with the query 'echo text'. Then invoke the discovered mcp_echo tool through tool_call " +
				"with arguments {\"text\":\"hello from openrouter e2e\"}. Finally reply with the echoed text.",
		},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		// The shared free pool is external and can be unavailable for the whole
		// retry budget. That is not a code failure; report it as a skip with the
		// upstream reason so the live test is not a permanent red build.
		if strings.Contains(err.Error(), "upstream_provider_shared_pool") ||
			strings.Contains(err.Error(), "temporarily rate-limited upstream") {
			t.Skipf("OpenRouter free pool unavailable for ~z-ai/glm-latest:free: %v", err)
		}
		t.Fatalf("runAgentLoop() error = %v", err)
	}
	if echo.calls != 1 {
		t.Fatalf("echo calls = %d, want 1; response = %q", echo.calls, response)
	}
	if !strings.Contains(response, "hello from openrouter e2e") {
		t.Fatalf("response = %q, want echoed text", response)
	}

	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	if len(recorder.toolBytes) < 2 {
		t.Fatalf("provider calls = %d, want at least 2", len(recorder.toolBytes))
	}
	for i, encoded := range recorder.toolBytes {
		if strings.Contains(encoded, `"mcp_echo"`) {
			t.Fatalf("provider call %d exposed the deferred tool schema", i+1)
		}
		if !strings.Contains(encoded, `"tool_search"`) || !strings.Contains(encoded, `"tool_call"`) {
			t.Fatalf("provider call %d missing the stable discovery bridge", i+1)
		}
		if i > 0 && encoded != recorder.toolBytes[0] {
			t.Fatalf("provider call %d changed the tools array", i+1)
		}
	}
	for i, model := range recorder.models {
		if model != "~z-ai/glm-latest:free" {
			t.Fatalf("provider call %d used model %q, want ~z-ai/glm-latest:free", i+1, model)
		}
	}
}
