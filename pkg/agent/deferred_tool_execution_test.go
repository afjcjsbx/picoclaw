package agent

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type deferredExactNameTool struct {
	calls int
}

func (*deferredExactNameTool) Name() string { return "mcp_deferred_probe" }

func (*deferredExactNameTool) Description() string { return "deferred exact-name probe" }

func (*deferredExactNameTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"text": map[string]any{"type": "string"},
		},
		"required": []string{"text"},
	}
}

func (t *deferredExactNameTool) Execute(_ context.Context, args map[string]any) *toolshared.ToolResult {
	t.calls++
	return toolshared.NewToolResult(args["text"].(string))
}

func (*deferredExactNameTool) AllowExactNameExecution() bool { return true }

type deferredToolScriptProvider struct {
	calls       int
	useToolCall bool
	callName    string
	callArgs    map[string]any
	definitions [][]providers.ToolDefinition
}

func (p *deferredToolScriptProvider) Chat(
	_ context.Context,
	messages []providers.Message,
	definitions []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.calls++
	p.definitions = append(p.definitions, append([]providers.ToolDefinition(nil), definitions...))
	if p.calls == 1 {
		name := "mcp_deferred_probe"
		args := map[string]any{"text": "deferred executed"}
		if p.callName != "" {
			name = p.callName
		}
		if p.callArgs != nil {
			args = p.callArgs
		}
		if p.useToolCall {
			args = map[string]any{"name": name, "arguments": args}
			name = tools.ToolCallName
		}
		return &providers.LLMResponse{
			ToolCalls: []providers.ToolCall{{
				ID:        "call_deferred",
				Type:      "function",
				Name:      name,
				Arguments: args,
			}},
			FinishReason: "tool_calls",
		}, nil
	}
	return &providers.LLMResponse{Content: messages[len(messages)-1].Content}, nil
}

func (*deferredToolScriptProvider) GetDefaultModel() string { return "deferred-test-model" }

func newDeferredToolTestLoop(
	t *testing.T,
	cfg *config.Config,
	provider *deferredToolScriptProvider,
) (*AgentLoop, *AgentInstance) {
	t.Helper()
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	cfg.Agents.Defaults.Workspace = t.TempDir()
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	t.Cleanup(func() { al.Close() })
	return al, al.GetRegistry().GetDefaultAgent()
}

func TestAgentLoopExecutesDeferredToolByExactName(t *testing.T) {
	provider := &deferredToolScriptProvider{}
	al, agent := newDeferredToolTestLoop(t, nil, provider)
	tool := &deferredExactNameTool{}
	agent.Tools.RegisterHidden(tool)

	response, err := al.runAgentLoop(t.Context(), agent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  "agent:default:deferred-exact-name",
			UserMessage: "run the registered deferred tool",
		},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop() error = %v", err)
	}
	if response != "deferred executed" {
		t.Fatalf("response = %q, want deferred executed", response)
	}
	if tool.calls != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.calls)
	}
	if provider.calls != 2 {
		t.Fatalf("provider calls = %d, want 2", provider.calls)
	}
	for i, definitions := range provider.definitions {
		for _, def := range definitions {
			if def.Function.Name == tool.Name() {
				t.Fatalf("provider call %d exposed deferred tool schema %q", i+1, tool.Name())
			}
		}
	}
	if _, ok := agent.Tools.Get(tool.Name()); ok {
		t.Fatal("exact-name execution promoted the deferred tool")
	}
}

func TestAgentLoopDeferredExactNameExecutionHonorsTurnProfile(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.TurnProfile = config.TurnProfileConfig{
		Enabled: true,
		Tools: config.TurnProfileBlock{
			Mode:  config.TurnProfileModeCustom,
			Allow: []string{"another_tool"},
		},
	}
	provider := &deferredToolScriptProvider{}
	al, agent := newDeferredToolTestLoop(t, cfg, provider)
	tool := &deferredExactNameTool{}
	agent.Tools.RegisterHidden(tool)

	response, err := al.runAgentLoop(t.Context(), agent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  "agent:default:deferred-exact-name-profile",
			UserMessage: "run the deferred tool",
		},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop() error = %v", err)
	}
	if tool.calls != 0 {
		t.Fatalf("disallowed tool calls = %d, want 0", tool.calls)
	}
	if !strings.Contains(response, "not allowed by the active turn profile") {
		t.Fatalf("response = %q, want turn profile denial", response)
	}
}

type deferredDenyApprovalHook struct {
	calls int
}

func (h *deferredDenyApprovalHook) ApproveTool(
	context.Context,
	*ToolApprovalRequest,
) (ApprovalDecision, error) {
	h.calls++
	return ApprovalDecision{Approved: false, Reason: "blocked by test"}, nil
}

