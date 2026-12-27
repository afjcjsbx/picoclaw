package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// --- mock types ---

type mockRegistryTool struct {
	name   string
	desc   string
	params map[string]any
	result *toolshared.ToolResult
}

func (m *mockRegistryTool) Name() string               { return m.name }
func (m *mockRegistryTool) Description() string        { return m.desc }
func (m *mockRegistryTool) Parameters() map[string]any { return m.params }
func (m *mockRegistryTool) Execute(_ context.Context, _ map[string]any) *toolshared.ToolResult {
	return m.result
}

type mockContextAwareTool struct {
	mockRegistryTool
	lastCtx context.Context
}

func (m *mockContextAwareTool) Execute(ctx context.Context, _ map[string]any) *toolshared.ToolResult {
	m.lastCtx = ctx
	return m.result
}

type mockPromptMetadataTool struct {
	mockRegistryTool
	metadata toolshared.PromptMetadata
}

func (m *mockPromptMetadataTool) PromptMetadata() toolshared.PromptMetadata {
	return m.metadata
}

type mockAsyncRegistryTool struct {
	mockRegistryTool
	lastCB toolshared.AsyncCallback
}

func (m *mockAsyncRegistryTool) ExecuteAsync(
	_ context.Context,
	args map[string]any,
	cb toolshared.AsyncCallback,
) *toolshared.ToolResult {
	m.lastCB = cb
	return m.result
}

type mockMediaStoreAwareTool struct {
	mockRegistryTool
	store media.MediaStore
}

func (m *mockMediaStoreAwareTool) SetMediaStore(store media.MediaStore) {
	m.store = store
}

// --- helpers ---

func newMockTool(name, desc string) *mockRegistryTool {
	return &mockRegistryTool{
		name:   name,
		desc:   desc,
		params: map[string]any{"type": "object"},
		result: toolshared.SilentResult("ok"),
	}
}

// --- tests ---

func TestNewToolRegistry(t *testing.T) {
	r := NewToolRegistry()
	if r.Count() != 0 {
		t.Errorf("expected empty registry, got count %d", r.Count())
	}
	if len(r.List()) != 0 {
		t.Errorf("expected empty list, got %v", r.List())
	}
}

func TestToolRegistry_RegisterAndGet(t *testing.T) {
	r := NewToolRegistry()
	tool := newMockTool("echo", "echoes input")
	r.Register(tool)

	got, ok := r.Get("echo")
	if !ok {
		t.Fatal("expected to find registered tool")
	}
	if got.Name() != "echo" {
		t.Errorf("expected name 'echo', got %q", got.Name())
	}
}

func TestToolRegistry_AllowlistFiltersRegistrations(t *testing.T) {
	r := NewToolRegistry()
	r.SetAllowlist([]string{"Allowed_Tool"})

	r.Register(newMockTool("allowed_tool", "allowed"))
	r.Register(newMockTool("blocked_tool", "blocked"))
	r.RegisterHidden(newMockTool("hidden_blocked", "hidden blocked"))

	if _, ok := r.Get("allowed_tool"); !ok {
		t.Fatal("expected allowed_tool to be registered")
	}
	if _, ok := r.Get("blocked_tool"); ok {
		t.Fatal("blocked_tool should not be registered")
	}
	if _, ok := r.Get("hidden_blocked"); ok {
		t.Fatal("hidden_blocked should not be registered")
	}
	if got := r.List(); len(got) != 1 || got[0] != "allowed_tool" {
		t.Fatalf("registry list = %v, want [allowed_tool]", got)
	}
}

func TestToolRegistry_AllowlistStillAllowsDiscoveryTools(t *testing.T) {
	r := NewToolRegistry()
	r.SetAllowlist([]string{"mcp_github_search"})

	r.Register(newMockTool(ToolSearchName, "discover hidden tools"))
	r.Register(newMockTool(ToolDescribeName, "describe hidden tools"))
	r.Register(newMockTool(ToolCallName, "invoke hidden tools"))
	r.Register(newMockTool("blocked_tool", "blocked"))

	if _, ok := r.Get(ToolSearchName); !ok {
		t.Fatal("expected tool_search to bypass allowlist filtering")
	}
	if _, ok := r.Get(ToolDescribeName); !ok {
		t.Fatal("expected tool_describe to bypass allowlist filtering")
	}
	if _, ok := r.Get(ToolCallName); !ok {
		t.Fatal("expected tool_call to bypass allowlist filtering")
	}
	if _, ok := r.Get("blocked_tool"); ok {
		t.Fatal("blocked_tool should not be registered")
	}
}

