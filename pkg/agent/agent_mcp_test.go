//go:build !no_mcp

// PicoClaw - Ultra-lightweight personal AI agent
// Inspired by and based on nanobot: https://github.com/HKUDS/nanobot
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package agent

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/mcp"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	agenttools "github.com/afjcjsbx/picoclaw/pkg/tools"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestMCPRuntimeResetClearsState(t *testing.T) {
	var rt mcpRuntime
	manager := mcp.NewManager()
	rt.setManager(manager, "stale-signature")
	rt.setInitErr(errors.New("stale init error"))
	rt.initOnce.Do(func() {})

	got := rt.reset()
	if got != manager {
		t.Fatalf("reset() manager = %p, want %p", got, manager)
	}
	if rt.manager != nil {
		t.Fatal("expected manager to be cleared after reset")
	}
	if err := rt.getInitErr(); err != nil {
		t.Fatalf("getInitErr() = %v, want nil", err)
	}
	if rt.matchesSignature("stale-signature") {
		t.Fatal("expected signature to be cleared after reset")
	}

	reran := false
	rt.initOnce.Do(func() { reran = true })
	if !reran {
		t.Fatal("expected initOnce to be reset")
	}
}

func TestReloadProviderAndConfig_ResetsMCPRuntime(t *testing.T) {
	al, cfg, _, _, cleanup := newTestAgentLoop(t)
	defer cleanup()
	defer al.Close()

	manager := mcp.NewManager()
	al.mcp.setManager(manager, "stale-signature")
	al.mcp.setInitErr(errors.New("stale init error"))
	al.mcp.initOnce.Do(func() {})

	if al.mcp.manager == nil {
		t.Fatal("expected MCP manager to exist before reload")
	}

	if err := al.ReloadProviderAndConfig(context.Background(), &mockProvider{}, cfg); err != nil {
		t.Fatalf("ReloadProviderAndConfig() error = %v", err)
	}

	if al.mcp.manager != nil {
		t.Fatal("expected MCP manager to be cleared when reloaded config has MCP disabled")
	}
	if err := al.mcp.getInitErr(); err != nil {
		t.Fatalf("getInitErr() = %v, want nil", err)
	}

	reran := false
	al.mcp.initOnce.Do(func() { reran = true })
	if !reran {
		t.Fatal("expected MCP initOnce to be reset after reload")
	}
}

func TestReloadProviderAndConfig_ReusesMCPManagerWhenConnectionsUnchanged(t *testing.T) {
	al, cfg, _, provider, cleanup := newTestAgentLoop(t)
	defer cleanup()
	defer al.Close()

	cfg.Tools.MCP = config.MCPConfig{
		ToolConfig: config.ToolConfig{Enabled: true},
		Servers: map[string]config.MCPServerConfig{
			"remote": {
				Enabled: true,
				Type:    "http",
				URL:     "https://example.invalid/mcp",
			},
		},
	}

	mcpCfg := filterMCPConfigServers(cfg.Tools.MCP, al.registry.allowedMCPServers())
	signature := mcpConnectionSignature(cfg, mcpCfg, cfg.WorkspacePath())
	manager := mcp.NewManager()
	al.mcp.setManager(manager, signature)

	if err := al.ReloadProviderAndConfig(context.Background(), provider, cfg); err != nil {
		t.Fatalf("ReloadProviderAndConfig() error = %v", err)
	}

	if got := al.mcp.getManager(); got != manager {
		t.Fatalf("MCP manager = %p, want the existing manager %p", got, manager)
	}
	if manager.IsClosed() {
		t.Fatal("reused MCP manager was closed")
	}
}