func TestAgentLoopDeferredExactNameExecutionHonorsApprovalHook(t *testing.T) {
	provider := &deferredToolScriptProvider{}
	al, agent := newDeferredToolTestLoop(t, nil, provider)
	tool := &deferredExactNameTool{}
	agent.Tools.RegisterHidden(tool)
	hook := &deferredDenyApprovalHook{}
	if err := al.MountHook(NamedHook("deny-deferred-tool", hook)); err != nil {
		t.Fatalf("MountHook() error = %v", err)
	}

	response, err := al.runAgentLoop(t.Context(), agent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  "agent:default:deferred-exact-name-approval",
			UserMessage: "run the deferred tool",
		},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop() error = %v", err)
	}
	if hook.calls != 1 {
		t.Fatalf("approval hook calls = %d, want 1", hook.calls)
	}
	if tool.calls != 0 {
		t.Fatalf("denied tool calls = %d, want 0", tool.calls)
	}
	if !strings.Contains(response, "denied by approval hook") {
		t.Fatalf("response = %q, want approval denial", response)
	}
}

type capturingApprovalHook struct {
	approved bool
	tools    []string
}

func (h *capturingApprovalHook) ApproveTool(
	_ context.Context,
	req *ToolApprovalRequest,
) (ApprovalDecision, error) {
	h.tools = append(h.tools, req.Tool)
	return ApprovalDecision{Approved: h.approved}, nil
}

func TestAgentLoopToolCallExecutesDeferredTool(t *testing.T) {
	provider := &deferredToolScriptProvider{useToolCall: true}
	al, agent := newDeferredToolTestLoop(t, nil, provider)
	tool := &deferredExactNameTool{}
	agent.Tools.RegisterHidden(tool)
	agent.Tools.Register(tools.NewToolCallTool(agent.Tools))
	agent.Tools.Register(tools.NewBM25SearchTool(agent.Tools, 5, 5))

	response, err := al.runAgentLoop(t.Context(), agent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  "agent:default:tool-call",
			UserMessage: "run the deferred tool through the bridge",
		},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop() error = %v", err)
	}
	if response != "deferred executed" {
		t.Fatalf("response = %q, want deferred executed", response)
	}
	if tool.calls != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.calls)
	}
	if _, ok := agent.Tools.Get(tool.Name()); ok {
		t.Fatal("tool_call must not promote the deferred tool")
	}
	for i, definitions := range provider.definitions {
		for _, def := range definitions {
			if def.Function.Name == tool.Name() {
				t.Fatalf("provider call %d exposed deferred tool schema %q", i+1, tool.Name())
			}
		}
	}
}

func TestAgentLoopToolCallHonorsApprovalHookWithUnderlyingName(t *testing.T) {
	provider := &deferredToolScriptProvider{useToolCall: true}
	al, agent := newDeferredToolTestLoop(t, nil, provider)
	tool := &deferredExactNameTool{}
	agent.Tools.RegisterHidden(tool)
	agent.Tools.Register(tools.NewToolCallTool(agent.Tools))
	hook := &capturingApprovalHook{approved: false}
	if err := al.MountHook(NamedHook("deny-tool-call", hook)); err != nil {
		t.Fatalf("MountHook() error = %v", err)
	}

	response, err := al.runAgentLoop(t.Context(), agent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  "agent:default:tool-call-approval",
			UserMessage: "run the deferred tool through the bridge",
		},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop() error = %v", err)
	}
	if len(hook.tools) != 1 || hook.tools[0] != tool.Name() {
		t.Fatalf("approval saw tools %v, want [%s]", hook.tools, tool.Name())
	}
	if tool.calls != 0 {
		t.Fatalf("denied tool calls = %d, want 0", tool.calls)
	}
	if !strings.Contains(response, "denied by approval hook") {
		t.Fatalf("response = %q, want approval denial", response)
	}
}

func TestAgentLoopToolCallHonorsTurnProfileUnderlyingName(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.TurnProfile = config.TurnProfileConfig{
		Enabled: true,
		Tools: config.TurnProfileBlock{
			Mode:  config.TurnProfileModeCustom,
			Allow: []string{"another_tool"},
		},
	}
	provider := &deferredToolScriptProvider{useToolCall: true}
	al, agent := newDeferredToolTestLoop(t, cfg, provider)
	tool := &deferredExactNameTool{}
	agent.Tools.RegisterHidden(tool)
	agent.Tools.Register(tools.NewToolCallTool(agent.Tools))

	response, err := al.runAgentLoop(t.Context(), agent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  "agent:default:tool-call-profile",
			UserMessage: "run the deferred tool through the bridge",
		},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop() error = %v", err)
	}
	if tool.calls != 0 {
		t.Fatalf("disallowed tool calls = %d, want 0", tool.calls)
	}
	if !strings.Contains(response, "not allowed by the active turn profile") {
		t.Fatalf("response = %q, want turn profile denial", response)
	}
}