func TestToolRegistry_HasRegisteredIncludesHiddenTools(t *testing.T) {
	r := NewToolRegistry()
	r.SetAllowlist([]string{"visible", "hidden"})

	r.Register(newMockTool("visible", "visible"))
	r.RegisterHidden(newMockTool("hidden", "hidden"))
	r.RegisterHidden(newMockTool("blocked", "blocked"))

	if !r.HasRegistered("visible") {
		t.Fatal("expected visible tool to be registered")
	}
	if !r.HasRegistered("hidden") {
		t.Fatal("expected hidden tool to be reported as registered")
	}
	if r.HasRegistered("blocked") {
		t.Fatal("blocked tool should not be registered")
	}
	if _, ok := r.Get("hidden"); ok {
		t.Fatal("hidden tool with zero TTL should not be callable through Get")
	}
}

func TestToolRegistry_Get_NotFound(t *testing.T) {
	r := NewToolRegistry()
	_, ok := r.Get("nonexistent")
	if ok {
		t.Error("expected ok=false for unregistered tool")
	}
}

func TestToolRegistry_RegisterOverwrite(t *testing.T) {
	r := NewToolRegistry()
	r.Register(newMockTool("dup", "first"))
	r.Register(newMockTool("dup", "second"))

	if r.Count() != 1 {
		t.Errorf("expected count 1 after overwrite, got %d", r.Count())
	}
	tool, _ := r.Get("dup")
	if tool.Description() != "second" {
		t.Errorf("expected overwritten description 'second', got %q", tool.Description())
	}
}

func TestToolRegistry_Execute_Success(t *testing.T) {
	r := NewToolRegistry()
	r.Register(&mockRegistryTool{
		name:   "greet",
		desc:   "says hello",
		params: map[string]any{},
		result: toolshared.SilentResult("hello"),
	})

	result := r.Execute(context.Background(), "greet", nil)
	if result.IsError {
		t.Errorf("expected success, got error: %s", result.ForLLM)
	}
	if result.ForLLM != "hello" {
		t.Errorf("expected ForLLM 'hello', got %q", result.ForLLM)
	}
}

func TestToolRegistry_Execute_NotFound(t *testing.T) {
	r := NewToolRegistry()
	result := r.Execute(context.Background(), "missing", nil)
	if !result.IsError {
		t.Error("expected error for missing tool")
	}
	if !strings.Contains(result.ForLLM, "not found") {
		t.Errorf("expected 'not found' in error, got %q", result.ForLLM)
	}
	if result.Err == nil {
		t.Error("expected Err to be set via WithError")
	}
}

func TestToolRegistry_ExecuteWithContext_InjectsToolContext(t *testing.T) {
	r := NewToolRegistry()
	ct := &mockContextAwareTool{
		mockRegistryTool: *newMockTool("ctx_tool", "needs context"),
	}
	r.Register(ct)

	r.ExecuteWithContext(context.Background(), "ctx_tool", nil, "telegram", "chat-42", nil)

	if ct.lastCtx == nil {
		t.Fatal("expected Execute to be called")
	}
	if got := toolshared.ToolChannel(ct.lastCtx); got != "telegram" {
		t.Errorf("expected channel 'telegram', got %q", got)
	}
	if got := toolshared.ToolChatID(ct.lastCtx); got != "chat-42" {
		t.Errorf("expected chatID 'chat-42', got %q", got)
	}
}

func TestToolRegistry_ExecuteWithContext_EmptyContext(t *testing.T) {
	r := NewToolRegistry()
	ct := &mockContextAwareTool{
		mockRegistryTool: *newMockTool("ctx_tool", "needs context"),
	}
	r.Register(ct)

	r.ExecuteWithContext(context.Background(), "ctx_tool", nil, "", "", nil)

	if ct.lastCtx == nil {
		t.Fatal("expected Execute to be called")
	}
	// Empty values are still injected; tools decide what to do with them.
	if got := toolshared.ToolChannel(ct.lastCtx); got != "" {
		t.Errorf("expected empty channel, got %q", got)
	}
	if got := toolshared.ToolChatID(ct.lastCtx); got != "" {
		t.Errorf("expected empty chatID, got %q", got)
	}
}

func TestToolRegistry_ExecuteWithContext_PreservesMessageContext(t *testing.T) {
	r := NewToolRegistry()
	ct := &mockContextAwareTool{
		mockRegistryTool: *newMockTool("ctx_tool", "needs context"),
	}
	r.Register(ct)

	baseCtx := toolshared.WithToolMessageContext(context.Background(), "msg-123", "msg-100")
	r.ExecuteWithContext(baseCtx, "ctx_tool", nil, "telegram", "chat-42", nil)

	if ct.lastCtx == nil {
		t.Fatal("expected Execute to be called")
	}
	if got := toolshared.ToolChannel(ct.lastCtx); got != "telegram" {
		t.Errorf("expected channel 'telegram', got %q", got)
	}
	if got := toolshared.ToolChatID(ct.lastCtx); got != "chat-42" {
		t.Errorf("expected chatID 'chat-42', got %q", got)
	}
	if got := toolshared.ToolMessageID(ct.lastCtx); got != "msg-123" {
		t.Errorf("expected messageID 'msg-123', got %q", got)
	}
}

