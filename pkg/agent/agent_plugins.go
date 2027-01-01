//go:build !no_mcp

package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/afjcjsbx/picoclaw/pkg/commands"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/plugins"
	"github.com/afjcjsbx/picoclaw/pkg/skills"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type pluginRuntime struct {
	mu       sync.Mutex
	binding  *pluginBinding
	portable *portableHookRuntime
	closed   bool
}

type pluginRegistration struct {
	registry *tools.ToolRegistry
	tool     toolshared.Tool
}
type pluginSkillRegistration struct {
	builder *ContextBuilder
	id      string
}
type pluginBinding struct {
	manager  *plugins.Manager
	portable *portableHookRuntime
	mu       sync.Mutex
	tools    []pluginRegistration
	skills   []pluginSkillRegistration
	hooks    []string
}

func pluginAllowsAgent(entry config.PluginEntryConfig, id string) bool {
	return entry.Agents == nil || slices.Contains(entry.Agents, id)
}

// pluginRelativePath rewrites an absolute skill path to a plugin-root-relative,
// slash-separated path. It returns "" when the path is empty, is not under the
// root, or does not yield a clean relative path, so a host path is never
// exposed to the catalog.
func pluginRelativePath(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(rel)
}

func pluginToolDeferred(discovery config.ToolDiscoveryConfig, override *bool) bool {
	if !discovery.Enabled {
		return false
	}
	if override != nil {
		return *override
	}
	return true
}

// portableRuntimeLocked returns the per-loop portable hook runtime, lazily
// initializing it. The caller must hold al.plugins.mu.
func (al *AgentLoop) portableRuntimeLocked() *portableHookRuntime {
	if al.plugins.portable == nil {
		al.plugins.portable = newPortableHookRuntime()
	}
	return al.plugins.portable
}

// startPlugins starts the plugin manager if needed. Access is serialized by
// al.plugins.mu, which protects both the binding and the portable runtime.
func (al *AgentLoop) startPlugins() *plugins.Manager {
	al.plugins.mu.Lock()
	defer al.plugins.mu.Unlock()
	if al.plugins.closed {
		return nil
	}
	portable := al.portableRuntimeLocked()
	if al.plugins.binding != nil {
		return al.plugins.binding.manager
	}
	al.mu.RLock()
	cfg, registry := al.cfg, al.registry
	al.mu.RUnlock()
	if !cfg.Plugins.Enabled {
		return nil
	}
	binding := &pluginBinding{portable: portable}
	binding.manager = plugins.NewManager(
		cfg.Plugins,
		cfg.WorkspacePath(),
		func(ctx context.Context, capabilities plugins.Capabilities) []plugins.Diagnostic {
			return al.publishPlugin(ctx, binding, registry, cfg, capabilities)
		},
	)
	al.plugins.binding = binding
	binding.manager.Start()
	return binding.manager
}

func (al *AgentLoop) waitPlugins(ctx context.Context) {
	manager := al.startPlugins()
	if manager == nil {
		return
	}
	al.mu.RLock()
	timeout := al.cfg.Plugins.StartupWait()
	al.mu.RUnlock()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := manager.Wait(ctx); err != nil {
		logger.DebugCF("plugins", "Plugin loading continues in background", map[string]any{"reason": err.Error()})
	}
}