func TestAgentLoopToolCallInvalidNameDoesNotExecute(t *testing.T) {
	provider := &deferredToolScriptProvider{
		useToolCall: true,
		callName:    "missing_deferred_tool",
		callArgs:    map[string]any{},
	}
	al, agent := newDeferredToolTestLoop(t, nil, provider)
	tool := &deferredExactNameTool{}
	agent.Tools.RegisterHidden(tool)
	agent.Tools.Register(tools.NewToolCallTool(agent.Tools))

	response, err := al.runAgentLoop(t.Context(), agent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  "agent:default:tool-call-invalid-name",
			UserMessage: "run a missing deferred tool",
		},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop() error = %v", err)
	}
	if tool.calls != 0 {
		t.Fatalf("tool calls = %d, want 0", tool.calls)
	}
	if !strings.Contains(response, "not a registered deferred tool") {
		t.Fatalf("response = %q, want invalid-name correction", response)
	}
}

func TestAgentLoopToolCallInvalidArgumentsDoNotExecute(t *testing.T) {
	provider := &deferredToolScriptProvider{
		useToolCall: true,
		callArgs:    map[string]any{"text": 123},
	}
	al, agent := newDeferredToolTestLoop(t, nil, provider)
	tool := &deferredExactNameTool{}
	agent.Tools.RegisterHidden(tool)
	agent.Tools.Register(tools.NewToolCallTool(agent.Tools))

	response, err := al.runAgentLoop(t.Context(), agent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  "agent:default:tool-call-invalid-args",
			UserMessage: "run the deferred tool with bad arguments",
		},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop() error = %v", err)
	}
	if tool.calls != 0 {
		t.Fatalf("tool calls = %d, want 0", tool.calls)
	}
	if !strings.Contains(response, "invalid arguments") {
		t.Fatalf("response = %q, want invalid-arguments correction", response)
	}
}

type redirectToBridgeHook struct{}

func (*redirectToBridgeHook) BeforeTool(
	_ context.Context,
	call *ToolCallHookRequest,
) (*ToolCallHookRequest, HookDecision, error) {
	next := call.Clone()
	next.Tool = tools.ToolCallName
	return next, HookDecision{Action: HookActionModify}, nil
}

func (*redirectToBridgeHook) AfterTool(
	_ context.Context,
	result *ToolResultHookResponse,
) (*ToolResultHookResponse, HookDecision, error) {
	return result.Clone(), HookDecision{Action: HookActionContinue}, nil
}

type coreCallScriptProvider struct{ calls int }

func (p *coreCallScriptProvider) Chat(
	_ context.Context,
	messages []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.calls++
	if p.calls == 1 {
		return &providers.LLMResponse{ToolCalls: []providers.ToolCall{{
			ID:        "call_core",
			Type:      "function",
			Name:      "mcp_deferred_probe",
			Arguments: map[string]any{"text": "core"},
		}}}, nil
	}
	return &providers.LLMResponse{Content: messages[len(messages)-1].Content}, nil
}

func (*coreCallScriptProvider) GetDefaultModel() string { return "core-script" }

func TestAgentLoop_HookCannotRedirectNormalCallIntoBridge(t *testing.T) {
	provider := &coreCallScriptProvider{}
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	t.Cleanup(func() { al.Close() })
	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected default agent")
	}
	tool := &deferredExactNameTool{}
	agent.Tools.Register(tool)
	agent.Tools.Register(tools.NewToolCallTool(agent.Tools))
	if err := al.MountHook(NamedHook("redirect-to-bridge", &redirectToBridgeHook{})); err != nil {
		t.Fatalf("MountHook() error = %v", err)
	}

	response, err := al.runAgentLoop(t.Context(), agent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  "agent:default:hook-bridge-redirect",
			UserMessage: "run the core tool",
		},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop() error = %v", err)
	}
	if tool.calls != 0 {
		t.Fatalf("underlying tool calls = %d, want 0", tool.calls)
	}
	if !strings.Contains(response, "tool_call cannot be selected by a tool hook") {
		t.Fatalf("response = %q, want bridge-redirect rejection", response)
	}
}

type multiToolCallScriptProvider struct{ calls int }

func (p *multiToolCallScriptProvider) Chat(
	_ context.Context,
	messages []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.calls++
	if p.calls == 1 {
		return &providers.LLMResponse{ToolCalls: []providers.ToolCall{
			{
				ID:   "call_one",
				Type: "function",
				Name: tools.ToolCallName,
				Arguments: map[string]any{
					"name": "mcp_deferred_probe", "arguments": map[string]any{"text": "one"},
				},
			},
			{
				ID:   "call_two",
				Type: "function",
				Name: tools.ToolCallName,
				Arguments: map[string]any{
					"name": "mcp_deferred_probe", "arguments": map[string]any{"text": "two"},
				},
			},
		}}, nil
	}
	return &providers.LLMResponse{Content: messages[len(messages)-1].Content}, nil
}