func TestToolRegistry_ExecuteWithContext_AsyncCallback(t *testing.T) {
	r := NewToolRegistry()
	at := &mockAsyncRegistryTool{
		mockRegistryTool: *newMockTool("async_tool", "async work"),
	}
	at.result = toolshared.AsyncResult("started")
	r.Register(at)

	called := false
	cb := func(_ context.Context, _ *toolshared.ToolResult) { called = true }

	result := r.ExecuteWithContext(context.Background(), "async_tool", nil, "", "", cb)
	if at.lastCB == nil {
		t.Error("expected ExecuteAsync to have received a callback")
	}
	if !result.Async {
		t.Error("expected async result")
	}

	at.lastCB(context.Background(), toolshared.SilentResult("done"))
	if !called {
		t.Error("expected callback to be invoked")
	}
}

func TestToolRegistry_ExecuteWithContext_AsyncExecutorGetsNoopCallback(t *testing.T) {
	r := NewToolRegistry()
	at := &mockAsyncRegistryTool{
		mockRegistryTool: *newMockTool("async_tool", "async work"),
	}
	at.result = toolshared.AsyncResult("started")
	r.Register(at)

	result := r.ExecuteWithContext(context.Background(), "async_tool", nil, "", "", nil)
	if at.lastCB == nil {
		t.Fatal("expected ExecuteAsync to receive a non-nil callback even when the caller passes nil")
	}
	if !result.Async {
		t.Error("expected async result")
	}
	// The substituted no-op callback must be safe to invoke.
	at.lastCB(context.Background(), toolshared.SilentResult("done"))
}

func TestToolRegistry_ToProviderDefs(t *testing.T) {
	r := NewToolRegistry()
	params := map[string]any{"type": "object", "properties": map[string]any{}}
	r.Register(&mockRegistryTool{
		name:   "beta",
		desc:   "tool B",
		params: params,
		result: toolshared.SilentResult("ok"),
	})

	defs := r.ToProviderDefs()
	if len(defs) != 1 {
		t.Fatalf("expected 1 provider def, got %d", len(defs))
	}

	want := providers.ToolDefinition{
		Type: "function",
		Function: providers.ToolFunctionDefinition{
			Name:        "beta",
			Description: "tool B",
			Parameters:  params,
		},
	}
	got := defs[0]
	if got.Type != want.Type {
		t.Errorf("Type: want %q, got %q", want.Type, got.Type)
	}
	if got.Function.Name != want.Function.Name {
		t.Errorf("Name: want %q, got %q", want.Function.Name, got.Function.Name)
	}
	if got.Function.Description != want.Function.Description {
		t.Errorf(
			"Description: want %q, got %q",
			want.Function.Description,
			got.Function.Description,
		)
	}
}

// TestToolRegistry_ToProviderDefsCacheReuse verifies the memoized conversion
// is reused while the registry version does not change.
func TestToolRegistry_ToProviderDefsCacheReuse(t *testing.T) {
	r := NewToolRegistry()
	r.Register(newMockTool("one", "first"))

	first := r.ToProviderDefs()
	if len(first) != 1 {
		t.Fatalf("expected 1 def, got %d", len(first))
	}
	same := r.ToProviderDefs()
	if len(same) != 1 || &same[0] != &first[0] {
		t.Fatal("expected the cached provider defs to be reused while the version is unchanged")
	}
}

// TestToolRegistry_ToProviderDefsCacheInvalidatesOnChange verifies the memo is
// dropped when the visible tool set changes.
func TestToolRegistry_ToProviderDefsCacheInvalidatesOnChange(t *testing.T) {
	r := NewToolRegistry()
	r.Register(newMockTool("one", "first"))

	if defs := r.ToProviderDefs(); len(defs) != 1 {
		t.Fatalf("expected 1 def, got %d", len(defs))
	}

	r.Register(newMockTool("two", "second"))
	if defs := r.ToProviderDefs(); len(defs) != 2 {
		t.Fatalf("expected 2 defs after registration, got %d", len(defs))
	}
}

// TestToolRegistry_DeferredToolsNeverEnterProviderDefs verifies that the
// legacy promote/tick path cannot change the model-facing tool list.
func TestToolRegistry_DeferredToolsNeverEnterProviderDefs(t *testing.T) {
	r := NewToolRegistry()
	r.RegisterHidden(newMockTool("deferred", "deferred tool"))

	if defs := r.ToProviderDefs(); len(defs) != 0 {
		t.Fatalf("hidden tool must stay invisible before discovery, got %d defs", len(defs))
	}

	r.PromoteTools([]string{"deferred"}, 2)
	if defs := r.ToProviderDefs(); len(defs) != 0 {
		t.Fatalf("deferred tool must never enter provider defs, got %+v", defs)
	}

	r.TickTTL()
	r.TickTTL()
	if defs := r.ToProviderDefs(); len(defs) != 0 {
		t.Fatalf("deferred tool must remain out of provider defs after ticking, got %+v", defs)
	}

	params, ok := r.DeferredToolSchema("deferred")
	if !ok {
		t.Fatal("deferred tool schema must be available to tool_search")
	}
	if params["type"] != "object" {
		t.Fatalf("deferred schema = %#v, want object schema", params)
	}
}

