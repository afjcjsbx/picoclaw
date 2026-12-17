package tools

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

type ToolEntry struct {
	Tool   toolshared.Tool
	IsCore bool
	TTL    int
}

type ToolRegistry struct {
	tools                map[string]*ToolEntry
	mu                   sync.RWMutex
	version              atomic.Uint64 // bumped whenever the visible tool set or its schemas may change
	mediaStore           media.MediaStore
	allowlist            map[string]struct{}
	workspace            string
	maxInlineResultRunes int

	// defsMu guards the provider-defs memo. Conversions rebuild every tool's
	// schema map, and the agent loop asks for the defs several times per
	// turn, so they are cached until the registry version changes.
	defsMu         sync.Mutex
	defsCache      []providers.ToolDefinition
	defsCacheVer   uint64
	defsCacheValid bool
}

type mediaStoreAware interface {
	SetMediaStore(store media.MediaStore)
}

func NewToolRegistry() *ToolRegistry {
	return &ToolRegistry{
		tools: make(map[string]*ToolEntry),
	}
}

// RegisterUnique is the external-capability registration boundary. Unlike
// Register it never replaces an existing tool. A filtered tool returns false.
// storeEntryLocked stores an entry under name and applies the registry-wide
// media store. Callers own the lock and decide the duplicate policy.
func (r *ToolRegistry) storeEntryLocked(name string, tool toolshared.Tool, isCore bool) {
	r.tools[name] = &ToolEntry{Tool: tool, IsCore: isCore}
	if aware, ok := tool.(mediaStoreAware); ok && r.mediaStore != nil {
		aware.SetMediaStore(r.mediaStore)
	}
	r.version.Add(1)
}

func (r *ToolRegistry) RegisterUnique(tool toolshared.Tool, hidden bool) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := tool.Name()
	if !r.toolAllowedLocked(name) {
		return false, nil
	}
	if _, exists := r.tools[name]; exists {
		return false, fmt.Errorf("tool %q already registered", name)
	}
	r.storeEntryLocked(name, tool, !hidden)
	return true, nil
}

// UnregisterOwned removes only the exact tool instance originally registered.
func (r *ToolRegistry) UnregisterOwned(tool toolshared.Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry, ok := r.tools[tool.Name()]; ok && entry.Tool == tool {
		delete(r.tools, tool.Name())
		r.version.Add(1)
	}
}

// Unregister removes a registered tool by runtime name. It is used for
// runtime-managed tool sets such as MCP servers disabled by the agent.
func (r *ToolRegistry) Unregister(name string) bool {
	if r == nil || name == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.tools[name]; !ok {
		return false
	}
	delete(r.tools, name)
	r.version.Add(1)
	return true
}

// RemoveRootOnly drops tools that implement toolshared.RootOnlyTool. Subagent
// registries call it on a clone so root-only capabilities never appear in a
// child's tool list.
func (r *ToolRegistry) RemoveRootOnly() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	removed := 0
	for name, entry := range r.tools {
		if entry == nil || entry.Tool == nil {
			continue
		}
		if rootOnly, ok := entry.Tool.(toolshared.RootOnlyTool); ok && rootOnly.RootOnly() {
			delete(r.tools, name)
			r.version.Add(1)
			removed++
		}
	}
	return removed
}

// SetAllowlist restricts registrations to the provided runtime tool names.
// A nil slice means "allow all". An empty-but-non-nil slice means "allow none".
func (r *ToolRegistry) SetAllowlist(names []string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if names == nil {
		r.allowlist = nil
		return
	}

	allowlist := make(map[string]struct{}, len(names))
	for _, name := range names {
		trimmed := strings.ToLower(strings.TrimSpace(name))
		if trimmed == "" {
			continue
		}
		allowlist[trimmed] = struct{}{}
	}
	r.allowlist = allowlist
}

func (r *ToolRegistry) Register(tool toolshared.Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := tool.Name()
	if !r.toolAllowedLocked(name) {
		logger.DebugCF(
			"tools",
			"Skipped core tool registration by agent allowlist",
			map[string]any{"name": name},
		)
		return
	}
	if _, exists := r.tools[name]; exists {
		logger.WarnCF("tools", "Tool registration overwrites existing tool",
			map[string]any{"name": name})
	}
	r.storeEntryLocked(name, tool, true)
	logger.DebugCF("tools", "Registered core tool", map[string]any{"name": name})
}

