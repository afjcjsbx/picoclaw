//go:build !no_mcp

// PicoClaw - Ultra-lightweight personal AI agent
// Inspired by and based on nanobot: https://github.com/HKUDS/nanobot
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/mcp"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
	integrationtools "github.com/afjcjsbx/picoclaw/pkg/tools/integration"
)

type mcpRuntime struct {
	initOnce  sync.Once
	mu        sync.Mutex
	manager   *mcp.Manager
	signature string
	initErr   error
	statuses  map[string]mcp.ServerStatus
}

func (r *mcpRuntime) reset() *mcp.Manager {
	r.mu.Lock()
	manager := r.manager
	r.manager = nil
	r.signature = ""
	r.initErr = nil
	r.statuses = nil
	r.initOnce = sync.Once{}
	r.mu.Unlock()
	return manager
}

func (r *mcpRuntime) setManager(manager *mcp.Manager, signature string) {
	r.mu.Lock()
	r.manager = manager
	r.signature = signature
	r.initErr = nil
	r.statuses = nil
	r.mu.Unlock()
}

// matchesSignature reports whether the current manager can serve a registry
// whose MCP connection configuration has the given signature.
func (r *mcpRuntime) matchesSignature(signature string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return signature != "" &&
		r.signature == signature &&
		r.manager != nil &&
		!r.manager.IsClosed()
}

func (r *mcpRuntime) setFailure(err error, statuses map[string]mcp.ServerStatus) {
	r.mu.Lock()
	r.initErr = err
	r.signature = ""
	r.statuses = cloneMCPStatuses(statuses)
	r.mu.Unlock()
}

func (r *mcpRuntime) getStatuses() map[string]mcp.ServerStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.manager != nil {
		return r.manager.GetServerStatuses()
	}
	return cloneMCPStatuses(r.statuses)
}

func cloneMCPStatuses(statuses map[string]mcp.ServerStatus) map[string]mcp.ServerStatus {
	if statuses == nil {
		return nil
	}
	result := make(map[string]mcp.ServerStatus, len(statuses))
	for name, status := range statuses {
		status.Tools = append([]*sdkmcp.Tool(nil), status.Tools...)
		result[name] = status
	}
	return result
}

func (r *mcpRuntime) getInitErr() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.initErr
}

func (r *mcpRuntime) takeManager() *mcp.Manager {
	r.mu.Lock()
	defer r.mu.Unlock()
	manager := r.manager
	r.manager = nil
	r.signature = ""
	return manager
}

func (r *mcpRuntime) getManager() *mcp.Manager {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.manager
}

// warnMCPInitFailure reports an MCP initialization failure without making it
// fatal: the agent can still serve turns without MCP tools.
func (al *AgentLoop) warnMCPInitFailure(err error) {
	logger.WarnCF("agent", "MCP initialization failed, continuing without MCP tools",
		map[string]any{"error": err.Error()})
}

// mcpInitializationConfig returns the MCP configuration for the current
// registry and the workspace used to resolve relative env files. The boolean
// is false when MCP is disabled or there is nothing to initialize.
func (al *AgentLoop) mcpInitializationConfig() (config.MCPConfig, string, bool) {
	if !al.cfg.Tools.IsToolEnabled("mcp") {
		return config.MCPConfig{}, "", false
	}

	if al.cfg.Tools.MCP.Servers == nil || len(al.cfg.Tools.MCP.Servers) == 0 {
		logger.WarnCF("agent", "MCP is enabled but no servers are configured, skipping MCP initialization", nil)
		return config.MCPConfig{}, "", false
	}

	mcpCfg := filterMCPConfigServers(al.cfg.Tools.MCP, al.registry.allowedMCPServers())
	if mcpCfg.Servers == nil || len(mcpCfg.Servers) == 0 {
		logger.InfoCF(
			"agent",
			"No MCP servers selected after applying per-agent mcpServers allowlists",
			nil,
		)
		return config.MCPConfig{}, "", false
	}

	findValidServer := false
	for _, serverCfg := range mcpCfg.Servers {
		// Disabled agent-switchable servers still need a manager so the
		// extension-manager tool can enable them at runtime.
		if serverCfg.Enabled || serverCfg.AgentSwitchable {
			findValidServer = true
		}
	}
	if !findValidServer {
		logger.WarnCF("agent", "MCP is enabled but no valid servers are configured, skipping MCP initialization", nil)
		return config.MCPConfig{}, "", false
	}

	workspacePath := al.cfg.WorkspacePath()
	if defaultAgent := al.registry.GetDefaultAgent(); defaultAgent != nil && defaultAgent.Workspace != "" {
		workspacePath = defaultAgent.Workspace
	}
	return mcpCfg, workspacePath, true
}