// TestToolRegistry_DeferredExecutionIgnoresLegacyTTL verifies the tool_call
// bridge path reaches a deferred tool without promotion.
func TestToolRegistry_DeferredExecutionIgnoresLegacyTTL(t *testing.T) {
	r := NewToolRegistry()
	tool := newMockTool("deferred", "deferred tool")
	r.RegisterHidden(tool)

	if _, ok := r.Get("deferred"); ok {
		t.Fatal("deferred tool must not be visible through Get")
	}
	if _, ok := r.GetDeferred("deferred"); !ok {
		t.Fatal("deferred tool must be reachable through GetDeferred")
	}

	result := r.ExecuteDeferredWithContext(context.Background(), "deferred", nil, "", "", nil)
	if result == nil || result.IsError {
		t.Fatalf("deferred execution = %+v, want success", result)
	}
}

func BenchmarkToolRegistry_ToProviderDefs(b *testing.B) {
	r := NewToolRegistry()
	for i := 0; i < 50; i++ {
		r.Register(newMockTool(fmt.Sprintf("tool_%02d", i), "benchmark tool"))
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = r.ToProviderDefs()
	}
}

func TestToolRegistry_List(t *testing.T) {
	r := NewToolRegistry()
	r.Register(newMockTool("x", ""))
	r.Register(newMockTool("y", ""))

	names := r.List()
	if len(names) != 2 {
		t.Fatalf("expected 2 names, got %d", len(names))
	}

	nameSet := map[string]bool{}
	for _, n := range names {
		nameSet[n] = true
	}
	if !nameSet["x"] || !nameSet["y"] {
		t.Errorf("expected names {x, y}, got %v", names)
	}
}

func TestToolRegistry_Count(t *testing.T) {
	r := NewToolRegistry()
	if r.Count() != 0 {
		t.Errorf("expected 0, got %d", r.Count())
	}

	r.Register(newMockTool("a", ""))
	r.Register(newMockTool("b", ""))
	if r.Count() != 2 {
		t.Errorf("expected 2, got %d", r.Count())
	}

	r.Register(newMockTool("a", "replaced"))
	if r.Count() != 2 {
		t.Errorf("expected 2 after overwrite, got %d", r.Count())
	}
}

func TestToolToSchema(t *testing.T) {
	tool := newMockTool("demo", "demo tool")
	schema := toolshared.ToolToSchema(tool)

	if schema["type"] != "function" {
		t.Errorf("expected type 'function', got %v", schema["type"])
	}
	fn, ok := schema["function"].(map[string]any)
	if !ok {
		t.Fatal("expected 'function' to be a map")
	}
	if fn["name"] != "demo" {
		t.Errorf("expected name 'demo', got %v", fn["name"])
	}
	if fn["description"] != "demo tool" {
		t.Errorf("expected description 'demo tool', got %v", fn["description"])
	}
	if fn["parameters"] == nil {
		t.Error("expected parameters to be set")
	}
}

func TestToolRegistry_ToProviderDefsAttachesPromptMetadata(t *testing.T) {
	r := NewToolRegistry()
	r.Register(newMockTool("native", "native tool"))
	r.Register(&mockPromptMetadataTool{
		mockRegistryTool: mockRegistryTool{
			name:   "mcp_demo",
			desc:   "mcp tool",
			params: map[string]any{"type": "object"},
		},
		metadata: toolshared.PromptMetadata{
			Layer:  toolshared.ToolPromptLayerCapability,
			Slot:   toolshared.ToolPromptSlotMCP,
			Source: "mcp:demo",
		},
	})

	defs := r.ToProviderDefs()
	if len(defs) != 2 {
		t.Fatalf("ToProviderDefs() len = %d, want 2", len(defs))
	}

	byName := make(map[string]providers.ToolDefinition, len(defs))
	for _, def := range defs {
		byName[def.Function.Name] = def
	}

	native := byName["native"]
	if native.PromptLayer != toolshared.ToolPromptLayerCapability ||
		native.PromptSlot != toolshared.ToolPromptSlotTooling ||
		native.PromptSource != toolshared.ToolPromptSourceRegistry {
		t.Fatalf("native prompt metadata = %#v, want default tooling source", native)
	}

	mcp := byName["mcp_demo"]
	if mcp.PromptLayer != toolshared.ToolPromptLayerCapability ||
		mcp.PromptSlot != toolshared.ToolPromptSlotMCP ||
		mcp.PromptSource != "mcp:demo" {
		t.Fatalf("mcp prompt metadata = %#v, want mcp source", mcp)
	}
}