// RegisterHidden saves hidden tools (visible only via TTL)
func (r *ToolRegistry) RegisterHidden(tool toolshared.Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := tool.Name()
	if !r.toolAllowedLocked(name) {
		logger.DebugCF(
			"tools",
			"Skipped hidden tool registration by agent allowlist",
			map[string]any{"name": name},
		)
		return
	}
	if _, exists := r.tools[name]; exists {
		logger.WarnCF("tools", "Hidden tool registration overwrites existing tool",
			map[string]any{"name": name})
	}
	r.storeEntryLocked(name, tool, false)
	logger.DebugCF("tools", "Registered hidden tool", map[string]any{"name": name})
}

// SetMediaStore injects a MediaStore into all registered tools that can
// consume it, and remembers it for future registrations.
func (r *ToolRegistry) SetMediaStore(store media.MediaStore) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.mediaStore = store
	for _, entry := range r.tools {
		if aware, ok := entry.Tool.(mediaStoreAware); ok {
			aware.SetMediaStore(store)
		}
	}
}

// SetWorkspace sets the workspace used to persist oversized tool-result
// artifacts. An empty workspace disables large-result artifact persistence.
func (r *ToolRegistry) SetWorkspace(workspace string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.workspace = strings.TrimSpace(workspace)
}

// SetMaxInlineResultRunes caps how much tool-result text stays inline in model
// context, counted in Unicode characters. A non-positive value disables
// large-result artifact persistence.
func (r *ToolRegistry) SetMaxInlineResultRunes(limit int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.maxInlineResultRunes = limit
}

// SpillLargeResultWithLimit re-applies the large-result artifact spill, with the
// active model's per-result budget, to a result that a hook may have produced or
// replaced after tool execution. Execution already spills the original result,
// but an AfterTool (or hook-respond) result bypasses that path, and there is no
// tool execution context to carry the budget; calling this keeps every code path
// bounded. It is a no-op when spilling is disabled or the result is already a
// bounded preview.
func (r *ToolRegistry) SpillLargeResultWithLimit(
	result *toolshared.ToolResult,
	toolName string,
	maxInlineResultRunes int,
) {
	if result == nil {
		return
	}
	r.mu.RLock()
	workspace := r.workspace
	r.mu.RUnlock()
	persistLargeResultArtifact(result, toolName, workspace, maxInlineResultRunes, r.artifactPaging())
}

// SpillLargeResultForcedWithLimit reduces a result that fits the per-result cap
// to a bounded preview. The per-turn aggregate budget calls it on the largest
// results first, so one tool-heavy turn cannot fill the context window; the
// active model's per-result budget sizes the page guidance. It reports whether
// the result was changed.
func (r *ToolRegistry) SpillLargeResultForcedWithLimit(
	result *toolshared.ToolResult,
	toolName string,
	maxInlineResultRunes int,
) bool {
	if result == nil {
		return false
	}
	r.mu.RLock()
	workspace := r.workspace
	r.mu.RUnlock()
	return persistLargeResultArtifactForced(
		result, toolName, workspace,
		largeResultPreviewHeadRunes+largeResultPreviewTailRunes,
		maxInlineResultRunes,
		r.artifactPaging(),
	)
}

// artifactPaging reports how the model can page a spill artifact with the
// read_file this registry exposes: by byte range, by the tool's own arguments
// (line mode), or not at all when read_file is not available.
func (r *ToolRegistry) artifactPaging() artifactPaging {
	tool, ok := r.Get("read_file")
	if !ok {
		return pagingNone
	}
	if reader, ok := tool.(toolshared.ByteRangeReader); ok && reader.ReadsByteRange() {
		return pagingBytes
	}
	return pagingTool
}

// PromoteTools is retained for API compatibility with the old TTL-based
// discovery model. Deferred tools are no longer promoted into provider
// definitions: they stay behind the stable tool_search/tool_describe/tool_call
// bridge and are executed by exact name. Promoting now only records the legacy
// TTL value.
//
// Deprecated: use tool_search + tool_describe + tool_call instead.
func (r *ToolRegistry) PromoteTools(names []string, ttl int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	promoted := 0
	for _, name := range names {
		if entry, exists := r.tools[name]; exists && !entry.IsCore {
			entry.TTL = ttl
			promoted++
		}
	}
	logger.DebugCF(
		"tools",
		"PromoteTools ignored for provider visibility",
		map[string]any{"requested": len(names), "recorded": promoted, "ttl": ttl},
	)
}