func TestMCPConnectionSignatureIgnoresRegistrationOnlyChanges(t *testing.T) {
	cfg := &config.Config{}
	workspace := "/tmp/workspace"
	newMCPConfig := func() config.MCPConfig {
		return config.MCPConfig{
			ToolConfig: config.ToolConfig{Enabled: true},
			Servers: map[string]config.MCPServerConfig{
				"github": {
					Enabled: true,
					Type:    "stdio",
					Command: "/opt/github-mcp-server",
					Args:    []string{"stdio"},
					Env:     map[string]string{"TOKEN": "one"},
				},
			},
		}
	}

	base := mcpConnectionSignature(cfg, newMCPConfig(), workspace)
	if base == "" {
		t.Fatal("expected a non-empty signature")
	}

	deferred := true
	registrationOnly := newMCPConfig()
	registrationOnly.Discovery = config.ToolDiscoveryConfig{Enabled: true}
	registrationOnly.MaxInlineTextChars = 4096
	server := registrationOnly.Servers["github"]
	server.Deferred = &deferred
	server.AllowTools = []string{"search"}
	server.ExcludeTools = []string{"delete"}
	server.SupportsParallelToolCalls = true
	registrationOnly.Servers["github"] = server
	if got := mcpConnectionSignature(cfg, registrationOnly, workspace); got != base {
		t.Fatal("registration-only changes must not require reconnecting MCP servers")
	}

	connectionChanged := newMCPConfig()
	server = connectionChanged.Servers["github"]
	server.Command = "/opt/other-mcp-server"
	connectionChanged.Servers["github"] = server
	if got := mcpConnectionSignature(cfg, connectionChanged, workspace); got == base {
		t.Fatal("command change must invalidate the MCP connection signature")
	}

	for name, mutate := range map[string]func(*config.MCPServerConfig){
		"isolation_image":      func(s *config.MCPServerConfig) { s.IsolationImage = "node:22" },
		"lazy":                 func(s *config.MCPServerConfig) { s.Lazy = true },
		"idle_timeout_seconds": func(s *config.MCPServerConfig) { s.IdleTimeoutSeconds = 60 },
	} {
		lazyChanged := newMCPConfig()
		server = lazyChanged.Servers["github"]
		mutate(&server)
		lazyChanged.Servers["github"] = server
		if got := mcpConnectionSignature(cfg, lazyChanged, workspace); got == base {
			t.Fatalf("%s change must invalidate the MCP connection signature", name)
		}
	}

	isolationChanged := *cfg
	isolationChanged.Isolation.Enabled = true
	if got := mcpConnectionSignature(&isolationChanged, newMCPConfig(), workspace); got == base {
		t.Fatal("isolation change must invalidate the MCP connection signature")
	}
}

func TestRegisterMCPServerPromptContributorUsesActualRegisteredToolCount(t *testing.T) {
	cb := NewContextBuilder(t.TempDir())
	agent := &AgentInstance{ContextBuilder: cb}

	registerMCPServerPromptContributor("research", agent, "github", 0, false)
	messages := cb.BuildMessagesFromPrompt(PromptBuildRequest{CurrentMessage: "hello"})
	if prompt := messages[0].Content; strings.Contains(prompt, "MCP server `github`") {
		t.Fatalf("expected no MCP prompt when no tools were registered, got %q", prompt)
	}

	registerMCPServerPromptContributor("research", agent, "github", 2, false)
	messages = cb.BuildMessagesFromPrompt(PromptBuildRequest{CurrentMessage: "hello"})
	prompt := messages[0].Content
	if !strings.Contains(prompt, "MCP server `github` is connected") {
		t.Fatalf("expected MCP prompt for registered tools, got %q", prompt)
	}
	if !strings.Contains(prompt, "It contributes 2 tool(s)") {
		t.Fatalf("expected actual registered tool count in prompt, got %q", prompt)
	}
}

func TestToolRegistryIncludesReportsOnlyRegisteredTools(t *testing.T) {
	registry := agenttools.NewToolRegistry()
	registry.SetAllowlist([]string{"mcp_github_search"})

	registry.RegisterHidden(&allowlistTestTool{name: "mcp_github_search"})
	registry.RegisterHidden(&allowlistTestTool{name: "mcp_github_create_issue"})

	if !toolRegistryIncludes(registry, "mcp_github_search") {
		t.Fatal("expected hidden registered MCP tool to be included")
	}
	if toolRegistryIncludes(registry, "mcp_github_create_issue") {
		t.Fatal("blocked MCP tool should not be included")
	}
}

func TestFilterMCPConfigServersCaseInsensitivePreservesOriginalKeys(t *testing.T) {
	mcpCfg := config.MCPConfig{
		Servers: map[string]config.MCPServerConfig{
			"GitHub":     {Enabled: true},
			"filesystem": {Enabled: true},
			"Slack":      {Enabled: true},
		},
	}
	allowed := map[string]struct{}{
		"github":     {},
		"FILESYSTEM": {},
	}

	filtered := filterMCPConfigServers(mcpCfg, allowed)

	if len(filtered.Servers) != 2 {
		t.Fatalf("filtered.Servers = %v, want 2 entries", filtered.Servers)
	}
	if _, ok := filtered.Servers["GitHub"]; !ok {
		t.Fatal("expected original GitHub config key to be preserved")
	}
	if _, ok := filtered.Servers["filesystem"]; !ok {
		t.Fatal("expected filesystem config key to be preserved")
	}
	if _, ok := filtered.Servers["github"]; ok {
		t.Fatal("did not expect normalized github key to replace original config key")
	}
	if _, ok := filtered.Servers["Slack"]; ok {
		t.Fatal("did not expect unallowed Slack server")
	}
}