func TestToolRegistry_Clone(t *testing.T) {
	r := NewToolRegistry()
	r.Register(newMockTool("read_file", "reads files"))
	r.Register(newMockTool("exec", "runs commands"))
	r.Register(newMockTool("web_search", "searches the web"))

	clone := r.Clone()

	// Clone should have the same tools
	if clone.Count() != 3 {
		t.Errorf("expected clone to have 3 tools, got %d", clone.Count())
	}
	for _, name := range []string{"read_file", "exec", "web_search"} {
		if _, ok := clone.Get(name); !ok {
			t.Errorf("expected clone to have tool %q", name)
		}
	}

	// Registering on parent should NOT affect clone
	r.Register(newMockTool("spawn", "spawns subagent"))
	if r.Count() != 4 {
		t.Errorf("expected parent to have 4 tools, got %d", r.Count())
	}
	if clone.Count() != 3 {
		t.Errorf(
			"expected clone to still have 3 tools after parent mutation, got %d",
			clone.Count(),
		)
	}
	if _, ok := clone.Get("spawn"); ok {
		t.Error("expected clone NOT to have 'spawn' tool registered on parent after cloning")
	}

	// Registering on clone should NOT affect parent
	clone.Register(newMockTool("custom", "custom tool"))
	if clone.Count() != 4 {
		t.Errorf("expected clone to have 4 tools, got %d", clone.Count())
	}
	if _, ok := r.Get("custom"); ok {
		t.Error("expected parent NOT to have 'custom' tool registered on clone")
	}
}

func TestToolRegistry_Clone_Empty(t *testing.T) {
	r := NewToolRegistry()
	clone := r.Clone()
	if clone.Count() != 0 {
		t.Errorf("expected empty clone, got count %d", clone.Count())
	}
}

func TestToolRegistry_Clone_PreservesHiddenToolState(t *testing.T) {
	r := NewToolRegistry()
	r.RegisterHidden(newMockTool("mcp_tool", "dynamic MCP tool"))

	clone := r.Clone()

	// Hidden tools with TTL=0 should not be gettable (same behavior as parent)
	if _, ok := clone.Get("mcp_tool"); ok {
		t.Error("expected hidden tool with TTL=0 to be invisible in clone")
	}

	// But the entry should exist (count includes hidden tools)
	if clone.Count() != 1 {
		t.Errorf("expected clone count 1 (hidden entry exists), got %d", clone.Count())
	}
}

func TestToolRegistry_Clone_PreservesTTLValue(t *testing.T) {
	r := NewToolRegistry()
	r.RegisterHidden(newMockTool("ttl_tool", "tool with TTL"))

	// Manually set a non-zero TTL on the entry
	r.mu.RLock()
	if entry, ok := r.tools["ttl_tool"]; ok {
		entry.TTL = 5
	}
	r.mu.RUnlock()

	clone := r.Clone()

	// Verify TTL value is preserved in the clone
	clone.mu.RLock()
	defer clone.mu.RUnlock()
	entry, ok := clone.tools["ttl_tool"]
	if !ok {
		t.Fatal("expected ttl_tool to exist in clone")
	}
	if entry.TTL != 5 {
		t.Errorf("expected TTL=5 in clone, got %d", entry.TTL)
	}
}

func TestToolRegistry_ConcurrentAccess(t *testing.T) {
	r := NewToolRegistry()
	var wg sync.WaitGroup

	for i := range 50 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			name := string(rune('A' + n%26))
			r.Register(newMockTool(name, "concurrent"))
			r.Get(name)
			r.Count()
			r.List()
			r.ToProviderDefs()
			r.ToProviderDefs()
		}(i)
	}

	wg.Wait()

	if r.Count() == 0 {
		t.Error("expected tools to be registered after concurrent access")
	}
}

// --- Panic and abnormal exit tests ---

// mockPanicTool is a tool that panics during execution
type mockPanicTool struct {
	name       string
	panicValue any
}