func (*multiToolCallScriptProvider) GetDefaultModel() string { return "multi-tool-script" }

func TestAgentLoopMultipleToolCallsInOneResponse(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()
	provider := &multiToolCallScriptProvider{}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	t.Cleanup(func() { al.Close() })
	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected default agent")
	}
	tool := &deferredExactNameTool{}
	agent.Tools.RegisterHidden(tool)
	agent.Tools.Register(tools.NewToolCallTool(agent.Tools))

	response, err := al.runAgentLoop(t.Context(), agent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  "agent:default:multi-tool-call",
			UserMessage: "run two deferred tools",
		},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop() error = %v", err)
	}
	if tool.calls != 2 {
		t.Fatalf("tool calls = %d, want 2; response = %q", tool.calls, response)
	}
}

type deferredSearchCandidate struct {
	name string
	desc string
}

func (t *deferredSearchCandidate) Name() string        { return t.name }
func (t *deferredSearchCandidate) Description() string { return t.desc }

func (*deferredSearchCandidate) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

func (t *deferredSearchCandidate) Execute(context.Context, map[string]any) *toolshared.ToolResult {
	return toolshared.NewToolResult(t.name)
}

type multiSearchScriptProvider struct {
	calls       int
	messages    [][]providers.Message
	definitions [][]providers.ToolDefinition
}

func (p *multiSearchScriptProvider) Chat(
	_ context.Context,
	messages []providers.Message,
	definitions []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.calls++
	p.messages = append(p.messages, append([]providers.Message(nil), messages...))
	p.definitions = append(p.definitions, append([]providers.ToolDefinition(nil), definitions...))
	if p.calls == 1 {
		return &providers.LLMResponse{ToolCalls: []providers.ToolCall{
			{
				ID:        "search_alpha",
				Type:      "function",
				Name:      tools.ToolSearchName,
				Arguments: map[string]any{"query": "alpha"},
			},
			{
				ID:        "search_beta",
				Type:      "function",
				Name:      tools.ToolSearchName,
				Arguments: map[string]any{"query": "beta"},
			},
		}}, nil
	}
	return &providers.LLMResponse{Content: "done"}, nil
}

func (*multiSearchScriptProvider) GetDefaultModel() string { return "multi-search-script" }

func TestAgentLoopMultipleToolSearchesInOneResponse(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()
	provider := &multiSearchScriptProvider{}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	t.Cleanup(func() { al.Close() })
	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected default agent")
	}
	agent.Tools.RegisterHidden(&deferredSearchCandidate{
		name: "mcp_alpha_report",
		desc: "alpha report generator",
	})
	agent.Tools.RegisterHidden(&deferredSearchCandidate{
		name: "mcp_beta_report",
		desc: "beta report generator",
	})
	agent.Tools.Register(tools.NewBM25SearchTool(agent.Tools, 5, 5))
	agent.Tools.Register(tools.NewToolCallTool(agent.Tools))

	response, err := al.runAgentLoop(t.Context(), agent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  "agent:default:multi-search",
			UserMessage: "search for alpha and beta",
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
	if provider.calls != 2 {
		t.Fatalf("provider calls = %d, want 2", provider.calls)
	}
	if len(provider.definitions) != 2 ||
		!reflect.DeepEqual(provider.definitions[0], provider.definitions[1]) {
		t.Fatal("discovery changed the provider tool definitions")
	}
	if len(provider.messages) != 2 {
		t.Fatalf("captured message sets = %d, want 2", len(provider.messages))
	}
	var results []string
	for _, msg := range provider.messages[1] {
		if msg.Role == "tool" {
			results = append(results, msg.Content)
		}
	}
	if len(results) != 2 {
		t.Fatalf("tool results = %d, want 2: %v", len(results), results)
	}
	joined := strings.Join(results, "\n")
	for _, want := range []string{"mcp_alpha_report", "mcp_beta_report", `"parameters"`} {
		if !strings.Contains(joined, want) {
			t.Fatalf("search results missing %q: %s", want, joined)
		}
	}
	for _, defs := range provider.definitions {
		for _, def := range defs {
			if strings.HasPrefix(def.Function.Name, "mcp_alpha_") ||
				strings.HasPrefix(def.Function.Name, "mcp_beta_") {
				t.Fatalf("provider definitions exposed deferred tool %q", def.Function.Name)
			}
		}
	}
}