// mcpServerConnectionSignature captures only the server fields that require a
// new connection. Tool-registration settings (deferred, allow/exclude lists,
// parallel-safety, discovery) are intentionally excluded: a reload can rebuild
// the agent tool registries over the existing live connections.
type mcpServerConnectionSignature struct {
	Enabled bool   `json:"enabled"`
	Type    string `json:"type,omitempty"`
	// The fields that decide which process runs, shared with the lazy tool cache key.
	mcp.ProcessIdentity
	URL     string                 `json:"url,omitempty"`
	Headers map[string]string      `json:"headers,omitempty"`
	OAuth   *config.MCPOAuthConfig `json:"oauth,omitempty"`

	Lazy               bool `json:"lazy,omitempty"`
	IdleTimeoutSeconds int  `json:"idle_timeout_seconds,omitempty"`
}

// mcpConnectionSignature returns a stable digest of the MCP settings that
// require reconnecting server processes. An unchanged signature lets a reload
// keep the current manager and its child processes alive.
func mcpConnectionSignature(cfg *config.Config, mcpCfg config.MCPConfig, workspace string) string {
	if cfg == nil {
		return ""
	}

	servers := make(map[string]mcpServerConnectionSignature, len(mcpCfg.Servers))
	for name, server := range mcpCfg.Servers {
		servers[name] = mcpServerConnectionSignature{
			Enabled:         server.Enabled,
			Type:            server.Type,
			ProcessIdentity: mcp.ProcessIdentityOf(server),
			URL:             server.URL,
			Headers:         server.Headers,
			OAuth:           server.OAuth,

			Lazy:               server.Lazy,
			IdleTimeoutSeconds: server.IdleTimeoutSeconds,
		}
	}

	payload := struct {
		Enabled   bool                                    `json:"enabled"`
		Servers   map[string]mcpServerConnectionSignature `json:"servers"`
		Workspace string                                  `json:"workspace"`
		Isolation config.IsolationConfig                  `json:"isolation"`
	}{
		Enabled:   mcpCfg.Enabled,
		Servers:   servers,
		Workspace: workspace,
		Isolation: cfg.Isolation,
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ensureMCPInitialized loads MCP servers/tools once so both Run() and direct
// agent mode share the same initialization path.
func (al *AgentLoop) ensureMCPInitialized(ctx context.Context) error {
	mcpCfg, workspacePath, ok := al.mcpInitializationConfig()
	if !ok {
		return nil
	}

	al.mcp.initOnce.Do(func() {
		mcpManager := mcp.NewManager(
			mcp.WithRuntimeEvents(al.runtimeEvents),
			mcp.WithLazyServers(filepath.Join(config.GetHome(), "cache", "mcp")),
			mcp.WithElicitationHandler(al.handleMCPElicitation),
		)

		if err := mcpManager.LoadFromMCPConfig(ctx, mcpCfg, workspacePath); err != nil {
			wrappedErr := fmt.Errorf("failed to load MCP servers: %w", err)
			al.mcp.setFailure(wrappedErr, mcpManager.GetServerStatuses())
			logger.WarnCF("agent", "Failed to load MCP servers, MCP tools will not be available",
				map[string]any{
					"error": err.Error(),
				})
			if closeErr := mcpManager.Close(); closeErr != nil {
				logger.ErrorCF("agent", "Failed to close MCP manager",
					map[string]any{
						"error": closeErr.Error(),
					})
			}
			return
		}

		if err := al.registerMCPTools(mcpManager, mcpCfg); err != nil {
			al.mcp.setFailure(err, mcpManager.GetServerStatuses())
			logger.WarnCF("agent", "Failed to register MCP tools, MCP tools will not be available",
				map[string]any{
					"error": err.Error(),
				})
			if closeErr := mcpManager.Close(); closeErr != nil {
				logger.ErrorCF("agent", "Failed to close MCP manager",
					map[string]any{
						"error": closeErr.Error(),
					})
			}
			return
		}

		al.mcp.setManager(mcpManager, mcpConnectionSignature(al.cfg, mcpCfg, workspacePath))
	})

	return al.mcp.getInitErr()
}

// discoveryBridgeLimits resolves the configured discovery limits, applying the
// defaults shared by every bridge installation path.
func discoveryBridgeLimits(discovery config.ToolDiscoveryConfig) (ttl, limit int) {
	ttl, limit = discovery.TTL, discovery.MaxSearchResults
	if ttl <= 0 {
		ttl = 5
	}
	if limit <= 0 {
		limit = 5
	}
	return ttl, limit
}

// installDiscoveryBridges registers the stable tool_search/tool_describe/
// tool_call bridge on an agent. Startup replaces same-named MCP tools so the
// bridge always wins; late registration keeps an existing bridge and only
// fills the missing parts.
func installDiscoveryBridges(agent *AgentInstance, ttl, limit int, replace bool) {
	search := tools.NewBM25SearchTool(agent.Tools, ttl, limit)
	describe := tools.NewToolDescribeTool(agent.Tools)
	call := tools.NewToolCallTool(agent.Tools)
	if replace {
		agent.Tools.Register(search)
		agent.Tools.Register(describe)
		agent.Tools.Register(call)
		return
	}
	if _, ok := agent.Tools.Get(tools.ToolSearchName); !ok {
		_, _ = agent.Tools.RegisterUnique(search, false)
	}
	if _, ok := agent.Tools.Get(tools.ToolDescribeName); !ok {
		_, _ = agent.Tools.RegisterUnique(describe, false)
	}
	if _, ok := agent.Tools.Get(tools.ToolCallName); !ok {
		_, _ = agent.Tools.RegisterUnique(call, false)
	}
}

// registerMCPTools registers the tools exposed by mcpManager on every agent in
// the current registry. It is safe to call with an existing manager so a reload
// can rebuild agent tool registries without reconnecting MCP servers.
func (al *AgentLoop) registerMCPTools(mcpManager *mcp.Manager, mcpCfg config.MCPConfig) error {
	// Register MCP tools for all agents
	servers := mcpManager.GetServers()
	uniqueTools := 0
	totalRegistrations := 0
	agentIDs := al.registry.ListAgentIDs()
	agentCount := len(agentIDs)

	for serverName, conn := range servers {
		// Determine whether this server's tools should be deferred (hidden).
		// Per-server "deferred" field takes precedence over the global Discovery.Enabled.
		serverCfg := mcpCfg.Servers[serverName]
		// Apply the server's allow_tools/exclude_tools filters before any
		// registration so filtered-out tools never reach an agent.
		serverTools := filterMCPToolsByConfig(conn.Tools, serverCfg)
		uniqueTools += len(serverTools)
		registerAsHidden := serverCfg.EffectiveDeferred(al.cfg.Tools.MCP.Discovery.Enabled)
		registeredToolsByAgent := make(map[string]map[string]struct{}, len(agentIDs))

		for _, tool := range serverTools {
			for _, agentID := range agentIDs {
				agent, ok := al.registry.GetAgent(agentID)
				if !ok {
					continue
				}
				if !agent.AllowsMCPServer(serverName) {
					logger.DebugCF("agent", "Skipped MCP tool registration by agent mcpServers allowlist",
						map[string]any{
							"agent_id": agentID,
							"server":   serverName,
							"tool":     tool.Name,
						})
					continue
				}

				mcpTool := al.newAgentMCPTool(mcpManager, serverName, tool, serverCfg, agent.Workspace)
				toolName := mcpTool.Name()

				if registerAsHidden {
					agent.Tools.RegisterHidden(mcpTool)
				} else {
					agent.Tools.Register(mcpTool)
				}
				if !toolRegistryIncludes(agent.Tools, toolName) {
					continue
				}

				recordRegisteredMCPTool(registeredToolsByAgent, agentID, toolName)
				totalRegistrations++
				logger.DebugCF("agent", "Registered MCP tool",
					map[string]any{
						"agent_id": agentID,
						"server":   serverName,
						"tool":     tool.Name,
						"name":     toolName,
						"deferred": registerAsHidden,
					})
			}
		}

		for _, agentID := range agentIDs {
			agent, ok := al.registry.GetAgent(agentID)
			if !ok {
				continue
			}
			registerMCPServerPromptContributor(
				agentID,
				agent,
				serverName,
				len(registeredToolsByAgent[agentID]),
				registerAsHidden,
			)
		}
	}
	for _, agentID := range agentIDs {
		agent, ok := al.registry.GetAgent(agentID)
		if !ok {
			continue
		}
		al.syncMCPResourceToolsForAgent(agentID, agent, mcpManager)
	}
	logger.InfoCF("agent", "MCP tools registered successfully",
		map[string]any{
			"server_count":        len(servers),
			"unique_tools":        uniqueTools,
			"total_registrations": totalRegistrations,
			"agent_count":         agentCount,
		})

	// Initializes Discovery Tools only if enabled by configuration
	if al.cfg.Tools.MCP.Enabled && al.cfg.Tools.MCP.Discovery.Enabled {
		ttl, maxSearchResults := discoveryBridgeLimits(al.cfg.Tools.MCP.Discovery)

		logger.InfoCF("agent", "Initializing tool discovery", map[string]any{
			"ttl": ttl, "max_results": maxSearchResults,
		})

		for _, agentID := range agentIDs {
			agent, ok := al.registry.GetAgent(agentID)
			if !ok {
				continue
			}
			if !agentHasDiscoverableMCPServers(al.cfg, agent.MCPServerAllowlist) {
				continue
			}

			installDiscoveryBridges(agent, ttl, maxSearchResults, true)
		}
	}

	return nil
}

// ReconnectMCPServer re-dials one MCP server on demand. When the server had no
// live session, its tools were never registered, so they are added to every
// agent after a successful dial. A server that was already connected keeps its
// existing registrations; the manager swaps the session underneath them.
func (al *AgentLoop) ReconnectMCPServer(ctx context.Context, name string) error {
	cfg := al.GetConfig()
	if cfg == nil {
		return fmt.Errorf("agent configuration is unavailable")
	}
	if !cfg.Tools.MCP.Enabled || !cfg.Tools.IsToolEnabled("mcp") {
		return fmt.Errorf("%w: MCP integration is disabled", mcp.ErrServerDisabled)
	}

	mcpManager := al.mcp.getManager()
	if mcpManager == nil {
		return fmt.Errorf("MCP runtime is not initialized")
	}

	_, hadConnection := mcpManager.GetServer(name)
	if err := mcpManager.ReconnectServer(ctx, name); err != nil {
		return err
	}
	if hadConnection {
		for _, agentID := range al.registry.ListAgentIDs() {
			agent, ok := al.registry.GetAgent(agentID)
			if !ok {
				continue
			}
			al.syncMCPResourceToolsForAgent(agentID, agent, mcpManager)
		}
		return nil
	}
	if conn, ok := mcpManager.GetServer(name); ok {
		al.registerMCPToolsForServer(mcpManager, name, conn)
	}
	return nil
}

func (al *AgentLoop) newAgentMCPTool(
	mcpManager *mcp.Manager,
	serverName string,
	tool *sdkmcp.Tool,
	serverCfg config.MCPServerConfig,
	workspace string,
) *integrationtools.MCPTool {
	mcpTool := integrationtools.NewMCPTool(mcpManager, serverName, tool)
	mcpTool.SetWorkspace(workspace)
	mcpTool.SetMaxInlineTextRunes(al.cfg.Tools.MCP.GetMaxInlineTextChars())
	mcpTool.SetEventPublisher(al.runtimeEvents)
	mcpTool.SetParallelSafe(serverCfg.SupportsParallelToolCalls)
	return mcpTool
}

// registerMCPToolsForServer adds the tools of a server that has just connected
// for the first time. Already-registered tools are skipped so a reconnect does
// not replace the live MCPTool instances or duplicate the prompt contributor.
func (al *AgentLoop) registerMCPToolsForServer(
	mcpManager *mcp.Manager,
	serverName string,
	conn *mcp.ServerConnection,
) {
	mcpCfg, _, ok := al.mcpInitializationConfig()
	if !ok {
		return
	}
	serverCfg, ok := mcpCfg.Servers[serverName]
	if !ok {
		return
	}
	serverTools := filterMCPToolsByConfig(conn.Tools, serverCfg)
	registerAsHidden := serverCfg.EffectiveDeferred(mcpCfg.Discovery.Enabled)
	discoveryTTL, discoveryLimit := discoveryBridgeLimits(mcpCfg.Discovery)

	for _, agentID := range al.registry.ListAgentIDs() {
		agent, ok := al.registry.GetAgent(agentID)
		if !ok || !agent.AllowsMCPServer(serverName) {
			continue
		}
		if len(serverTools) > 0 {
			hadTools := false
			registered := 0
			for _, tool := range serverTools {
				mcpTool := al.newAgentMCPTool(mcpManager, serverName, tool, serverCfg, agent.Workspace)
				toolName := mcpTool.Name()
				if agent.Tools.HasRegistered(toolName) {
					hadTools = true
					continue
				}
				if registerAsHidden {
					agent.Tools.RegisterHidden(mcpTool)
				} else {
					agent.Tools.Register(mcpTool)
				}
				if !toolRegistryIncludes(agent.Tools, toolName) {
					continue
				}
				registered++
			}
			if registered > 0 {
				if !hadTools {
					registerMCPServerPromptContributor(
						agentID,
						agent,
						serverName,
						registered,
						registerAsHidden,
					)
				}
				if registerAsHidden && mcpCfg.Discovery.Enabled {
					// A server can appear after startup (lazy start, dashboard reconnect,
					// plugin load). In that case the discovery bridge may not have been
					// registered yet; install it now so the newly hidden tools are
					// reachable through tool_search/tool_describe/tool_call.
					if agent.ContextBuilder != nil {
						if _, ok := agent.Tools.Get(tools.ToolSearchName); !ok {
							agent.ContextBuilder.WithToolDiscovery(true)
						}
						installDiscoveryBridges(agent, discoveryTTL, discoveryLimit, false)
					}
				}
				logger.InfoCF("agent", "Registered MCP tools after reconnect",
					map[string]any{
						"agent_id": agentID,
						"server":   serverName,
						"tools":    registered,
						"deferred": registerAsHidden,
					})
			}
		}
		if conn.ResourcesSupported {
			al.syncMCPResourceToolsForAgent(agentID, agent, mcpManager)
		}
	}
}

// syncMCPResourceToolsForAgent registers list_resources/read_resource on an
// agent only while at least one server allowed for that agent advertises
// resources, and removes them when the last such server goes away.
func (al *AgentLoop) syncMCPResourceToolsForAgent(
	agentID string,
	agent *AgentInstance,
	mcpManager *mcp.Manager,
) {
	if al == nil || agent == nil || agent.Tools == nil {
		return
	}
	hasResources := false
	if mcpManager != nil {
		for _, serverName := range mcpManager.ResourceCapableServers() {
			if agent.AllowsMCPServer(serverName) {
				hasResources = true
				break
			}
		}
	}
	if hasResources {
		allow := func(server string) bool { return agent.AllowsMCPServer(server) }
		listTool := integrationtools.NewMCPListResourcesTool(mcpManager, agent.Workspace, allow)
		readTool := integrationtools.NewMCPReadResourceTool(mcpManager, agent.Workspace, allow)
		if al.cfg != nil {
			readTool.SetMaxInlineTextRunes(al.cfg.Tools.MCP.GetMaxInlineTextChars())
		}
		agent.Tools.Register(listTool)
		agent.Tools.Register(readTool)
		logger.DebugCF("agent", "Registered MCP resource tools",
			map[string]any{"agent_id": agentID})
		return
	}
	for _, name := range []string{
		integrationtools.MCPListResourcesToolName,
		integrationtools.MCPReadResourceToolName,
	} {
		existing, ok := agent.Tools.Get(name)
		if !ok {
			continue
		}
		switch existing.(type) {
		case *integrationtools.MCPListResourcesTool, *integrationtools.MCPReadResourceTool:
			agent.Tools.Unregister(name)
		}
	}
}

// MCPServerStatuses returns a read-only snapshot for runtime diagnostics. It
// never initializes servers and therefore cannot spawn MCP processes merely
// because a dashboard endpoint was requested.
func (al *AgentLoop) MCPServerStatuses() map[string]mcp.ServerStatus {
	cfg := al.GetConfig()
	if cfg == nil {
		return nil
	}
	statuses := al.mcp.getStatuses()
	if statuses == nil {
		statuses = make(map[string]mcp.ServerStatus, len(cfg.Tools.MCP.Servers))
	}
	for name, serverCfg := range cfg.Tools.MCP.Servers {
		if _, ok := statuses[name]; ok {
			continue
		}
		state := mcp.ConnectionDisconnected
		if !cfg.Tools.MCP.Enabled || !serverCfg.Enabled {
			state = mcp.ConnectionDisabled
		}
		statuses[name] = mcp.ServerStatus{
			Name:   name,
			Config: serverCfg,
			State:  state,
		}
	}
	return statuses
}

func registerMCPServerPromptContributor(
	agentID string,
	agent *AgentInstance,
	serverName string,
	toolCount int,
	registerAsHidden bool,
) {
	if agent == nil || agent.ContextBuilder == nil || toolCount <= 0 {
		return
	}
	if err := agent.ContextBuilder.RegisterPromptContributor(mcpServerPromptContributor{
		serverName: serverName,
		toolCount:  toolCount,
		deferred:   registerAsHidden,
	}); err != nil {
		logger.WarnCF("agent", "Failed to register MCP prompt contributor",
			map[string]any{
				"agent_id": agentID,
				"server":   serverName,
				"error":    err.Error(),
			})
	}
}

func recordRegisteredMCPTool(
	registeredToolsByAgent map[string]map[string]struct{},
	agentID, toolName string,
) {
	if registeredToolsByAgent[agentID] == nil {
		registeredToolsByAgent[agentID] = make(map[string]struct{})
	}
	registeredToolsByAgent[agentID][toolName] = struct{}{}
}

func toolRegistryIncludes(registry *tools.ToolRegistry, name string) bool {
	if registry == nil {
		return false
	}
	return registry.HasRegistered(name)
}

// filterMCPToolsByConfig applies a server's allow_tools/exclude_tools filters
// to its discovered tools. allow_tools, when non-empty, keeps only the listed
// raw MCP tool names; exclude_tools then removes any matching survivors, so an
// exclude always wins over an allow on the same name. Matching is
// case-insensitive on the raw tool name as exposed by the server (not the
// mcp_<server>_<tool> runtime name). When neither filter is set the input is
// returned unchanged.
func filterMCPToolsByConfig(tools []*sdkmcp.Tool, cfg config.MCPServerConfig) []*sdkmcp.Tool {
	allow := config.FilteredToolNameSet(cfg.AllowTools)
	exclude := config.FilteredToolNameSet(cfg.ExcludeTools)
	if len(allow) == 0 && len(exclude) == 0 {
		return tools
	}
	filtered := make([]*sdkmcp.Tool, 0, len(tools))
	for _, tool := range tools {
		if tool == nil {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(tool.Name))
		if len(allow) > 0 {
			if _, ok := allow[name]; !ok {
				continue
			}
		}
		if _, ok := exclude[name]; ok {
			continue
		}
		filtered = append(filtered, tool)
	}
	return filtered
}

func filterMCPConfigServers(
	mcpCfg config.MCPConfig,
	allowed map[string]struct{},
) config.MCPConfig {
	if allowed == nil {
		return mcpCfg
	}

	filtered := mcpCfg
	filtered.Servers = make(map[string]config.MCPServerConfig)
	normalizedAllowed := make(map[string]struct{}, len(allowed))
	for serverName := range allowed {
		name := normalizeMCPServerName(serverName)
		if name == "" {
			continue
		}
		normalizedAllowed[name] = struct{}{}
	}
	for serverName, serverCfg := range mcpCfg.Servers {
		if _, ok := normalizedAllowed[normalizeMCPServerName(serverName)]; ok {
			filtered.Servers[serverName] = serverCfg
		}
	}

	return filtered
}

func agentHasDiscoverableMCPServers(cfg *config.Config, allowed map[string]struct{}) bool {
	if cfg == nil || !cfg.Tools.MCP.Enabled || !cfg.Tools.MCP.Discovery.Enabled {
		return false
	}

	filtered := filterMCPConfigServers(cfg.Tools.MCP, allowed)
	for _, serverCfg := range filtered.Servers {
		if serverCfg.Enabled && serverCfg.EffectiveDeferred(cfg.Tools.MCP.Discovery.Enabled) {
			return true
		}
	}

	return false
}