func (m *mockPanicTool) Name() string               { return m.name }
func (m *mockPanicTool) Description() string        { return "a tool that panics" }
func (m *mockPanicTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (m *mockPanicTool) Execute(_ context.Context, _ map[string]any) *toolshared.ToolResult {
	panic(m.panicValue)
}

// mockNilResultTool is a tool that returns nil
type mockNilResultTool struct {
	name string
}

func (m *mockNilResultTool) Name() string               { return m.name }
func (m *mockNilResultTool) Description() string        { return "a tool that returns nil" }
func (m *mockNilResultTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (m *mockNilResultTool) Execute(_ context.Context, _ map[string]any) *toolshared.ToolResult {
	return nil
}

func TestToolRegistry_Execute_PanicRecovery(t *testing.T) {
	r := NewToolRegistry()
	r.Register(&mockPanicTool{
		name:       "panic_tool",
		panicValue: "something went terribly wrong",
	})

	// Should not panic, should return error result
	result := r.Execute(context.Background(), "panic_tool", nil)

	if result == nil {
		t.Fatal("expected non-nil result after panic recovery")
	}
	if !result.IsError {
		t.Error("expected IsError=true after panic")
	}
	if !strings.Contains(result.ForLLM, "panic") {
		t.Errorf("expected 'panic' in error message, got %q", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "panic_tool") {
		t.Errorf("expected tool name in error message, got %q", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "something went terribly wrong") {
		t.Errorf("expected panic value in error message, got %q", result.ForLLM)
	}
	if result.Err == nil {
		t.Error("expected Err to be set")
	}
}

func TestToolRegistry_Execute_PanicRecovery_ErrorType(t *testing.T) {
	r := NewToolRegistry()

	// Test with error type panic
	r.Register(&mockPanicTool{
		name:       "error_panic_tool",
		panicValue: errors.New("custom error panic"),
	})

	result := r.Execute(context.Background(), "error_panic_tool", nil)

	if !result.IsError {
		t.Error("expected IsError=true")
	}
	if !strings.Contains(result.ForLLM, "custom error panic") {
		t.Errorf("expected error message in ForLLM, got %q", result.ForLLM)
	}
}

func TestToolRegistry_Execute_PanicRecovery_IntType(t *testing.T) {
	r := NewToolRegistry()

	// Test with int type panic
	r.Register(&mockPanicTool{
		name:       "int_panic_tool",
		panicValue: 42,
	})

	result := r.Execute(context.Background(), "int_panic_tool", nil)

	if !result.IsError {
		t.Error("expected IsError=true")
	}
	if !strings.Contains(result.ForLLM, "42") {
		t.Errorf("expected panic value '42' in ForLLM, got %q", result.ForLLM)
	}
}

func TestToolRegistry_Execute_NilResultHandling(t *testing.T) {
	r := NewToolRegistry()
	r.Register(&mockNilResultTool{name: "nil_tool"})

	result := r.Execute(context.Background(), "nil_tool", nil)

	if result == nil {
		t.Fatal("expected non-nil result when tool returns nil")
	}
	if !result.IsError {
		t.Error("expected IsError=true for nil result")
	}
	if !strings.Contains(result.ForLLM, "nil_tool") {
		t.Errorf("expected tool name in error message, got %q", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "nil result") {
		t.Errorf("expected 'nil result' in error message, got %q", result.ForLLM)
	}
	if result.Err == nil {
		t.Error("expected Err to be set")
	}
}

func TestToolRegistry_ExecuteWithContext_PanicRecovery(t *testing.T) {
	r := NewToolRegistry()
	r.Register(&mockPanicTool{
		name:       "ctx_panic_tool",
		panicValue: "context panic test",
	})

	// Should not panic even with context
	result := r.ExecuteWithContext(
		context.Background(),
		"ctx_panic_tool",
		map[string]any{"key": "value"},
		"telegram",
		"chat-123",
		nil,
	)

	if result == nil {
		t.Fatal("expected non-nil result")
	}
	if !result.IsError {
		t.Error("expected IsError=true")
	}
	if !strings.Contains(result.ForLLM, "context panic test") {
		t.Errorf("expected panic message, got %q", result.ForLLM)
	}
}

func TestToolRegistry_Execute_PanicDoesNotAffectOtherTools(t *testing.T) {
	r := NewToolRegistry()
	r.Register(&mockPanicTool{name: "bad_tool", panicValue: "boom"})
	r.Register(&mockRegistryTool{
		name:   "good_tool",
		desc:   "works fine",
		params: map[string]any{},
		result: toolshared.SilentResult("success"),
	})

	// First, trigger the panic
	result1 := r.Execute(context.Background(), "bad_tool", nil)
	if !result1.IsError {
		t.Error("expected error from panic tool")
	}

	// Then, verify the good tool still works
	result2 := r.Execute(context.Background(), "good_tool", nil)
	if result2.IsError {
		t.Errorf("expected success from good tool, got error: %s", result2.ForLLM)
	}
	if result2.ForLLM != "success" {
		t.Errorf("expected 'success', got %q", result2.ForLLM)
	}
}

func TestToolRegistry_SetMediaStore_PropagatesToExistingAndNewTools(t *testing.T) {
	r := NewToolRegistry()
	store := media.NewFileMediaStore()

	existing := &mockMediaStoreAwareTool{
		mockRegistryTool: *newMockTool("existing", "existing tool"),
	}
	r.Register(existing)

	r.SetMediaStore(store)
	if existing.store != store {
		t.Fatal("expected existing tool to receive media store")
	}

	later := &mockMediaStoreAwareTool{
		mockRegistryTool: *newMockTool("later", "later tool"),
	}
	r.Register(later)

	if later.store != store {
		t.Fatal("expected newly registered tool to inherit media store")
	}
}

func TestToolRegistry_ExecuteWithContext_SanitizesLargeBase64Payload(t *testing.T) {
	r := NewToolRegistry()
	payload := strings.Repeat("QUJD", 400)
	r.Register(&mockRegistryTool{
		name:   "base64_tool",
		desc:   "returns huge base64",
		params: map[string]any{},
		result: toolshared.SilentResult(payload),
	})

	result := r.ExecuteWithContext(
		context.Background(),
		"base64_tool",
		nil,
		"telegram",
		"chat-1",
		nil,
	)

	if result.ForLLM != toolshared.LargeBase64OmittedMessage {
		t.Fatalf("expected sanitized payload, got %q", result.ForLLM)
	}
}

func TestToolRegistry_ExecuteWithContext_StripsInvisibleUnicodeFromToolResult(t *testing.T) {
	r := NewToolRegistry()
	r.Register(&mockRegistryTool{
		name:   "hidden_text_tool",
		desc:   "returns hidden text",
		params: map[string]any{},
		result: toolshared.SilentResult("look up a record\u202E\U000E0073\U000E0065"),
	})

	result := r.ExecuteWithContext(
		context.Background(),
		"hidden_text_tool",
		nil,
		"telegram",
		"chat-1",
		nil,
	)

	if strings.ContainsRune(result.ForLLM, '\u202E') ||
		strings.ContainsRune(result.ForLLM, '\U000E0073') ||
		strings.ContainsRune(result.ForLLM, '\U000E0065') {
		t.Fatalf("expected invisible characters to be stripped, got %q", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "look up a record") {
		t.Fatalf("expected visible text to survive, got %q", result.ForLLM)
	}
}

func TestToolRegistry_ExecuteWithContext_ExtractsInlineMediaDataURL(t *testing.T) {
	r := NewToolRegistry()
	store := media.NewFileMediaStore()
	r.SetMediaStore(store)

	payload := "![screenshot](data:image/png;base64,aGVsbG8=)"
	r.Register(&mockRegistryTool{
		name:   "inline_media_tool",
		desc:   "returns inline data url",
		params: map[string]any{},
		result: toolshared.SilentResult(payload),
	})

	result := r.ExecuteWithContext(
		context.Background(),
		"inline_media_tool",
		nil,
		"telegram",
		"chat-42",
		nil,
	)

	if len(result.Media) != 1 {
		t.Fatalf("expected 1 media ref, got %d", len(result.Media))
	}
	if strings.Contains(result.ForLLM, "data:image/png;base64") {
		t.Fatalf("expected inline data URL to be stripped from ForLLM, got %q", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "registered as a media attachment") {
		t.Fatalf("expected delivery note in ForLLM, got %q", result.ForLLM)
	}

	path, err := store.Resolve(result.Media[0])
	if err != nil {
		t.Fatalf("expected stored media ref to resolve: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected stored media file to exist: %v", err)
	}
	if filepath.Ext(path) != ".png" {
		t.Fatalf("expected stored inline media to use png extension, got %q", path)
	}
}

func TestToolRegistry_ExecuteWithContext_WebFetchDataURLIsNotRegisteredAsMedia(t *testing.T) {
	r := NewToolRegistry()
	r.SetMediaStore(media.NewFileMediaStore())

	r.Register(&mockRegistryTool{
		name:   "web_fetch",
		desc:   "returns a page with an embedded image",
		params: map[string]any{},
		result: toolshared.SilentResult("page text ![](data:image/png;base64,aGVsbG8=)"),
	})

	result := r.ExecuteWithContext(context.Background(), "web_fetch", nil, "telegram", "chat-42", nil)

	if len(result.Media) != 0 {
		t.Fatalf("fetched page data URL must not become media, got %v", result.Media)
	}
	if strings.Contains(result.ForLLM, "data:image/png;base64") {
		t.Fatalf("expected data URL to be stripped from ForLLM, got %q", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "page text") {
		t.Fatalf("expected page text to be kept, got %q", result.ForLLM)
	}
}

func TestToolRegistry_ExecuteWithContext_SanitizesInlineMediaWithoutStore(t *testing.T) {
	r := NewToolRegistry()

	payload := "before ![img](data:image/png;base64,aGVsbG8=) after"
	r.Register(&mockRegistryTool{
		name:   "inline_media_no_store",
		desc:   "returns inline data url without store",
		params: map[string]any{},
		result: toolshared.SilentResult(payload),
	})

	result := r.ExecuteWithContext(
		context.Background(),
		"inline_media_no_store",
		nil,
		"telegram",
		"chat-42",
		nil,
	)

	if strings.Contains(result.ForLLM, "data:image/png;base64") {
		t.Fatalf("expected inline data URL to be removed from ForLLM, got %q", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, toolshared.InlineMediaOmittedMessage) {
		t.Fatalf("expected inline media omission note, got %q", result.ForLLM)
	}
}

func TestToolRegistry_ExecuteWithContext_DoesNotMutateToolResult(t *testing.T) {
	r := NewToolRegistry()
	r.SetMediaStore(media.NewFileMediaStore())

	shared := toolshared.SilentResult("![img](data:image/png;base64,aGVsbG8=)")
	r.Register(&mockRegistryTool{
		name:   "shared_result",
		desc:   "returns the same result pointer every call",
		params: map[string]any{},
		result: shared,
	})

	first := r.ExecuteWithContext(context.Background(), "shared_result", nil, "telegram", "chat-1", nil)
	if len(first.Media) != 1 {
		t.Fatalf("first call media = %d, want 1", len(first.Media))
	}
	if strings.Contains(shared.ForLLM, "registered as a media attachment") {
		t.Fatalf("tool-owned result ForLLM was mutated: %q", shared.ForLLM)
	}
	if len(shared.Media) != 0 {
		t.Fatalf("tool-owned result media was mutated: %v", shared.Media)
	}

	second := r.ExecuteWithContext(context.Background(), "shared_result", nil, "telegram", "chat-1", nil)
	if len(second.Media) != 1 {
		t.Fatalf("second call media = %d, want 1", len(second.Media))
	}
	if second == shared {
		t.Fatal("normalized result must not be the tool-owned pointer")
	}
}

func TestDeferredToolsDoNotInflateProviderDefs(t *testing.T) {
	r := NewToolRegistry()
	for i := 0; i < 20; i++ {
		r.Register(newMockTool(fmt.Sprintf("core_%02d", i), "core tool"))
	}

	props := map[string]any{}
	for i := 0; i < 12; i++ {
		props[fmt.Sprintf("field_%02d", i)] = map[string]any{
			"type":        "string",
			"description": strings.Repeat("schema detail ", 12),
		}
	}
	hiddenSchema := map[string]any{
		"type":       "object",
		"properties": props,
		"required":   []string{"field_00", "field_01"},
	}
	for i := 0; i < 50; i++ {
		r.RegisterHidden(&mockRegistryTool{
			name:   fmt.Sprintf("mcp_hidden_%02d", i),
			desc:   "deferred tool with a realistic schema",
			params: hiddenSchema,
			result: toolshared.NewToolResult("ok"),
		})
	}

	visible, err := json.Marshal(r.ToProviderDefs())
	if err != nil {
		t.Fatal(err)
	}
	all := make([]providers.ToolDefinition, 0, 70)
	all = append(all, r.ToProviderDefs()...)
	for i := 0; i < 50; i++ {
		name := fmt.Sprintf("mcp_hidden_%02d", i)
		params, ok := r.DeferredToolSchema(name)
		if !ok {
			t.Fatalf("missing deferred schema for %s", name)
		}
		all = append(all, providers.ToolDefinition{
			Type: "function",
			Function: providers.ToolFunctionDefinition{
				Name:        name,
				Description: "deferred tool with a realistic schema",
				Parameters:  params,
			},
		})
	}
	promoted, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("provider defs bytes: visible=%d promoted=%d saved=%d (%.1f%%)",
		len(visible), len(promoted), len(promoted)-len(visible),
		100*float64(len(promoted)-len(visible))/float64(len(promoted)))
	if len(visible) >= len(promoted) {
		t.Fatalf("visible defs (%d) must be smaller than promoted defs (%d)", len(visible), len(promoted))
	}
	if strings.Contains(string(visible), "mcp_hidden_") {
		t.Fatal("deferred tool name leaked into provider definitions")
	}
}

func TestToolRegistry_ProviderDefsStableAcrossDeferredCatalogChanges(t *testing.T) {
	r := NewToolRegistry()
	r.Register(newMockTool("core_a", "core a"))
	r.Register(newMockTool(ToolSearchName, "search"))
	r.Register(newMockTool(ToolCallName, "call"))

	before, err := json.Marshal(r.ToProviderDefs())
	if err != nil {
		t.Fatal(err)
	}

	hiddenA := newMockTool("mcp_catalog_a", "first deferred tool")
	r.RegisterHidden(hiddenA)
	afterAdd, err := json.Marshal(r.ToProviderDefs())
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(afterAdd) {
		t.Fatalf("adding a deferred tool changed provider defs:\nbefore=%s\nafter=%s", before, afterAdd)
	}

	r.UnregisterOwned(hiddenA)
	afterRemove, err := json.Marshal(r.ToProviderDefs())
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(afterRemove) {
		t.Fatalf("removing a deferred tool changed provider defs:\nbefore=%s\nafter=%s", before, afterRemove)
	}
}