// TickTTL is retained for API compatibility. The deferred tool set is now
// stable across turns, so ticking it never changes provider definitions.
//
// Deprecated: use tool_search + tool_describe + tool_call instead.
func (r *ToolRegistry) TickTTL() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, entry := range r.tools {
		if !entry.IsCore && entry.TTL > 0 {
			entry.TTL--
		}
	}
}

// Version returns the current registry version (atomically).
func (r *ToolRegistry) Version() uint64 {
	return r.version.Load()
}

func (r *ToolRegistry) toolAllowedLocked(name string) bool {
	if r.allowlist == nil {
		return true
	}
	if IsDiscoveryToolName(name) {
		// Discovery tools are part of the MCP control plane: they must remain
		// available whenever configured so deferred MCP tools can still be
		// discovered and invoked. Per-agent allowlists still apply to the hidden
		// MCP tools themselves during RegisterHidden.
		return true
	}
	_, ok := r.allowlist[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

// HasRegistered reports whether a tool name is present in the registry,
// including hidden tools whose TTL is currently zero.
func (r *ToolRegistry) HasRegistered(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.tools[name]
	return ok
}

// HiddenToolSnapshot holds a consistent snapshot of hidden tools and the
// registry version at which it was taken. Used by BM25SearchTool cache.
type HiddenToolSnapshot struct {
	Docs    []HiddenToolDoc
	Version uint64
}

// HiddenToolDoc is a lightweight representation of a hidden tool for search indexing.
type HiddenToolDoc struct {
	Name        string
	Description string
}

// SnapshotHiddenTools returns all non-core tools and the current registry
// version under a single read-lock, guaranteeing consistency between the
// two values.
func (r *ToolRegistry) SnapshotHiddenTools() HiddenToolSnapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	docs := make([]HiddenToolDoc, 0, len(r.tools))
	for name, entry := range r.tools {
		if !entry.IsCore {
			docs = append(docs, HiddenToolDoc{
				Name:        name,
				Description: entry.Tool.Description(),
			})
		}
	}
	return HiddenToolSnapshot{
		Docs:    docs,
		Version: r.version.Load(),
	}
}

// toolAccessMode selects which registered tools a lookup may return. Deferred
// tools are invisible by default; exact-name access requires the tool's opt-in,
// while the tool_call bridge uses deferred access.
type toolAccessMode uint8

const (
	toolAccessDefault toolAccessMode = iota
	toolAccessExactName
	toolAccessDeferred
)

func (r *ToolRegistry) get(name string, access toolAccessMode) (toolshared.Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	entry, ok := r.tools[name]
	if !ok || !r.toolAllowedLocked(name) {
		return nil, false
	}
	if !entry.IsCore {
		switch access {
		case toolAccessDeferred:
			return entry.Tool, true
		case toolAccessExactName:
			executor, ok := entry.Tool.(toolshared.ExactNameExecutor)
			if !ok || !executor.AllowExactNameExecution() {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	return entry.Tool, true
}

func (r *ToolRegistry) Get(name string) (toolshared.Tool, bool) {
	return r.get(name, toolAccessDefault)
}

// GetDeferred returns a registered non-core tool by exact name. It deliberately
// ignores the legacy TTL: deferred tools are always reachable through the
// tool_call bridge, even though their schema is never exposed in provider
// definitions.
func (r *ToolRegistry) GetDeferred(name string) (toolshared.Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	entry, ok := r.tools[name]
	if !ok || entry.IsCore || !r.toolAllowedLocked(name) {
		return nil, false
	}
	return entry.Tool, true
}

// DeferredToolSchema returns the JSON parameter schema of a registered deferred
// tool, or false when the name is not a deferred tool in this registry. This is
// what tool_search and tool_describe return to the model as a tool result
// instead of mutating provider tool definitions.
func (r *ToolRegistry) DeferredToolSchema(name string) (map[string]any, bool) {
	r.mu.RLock()
	entry, ok := r.tools[name]
	if !ok || entry.IsCore || !r.toolAllowedLocked(name) {
		r.mu.RUnlock()
		return nil, false
	}
	tool := entry.Tool
	r.mu.RUnlock()

	schema := toolshared.ToolToSchema(tool)
	fn, ok := schema["function"].(map[string]any)
	if !ok {
		return nil, false
	}
	params, ok := fn["parameters"].(map[string]any)
	if !ok || len(params) == 0 {
		return toolshared.EmptyObjectSchema(), true
	}
	return params, true
}

func (r *ToolRegistry) Execute(ctx context.Context, name string, args map[string]any) *toolshared.ToolResult {
	return r.ExecuteWithContext(ctx, name, args, "", "", nil)
}

// ExecuteWithContext executes a tool with channel/chatID context and optional async callback.
// If the tool implements AsyncExecutor, ExecuteAsync is always called instead
// of Execute — the callback is a parameter, never stored as mutable state on
// the tool. When the caller provides no callback, a no-op callback is used so
// that ExecuteAsync always receives a non-nil callback (see AsyncExecutor).
func (r *ToolRegistry) ExecuteWithContext(
	ctx context.Context,
	name string,
	args map[string]any,
	channel, chatID string,
	asyncCallback toolshared.AsyncCallback,
) *toolshared.ToolResult {
	return r.executeWithContext(ctx, name, args, channel, chatID, asyncCallback, toolAccessDefault)
}

// ExecuteAuthorizedWithContext executes a tool after the caller has applied
// turn-level policy and approval hooks. Unlike ExecuteWithContext, it permits
// an exact-name call to a registered hidden tool that opts into exact-name
// execution. It does not promote the tool or expose its schema.
func (r *ToolRegistry) ExecuteAuthorizedWithContext(
	ctx context.Context,
	name string,
	args map[string]any,
	channel, chatID string,
	asyncCallback toolshared.AsyncCallback,
) *toolshared.ToolResult {
	return r.executeWithContext(ctx, name, args, channel, chatID, asyncCallback, toolAccessExactName)
}

// ExecuteDeferredWithContext executes a deferred (non-core) tool by exact name.
// It is the execution path behind the stable tool_call bridge: the model has
// already seen the tool's schema in a tool_search or tool_describe result, but
// the schema was never added to the provider tool list. Authorization and
// argument validation happen before this call, exactly as for a directly
// listed tool.
func (r *ToolRegistry) ExecuteDeferredWithContext(
	ctx context.Context,
	name string,
	args map[string]any,
	channel, chatID string,
	asyncCallback toolshared.AsyncCallback,
) *toolshared.ToolResult {
	return r.executeWithContext(ctx, name, args, channel, chatID, asyncCallback, toolAccessDeferred)
}

func (r *ToolRegistry) executeWithContext(
	ctx context.Context,
	name string,
	args map[string]any,
	channel, chatID string,
	asyncCallback toolshared.AsyncCallback,
	access toolAccessMode,
) *toolshared.ToolResult {
	logger.InfoCF("tool", "Tool execution started",
		map[string]any{
			"tool":      name,
			"arg_keys":  utils.SortedArgKeys(args),
			"arg_count": len(args),
		})

	tool, ok := r.get(name, access)
	if !ok {
		logger.ErrorCF("tool", "Tool not found",
			map[string]any{
				"tool": name,
			})
		return toolshared.ErrorResult(
			fmt.Sprintf("tool %q not found", name),
		).WithError(fmt.Errorf("tool not found"))
	}

	// Validate arguments against the tool's declared schema.
	schema := tool.Parameters()
	if err := validateToolArgs(schema, args); err != nil {
		logger.WarnCF("tool", "Tool argument validation failed",
			map[string]any{"tool": name, "error": err.Error()})
		msg := fmt.Sprintf("invalid arguments for tool %q: %s", name, err)
		if accepted := acceptedArgNames(schema); len(accepted) > 0 {
			msg += fmt.Sprintf(" (accepted: %s)", strings.Join(accepted, ", "))
		}
		if _, deferred := r.GetDeferred(name); deferred {
			msg += fmt.Sprintf("; call %s to load the full parameter schema", ToolDescribeName)
		}
		return toolshared.ErrorResult(msg).
			WithError(fmt.Errorf("argument validation failed: %w", err))
	}

	// Inject channel/chatID into ctx so tools read them via ToolChannel(ctx)/ToolChatID(ctx).
	// Always inject — tools validate what they require.
	ctx = toolshared.WithToolContext(ctx, channel, chatID)

	// If tool implements AsyncExecutor and callback is provided, use ExecuteAsync.
	// The callback is a call parameter, not mutable state on the tool instance.
	var result *toolshared.ToolResult
	start := time.Now()

	// Use recover to catch any panics during tool execution
	// This prevents tool crashes from killing the entire agent
	func() {
		defer func() {
			if re := recover(); re != nil {
				logger.RecoverPanicNoExit(re)
				errMsg := fmt.Sprintf("Tool '%s' crashed with panic: %v", name, re)
				logger.ErrorCF("tool", "Tool execution panic recovered",
					map[string]any{
						"tool":  name,
						"panic": fmt.Sprintf("%v", re),
					})
				result = &toolshared.ToolResult{
					ForLLM:  errMsg,
					ForUser: errMsg,
					IsError: true,
					Err:     fmt.Errorf("panic: %v", re),
				}
			}
		}()

		if asyncExec, ok := tool.(toolshared.AsyncExecutor); ok {
			cb := asyncCallback
			if cb == nil {
				cb = func(context.Context, *toolshared.ToolResult) {}
			}
			logger.DebugCF("tool", "Executing async tool via ExecuteAsync",
				map[string]any{
					"tool": name,
				})
			result = asyncExec.ExecuteAsync(ctx, args, cb)
		} else {
			result = tool.Execute(ctx, args)
		}
	}()

	// Handle nil result (should not happen, but defensive)
	if result == nil {
		result = &toolshared.ToolResult{
			ForLLM:  fmt.Sprintf("Tool '%s' returned nil result unexpectedly", name),
			ForUser: fmt.Sprintf("Tool '%s' returned nil result unexpectedly", name),
			IsError: true,
			Err:     fmt.Errorf("nil result from tool"),
		}
	}

	// Read the media store and result-spill settings under the registry lock:
	// SetMediaStore may be called concurrently (e.g. config hot reload) while
	// tools are executing.
	r.mu.RLock()
	mediaStore := r.mediaStore
	workspace := r.workspace
	maxInlineResultRunes := r.maxInlineResultRunes
	r.mu.RUnlock()
	if limit, ok := toolshared.ToolResultBudgetFromContext(ctx); ok {
		// The agent pipeline resolves the budget from the model serving this
		// turn. It overrides the registry default so a fallback or the routing
		// light model does not inherit the primary model's larger window.
		maxInlineResultRunes = limit
	}
	result = normalizeToolResult(
		result, name, mediaStore, channel, chatID, workspace, maxInlineResultRunes, r.artifactPaging(),
	)

	duration := time.Since(start)

	// Log based on result type
	if result.IsError {
		logger.ErrorCF("tool", "Tool execution failed",
			map[string]any{
				"tool":     name,
				"duration": duration.Milliseconds(),
				"error":    result.ForLLM,
			})
	} else if result.Async {
		logger.InfoCF("tool", "Tool started (async)",
			map[string]any{
				"tool":     name,
				"duration": duration.Milliseconds(),
			})
	} else {
		logger.InfoCF("tool", "Tool execution completed",
			map[string]any{
				"tool":          name,
				"duration_ms":   duration.Milliseconds(),
				"result_length": len(result.ContentForLLM()),
			})
	}

	return result
}

// sortedToolNames returns tool names in sorted order for deterministic iteration.
// This is critical for KV cache stability: non-deterministic map iteration would
// produce different system prompts and tool definitions on each call, invalidating
// the LLM's prefix cache even when no tools have changed.
func (r *ToolRegistry) sortedToolNames() []string {
	names := make([]string, 0, len(r.tools))
	for name := range r.tools {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ToProviderDefs converts tool definitions to provider-compatible format.
// This is the format expected by LLM provider APIs.
//
// The result is memoized per registry version: the conversion walks every
// visible tool and rebuilds its schema map. Callers must treat the returned
// slice and its nested maps as read-only (consumers already filter by
// copying or clone the schema before transforming it).
func (r *ToolRegistry) ToProviderDefs() []providers.ToolDefinition {
	if defs, ok := r.cachedProviderDefs(); ok {
		return defs
	}

	// Build under the registry lock so the captured version and the tool
	// state used to build the defs always match.
	r.mu.RLock()
	version := r.version.Load()
	defs := r.buildProviderDefsLocked()
	r.mu.RUnlock()

	r.defsMu.Lock()
	r.defsCache = defs
	r.defsCacheVer = version
	r.defsCacheValid = true
	r.defsMu.Unlock()

	return defs
}

func (r *ToolRegistry) cachedProviderDefs() ([]providers.ToolDefinition, bool) {
	r.defsMu.Lock()
	defer r.defsMu.Unlock()
	if r.defsCacheValid && r.defsCacheVer == r.version.Load() {
		return r.defsCache, true
	}
	return nil, false
}

// buildProviderDefsLocked converts the visible tools to provider definitions.
// The caller must hold r.mu for reading.
func (r *ToolRegistry) buildProviderDefsLocked() []providers.ToolDefinition {
	sorted := r.sortedToolNames()
	definitions := make([]providers.ToolDefinition, 0, len(sorted))
	for _, name := range sorted {
		entry := r.tools[name]

		// Deferred tools never enter the provider tool list. They are discovered
		// through tool_search/tool_describe and executed through tool_call (or by
		// exact name when a provider supports undeclared calls). Keeping them out
		// of this array makes the model-facing tools prefix stable across
		// discovery.
		if !entry.IsCore {
			continue
		}

		schema := toolshared.ToolToSchema(entry.Tool)

		// Safely extract nested values with type checks
		fn, ok := schema["function"].(map[string]any)
		if !ok {
			continue
		}

		name, _ := fn["name"].(string)
		desc, _ := fn["description"].(string)
		params, _ := fn["parameters"].(map[string]any)
		metadata := promptMetadataForTool(entry.Tool)

		definitions = append(definitions, providers.ToolDefinition{
			Type: "function",
			Function: providers.ToolFunctionDefinition{
				Name:        name,
				Description: desc,
				Parameters:  params,
			},
			PromptLayer:  metadata.Layer,
			PromptSlot:   metadata.Slot,
			PromptSource: metadata.Source,
		})
	}
	return definitions
}

func promptMetadataForTool(tool toolshared.Tool) toolshared.PromptMetadata {
	metadata := toolshared.PromptMetadata{
		Layer:  toolshared.ToolPromptLayerCapability,
		Slot:   toolshared.ToolPromptSlotTooling,
		Source: toolshared.ToolPromptSourceRegistry,
	}
	if provider, ok := tool.(toolshared.PromptMetadataProvider); ok {
		provided := provider.PromptMetadata()
		if provided.Layer != "" {
			metadata.Layer = provided.Layer
		}
		if provided.Slot != "" {
			metadata.Slot = provided.Slot
		}
		if provided.Source != "" {
			metadata.Source = provided.Source
		}
	}
	return metadata
}

// List returns a list of all registered tool names.
func (r *ToolRegistry) List() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	return r.sortedToolNames()
}

// Clone creates an independent copy of the registry containing the same tool
// entries (shallow copy of each ToolEntry). This is used to give subagents a
// snapshot of the parent agent's tools without sharing the same registry —
// tools registered on the parent after cloning (e.g. spawn, spawn_status)
// will NOT be visible to the clone, preventing recursive subagent spawning.
// The version counter is reset to 0 in the clone as it's a new independent registry.
func (r *ToolRegistry) Clone() *ToolRegistry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	clone := &ToolRegistry{
		tools:                make(map[string]*ToolEntry, len(r.tools)),
		mediaStore:           r.mediaStore,
		workspace:            r.workspace,
		maxInlineResultRunes: r.maxInlineResultRunes,
	}
	if r.allowlist != nil {
		clone.allowlist = make(map[string]struct{}, len(r.allowlist))
		for name := range r.allowlist {
			clone.allowlist[name] = struct{}{}
		}
	}
	for name, entry := range r.tools {
		clone.tools[name] = &ToolEntry{
			Tool:   entry.Tool,
			IsCore: entry.IsCore,
			TTL:    entry.TTL,
		}
	}
	return clone
}

// CloneWithout creates a turn-local registry that omits one tool.
func (r *ToolRegistry) CloneWithout(name string) *ToolRegistry {
	clone := r.Clone()
	delete(clone.tools, name)
	return clone
}

// Count returns the number of registered tools.
func (r *ToolRegistry) Count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.tools)
}