func TestAgentHasDiscoverableMCPServers(t *testing.T) {
	deferredFalse := false
	cfg := &config.Config{
		Tools: config.ToolsConfig{
			MCP: config.MCPConfig{
				ToolConfig: config.ToolConfig{Enabled: true},
				Discovery: config.ToolDiscoveryConfig{
					Enabled: true,
				},
				Servers: map[string]config.MCPServerConfig{
					"github":     {Enabled: true},
					"filesystem": {Enabled: true, Deferred: &deferredFalse},
				},
			},
		},
	}

	tests := []struct {
		name    string
		allowed map[string]struct{}
		want    bool
	}{
		{
			name: "nil allowlist includes discoverable enabled server",
			want: true,
		},
		{
			name:    "empty allowlist denies all servers",
			allowed: map[string]struct{}{},
			want:    false,
		},
		{
			name: "selected server discoverable",
			allowed: map[string]struct{}{
				"github": {},
			},
			want: true,
		},
		{
			name: "selected server opted out of discovery",
			allowed: map[string]struct{}{
				"filesystem": {},
			},
			want: false,
		},
		{
			name: "unknown allowlist server matches nothing",
			allowed: map[string]struct{}{
				"slack": {},
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := agentHasDiscoverableMCPServers(cfg, tt.allowed); got != tt.want {
				t.Fatalf("agentHasDiscoverableMCPServers() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEnsureMCPInitialized_LoadFailureSetsInitErr(t *testing.T) {
	al, cfg, _, _, cleanup := newTestAgentLoop(t)
	defer cleanup()
	defer al.Close()

	cfg.Tools = config.ToolsConfig{
		MCP: config.MCPConfig{
			ToolConfig: config.ToolConfig{Enabled: true},
			Servers: map[string]config.MCPServerConfig{
				"broken": {
					Enabled: true,
					Command: "picoclaw-command-that-does-not-exist-for-mcp-tests",
				},
			},
		},
	}

	err := al.ensureMCPInitialized(context.Background())
	if err == nil {
		t.Fatal("ensureMCPInitialized() error = nil, want load failure")
	}
	if !strings.Contains(err.Error(), "failed to load MCP servers") {
		t.Fatalf("ensureMCPInitialized() error = %q, want wrapped load failure", err.Error())
	}

	initErr := al.mcp.getInitErr()
	if initErr == nil {
		t.Fatal("getInitErr() = nil, want cached load failure")
	}
	if !strings.Contains(initErr.Error(), "failed to load MCP servers") {
		t.Fatalf("getInitErr() = %q, want wrapped load failure", initErr.Error())
	}
	if al.mcp.getManager() != nil {
		t.Fatal("expected MCP manager to remain nil after load failure")
	}

	err = al.ensureMCPInitialized(context.Background())
	if err == nil {
		t.Fatal("second ensureMCPInitialized() error = nil, want cached load failure")
	}
	if !strings.Contains(err.Error(), "failed to load MCP servers") {
		t.Fatalf("second ensureMCPInitialized() error = %q, want wrapped load failure", err.Error())
	}
}

// discoveryProbeTool is a hidden tool used to verify discovery TTL semantics.
type discoveryProbeTool struct {
	calls int32
}

func (t *discoveryProbeTool) Name() string        { return "discovery_probe" }
func (t *discoveryProbeTool) Description() string { return "hidden discovery probe tool" }

func (t *discoveryProbeTool) Parameters() map[string]any {
	return map[string]any{"type": "object"}
}

func (t *discoveryProbeTool) Execute(
	_ context.Context,
	_ map[string]any,
) *toolshared.ToolResult {
	atomic.AddInt32(&t.calls, 1)
	return toolshared.NewToolResult("probe executed")
}

// discoveryScriptProvider scripts one turn: search for a hidden tool, call it,
// then answer. It models an LLM that unlocks and immediately uses a tool.
type discoveryScriptProvider struct {
	calls int
}

func (p *discoveryScriptProvider) Chat(
	_ context.Context,
	_ []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.calls++
	switch p.calls {
	case 1:
		return &providers.LLMResponse{ToolCalls: []providers.ToolCall{{
			ID:        "call_search",
			Type:      "function",
			Name:      agenttools.ToolSearchName,
			Arguments: map[string]any{"query": "discovery_probe"},
		}}}, nil
	case 2:
		return &providers.LLMResponse{ToolCalls: []providers.ToolCall{{
			ID:   "call_probe",
			Type: "function",
			Name: agenttools.ToolCallName,
			Arguments: map[string]any{
				"name":      "discovery_probe",
				"arguments": map[string]any{},
			},
		}}}, nil
	default:
		return &providers.LLMResponse{Content: "done", ToolCalls: []providers.ToolCall{}}, nil
	}
}

func (p *discoveryScriptProvider) GetDefaultModel() string { return "discovery-script" }

// TestDiscoveryToolStableBridgeWithinDiscoveryTurn verifies that the stable
// tool_search/tool_call bridge can discover and invoke a deferred tool in the
// same conversational turn without mutating provider tool definitions.
func TestDiscoveryToolStableBridgeWithinDiscoveryTurn(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()

	probe := &discoveryProbeTool{}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &discoveryScriptProvider{})

	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected default agent")
	}
	agent.Tools.RegisterHidden(probe)
	agent.Tools.Register(agenttools.NewBM25SearchTool(agent.Tools, 1, 5))
	agent.Tools.Register(agenttools.NewToolDescribeTool(agent.Tools))
	agent.Tools.Register(agenttools.NewToolCallTool(agent.Tools))

	if _, err := al.ProcessDirect(t.Context(), "find and run the hidden tool", "session-ttl-one"); err != nil {
		t.Fatalf("ProcessDirect error = %v", err)
	}

	if got := atomic.LoadInt32(&probe.calls); got != 1 {
		t.Fatalf(
			"hidden tool executed %d times, want 1: tool_call must reach it without promotion",
			got,
		)
	}
}

func TestAgentLoopRun_DoesNotExitOnMCPInitFailure(t *testing.T) {
	al, cfg, msgBus, _, cleanup := newTestAgentLoop(t)
	defer cleanup()
	defer al.Close()

	cfg.Tools = config.ToolsConfig{
		MCP: config.MCPConfig{
			ToolConfig: config.ToolConfig{Enabled: true},
			Servers: map[string]config.MCPServerConfig{
				"broken": {
					Enabled: true,
					Command: "picoclaw-command-that-does-not-exist-for-mcp-tests",
				},
			},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runErr := make(chan error, 1)
	go func() {
		runErr <- al.Run(ctx)
	}()

	// MCP initialization fails (broken server), but the loop must keep running
	// instead of returning the error and leaving the chat without a consumer.
	select {
	case err := <-runErr:
		t.Fatalf("Run() returned before context cancel: %v", err)
	case <-time.After(300 * time.Millisecond):
	}

	// The loop must still reply to messages even though MCP is unavailable.
	msg := bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:  "telegram",
			ChatID:   "chat1",
			ChatType: "direct",
			SenderID: "user1",
		},
		Channel:  "telegram",
		ChatID:   "chat1",
		SenderID: "user1",
		Content:  "hello",
	}
	if err := msgBus.PublishInbound(context.Background(), msg); err != nil {
		t.Fatalf("PublishInbound failed: %v", err)
	}

	select {
	case outbound := <-msgBus.OutboundChan():
		if outbound.Content == "" {
			t.Fatal("empty response published after MCP init failure")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for agent reply after MCP init failure")
	}

	// Canceling the context must stop the loop cleanly.
	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run() error after cancel = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for Run() to return after cancel")
	}
}

func TestFilterMCPToolsByConfig(t *testing.T) {
	tools := []*sdkmcp.Tool{
		{Name: "search"},
		{Name: "fetch"},
		{Name: "create_issue"},
		nil,
	}

	tests := []struct {
		name string
		cfg  config.MCPServerConfig
		want []string
	}{
		{
			name: "no filters keeps all non-nil tools",
			cfg:  config.MCPServerConfig{},
			want: []string{"search", "fetch", "create_issue"},
		},
		{
			name: "allow_tools keeps only listed, case-insensitive",
			cfg:  config.MCPServerConfig{AllowTools: []string{"SEARCH"}},
			want: []string{"search"},
		},
		{
			name: "exclude_tools removes listed tools",
			cfg:  config.MCPServerConfig{ExcludeTools: []string{"fetch", "create_issue"}},
			want: []string{"search"},
		},
		{
			name: "exclude wins over allow on the same name",
			cfg: config.MCPServerConfig{
				AllowTools:   []string{"search", "fetch"},
				ExcludeTools: []string{"fetch"},
			},
			want: []string{"search"},
		},
		{
			name: "allow list matching nothing yields empty",
			cfg:  config.MCPServerConfig{AllowTools: []string{"missing"}},
			want: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := filterMCPToolsByConfig(tools, tt.cfg)
			names := make([]string, 0, len(got))
			for _, tool := range got {
				if tool == nil {
					continue
				}
				names = append(names, tool.Name)
			}
			if len(names) != len(tt.want) {
				t.Fatalf("filterMCPToolsByConfig() names = %v, want %v", names, tt.want)
			}
			for i := range names {
				if names[i] != tt.want[i] {
					t.Fatalf("filterMCPToolsByConfig() names = %v, want %v", names, tt.want)
				}
			}
		})
	}
}

func (r *mcpRuntime) setInitErr(err error) {
	r.mu.Lock()
	r.initErr = err
	r.mu.Unlock()
}