func (al *AgentLoop) publishPlugin(
	ctx context.Context,
	binding *pluginBinding,
	registry *AgentRegistry,
	cfg *config.Config,
	capabilities plugins.Capabilities,
) []plugins.Diagnostic {
	var diagnostics []plugins.Diagnostic
	report := func(component string, err error) {
		diagnostics = append(
			diagnostics,
			plugins.Diagnostic{Plugin: capabilities.ID, Component: component, Message: err.Error()},
		)
	}
	if ctx.Err() != nil {
		return nil
	}
	binding.mu.Lock()
	defer binding.mu.Unlock()
	if binding.portable != nil {
		binding.portable.setPlugin(
			capabilities.ID,
			capabilities.Entry.Agents,
			capabilities.PortableHooks,
		)
	}
	mcpToolsByAgent := make(map[string]map[string]*plugins.PluginTool)
	for _, id := range registry.ListAgentIDs() {
		if !pluginAllowsAgent(capabilities.Entry, id) {
			continue
		}
		agent, ok := registry.GetAgent(id)
		if !ok {
			continue
		}
		register := func(tool toolshared.Tool, hidden bool) bool {
			added, err := agent.Tools.RegisterUnique(tool, hidden)
			if err != nil {
				report("tool:"+tool.Name(), err)
			}
			if added {
				binding.tools = append(binding.tools, pluginRegistration{agent.Tools, tool})
			}
			return added
		}
		if capabilities.HasResources {
			resource := &plugins.ResourceTool{ID: capabilities.ID, Root: capabilities.Root, Lifetime: ctx}
			register(resource, false)
			if len(capabilities.Skills) > 0 {
				entries := append([]skills.PluginSkill(nil), capabilities.Skills...)
				for i := range entries {
					entries[i].Info.ResourceTool = resource.Name()
					entries[i].Info.Path = pluginRelativePath(capabilities.Root, entries[i].Info.Path)
					entries[i].Body = fmt.Sprintf(
						"Read bundled plugin references with the `%s` tool using a path relative to the plugin root (for example `skills/greet/references/help.md`). Do not use filesystem tools on plugin files; they live outside the workspace.\n\n%s",
						resource.Name(),
						entries[i].Body,
					)
				}
				agent.ContextBuilder.skillsLoader.SetPluginSkills(capabilities.ID, entries)
				agent.ContextBuilder.InvalidateCache()
				binding.skills = append(binding.skills, pluginSkillRegistration{agent.ContextBuilder, capabilities.ID})
			}
		}
		registeredMCP := false
		mcpTools := map[string]*plugins.PluginTool{}
		for _, tool := range capabilities.Tools {
			// Agent mcpServers declarations use the installation-qualified server.
			if !agent.AllowsMCPServer(capabilities.ID + ":" + tool.Server) {
				continue
			}
			hidden := pluginToolDeferred(cfg.Tools.MCP.Discovery, tool.Deferred)
			agentTool := tool.ForAgent(agent.Workspace, cfg.Tools.MCP.GetMaxInlineTextChars(), al.runtimeEvents)
			agentTool.SetMarkUntrustedArtifacts(cfg.Tools.PromptInjection.Enabled)
			if register(agentTool, hidden) {
				registeredMCP = true
				key := tool.Server + "\x00" + tool.RemoteName()
				// Hooks call the same tool directly, so they parse the raw MCP
				// result; published calls are wrapped by the tool registry's
				// result normalization before reaching the model.
				mcpTools[key] = agentTool
			}
		}
		mcpToolsByAgent[id] = mcpTools
		if registeredMCP && cfg.Tools.MCP.Discovery.Enabled {
			agent.ContextBuilder.WithToolDiscovery(true)
			ttl, limit := discoveryBridgeLimits(cfg.Tools.MCP.Discovery)
			// Search, describe and call are shared agent infrastructure; an existing tool wins.
			installDiscoveryBridges(agent, ttl, limit, false)
		}
	}
	for _, hook := range capabilities.Hooks {
		if ctx.Err() != nil {
			break
		}
		if hook.MCP != nil {
			observeKinds, observeEnabled, err := processHookObserveKindsFromConfig(hook.Observe)
			if err != nil {
				report("hook:"+hook.Name, err)
				continue
			}
			observeAll := observeEnabled && len(observeKinds) == 0
			for _, id := range registry.ListAgentIDs() {
				if !pluginAllowsAgent(capabilities.Entry, id) {
					continue
				}
				tool := mcpToolsByAgent[id][hook.MCP.Server+"\x00"+hook.MCP.Tool]
				if tool == nil {
					report(
						"hook:"+hook.Name,
						fmt.Errorf(
							"MCP tool %q on server %q is unavailable or not allowed for agent %q",
							hook.MCP.Tool,
							hook.MCP.Server,
							id,
						),
					)
					continue
				}
				name := "plugin:" + hook.Name + ":" + id
				registration := HookRegistration{
					Name:            name,
					Source:          HookSourceInProcess,
					ObserverTimeout: pluginMCPHookTimeout,
					FailOpen:        hook.FailOpen,
					Hook: newPluginMCPHook(
						al,
						capabilities.ID,
						id,
						capabilities.Entry.Agents,
						hook,
						tool,
						cfg,
						observeKinds,
						observeAll,
					),
				}
				if err := al.MountHook(registration); err != nil {
					report("hook:"+hook.Name, err)
					continue
				}
				binding.hooks = append(binding.hooks, name)
			}
			continue
		}
		observeKinds, observe, err := processHookObserveKindsFromConfig(hook.Observe)
		if err != nil {
			report("hook:"+hook.Name, err)
			continue
		}
		initCtx, cancel := context.WithTimeout(ctx, cfg.Plugins.InitTimeout())
		opts := ProcessHookOptions{
			Command:       hook.Command,
			Dir:           hook.Dir,
			Env:           hook.Env,
			ExactEnv:      true,
			Config:        hook.Config,
			Observe:       observe,
			ObserveKinds:  observeKinds,
			CompletedOnly: slices.Contains(hook.Observe, "turn_completed"),
			InterceptLLM: slices.Contains(hook.Intercept, "before_llm") ||
				slices.Contains(hook.Intercept, "after_llm"),
			InterceptTool: slices.Contains(hook.Intercept, "before_tool") ||
				slices.Contains(hook.Intercept, "after_tool"),
			ApproveTool: slices.Contains(hook.Intercept, "approve_tool"),
		}
		process, err := NewProcessHook(initCtx, "plugin:"+hook.Name, opts)
		cancel()
		if err != nil {
			report("hook:"+hook.Name, err)
			continue
		}
		scoped := &pluginHook{ProcessHook: process, agents: capabilities.Entry.Agents, stages: hook.Intercept}
		name := "plugin:" + hook.Name
		if err := al.MountHook(
			HookRegistration{Name: name, Source: HookSourceProcess, FailOpen: hook.FailOpen, Hook: scoped},
		); err != nil {
			_ = process.Close()
			report("hook:"+hook.Name, err)
			continue
		}
		binding.hooks = append(binding.hooks, name)
	}
	return diagnostics
}

func (al *AgentLoop) closePlugins(final bool) {
	al.plugins.mu.Lock()
	defer al.plugins.mu.Unlock()
	if final {
		al.plugins.closed = true
	}
	binding := al.plugins.binding
	al.plugins.binding = nil
	if binding == nil {
		if al.plugins.portable != nil {
			al.plugins.portable.clearPlugins()
		}
		return
	}
	_ = binding.manager.Close() // cancels loads/calls and joins publishers
	// Clear after Close joins publishers so a late capability publication
	// cannot re-register portable hooks for an unloaded binding.
	if al.plugins.portable != nil {
		al.plugins.portable.clearPlugins()
	}
	for _, name := range binding.hooks {
		al.UnmountHook(name)
	}
	for _, entry := range binding.tools {
		entry.registry.UnregisterOwned(entry.tool)
	}
	for _, entry := range binding.skills {
		entry.builder.skillsLoader.SetPluginSkills(entry.id, nil)
		entry.builder.InvalidateCache()
	}
}

// PluginStatuses exposes readiness and component diagnostics to host UIs/tests.
func (al *AgentLoop) PluginStatuses() []plugins.Status {
	al.plugins.mu.Lock()
	defer al.plugins.mu.Unlock()
	if al.plugins.binding == nil {
		return nil
	}
	return al.plugins.binding.manager.Statuses()
}

// listPluginsFunc returns the slash-command callback that lists installed plugins.
func (al *AgentLoop) listPluginsFunc(cfg *config.Config) func(context.Context) []commands.PluginInfo {
	return func(ctx context.Context) []commands.PluginInfo {
		if cfg == nil {
			return nil
		}

		al.waitPlugins(ctx)
		items := plugins.Inventory(cfg.Plugins, cfg.WorkspacePath(), al.PluginStatuses())
		infos := make([]commands.PluginInfo, 0, len(items))
		for _, item := range items {
			infos = append(infos, commands.PluginInfo{
				ID:          item.ID,
				Name:        item.Name,
				Root:        item.Root,
				State:       item.State,
				Diagnostics: item.Diagnostics,
			})
		}
		return infos
	}
}
