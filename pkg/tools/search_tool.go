package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"

	"github.com/afjcjsbx/picoclaw/pkg/logger"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

// ToolSearchName is the stable discovery bridge tool. It ranks deferred tools
// with BM25 over their names and descriptions, then returns the matching JSON
// parameter schemas inside the tool result. It never mutates the provider tool
// list: the model invokes a match through ToolCallName (or by exact name).
// ToolDescribeName reloads a schema by exact name when the model no longer has
// it in context.
const (
	ToolSearchName   = "tool_search"
	ToolDescribeName = "tool_describe"
	ToolCallName     = "tool_call"
)

// IsDiscoveryToolName reports whether name belongs to the stable discovery
// control plane. These tools stay available even when an agent allowlist or a
// turn profile restricts the ordinary tool surface.
func IsDiscoveryToolName(name string) bool {
	name = strings.TrimSpace(name)
	return isToolDiscoveryToolName(name) ||
		strings.EqualFold(name, ToolDescribeName) ||
		strings.EqualFold(name, ToolCallName)
}

type BM25SearchTool struct {
	registry         *ToolRegistry
	maxSearchResults int

	// Cache: rebuilt only when the registry version changes. The fast path is
	// lock-free, so both fields are read and written atomically; cacheMu still
	// serializes rebuilds.
	cacheMu      sync.Mutex
	cachedEngine atomic.Pointer[bm25CachedEngine]
	cacheVersion atomic.Uint64
}

// NewBM25SearchTool builds the stable tool_search bridge. The ttl parameter is
// accepted for source compatibility with the old promotion-based design; it is
// intentionally ignored because deferred tools are never promoted.
func NewBM25SearchTool(r *ToolRegistry, _ int, maxSearchResults int) *BM25SearchTool {
	return &BM25SearchTool{registry: r, maxSearchResults: maxSearchResults}
}

func (t *BM25SearchTool) Name() string {
	return ToolSearchName
}

func (t *BM25SearchTool) Description() string {
	return "Search available hidden tools on-demand using a natural language query describing the action you need to perform. Returns matching tool names, descriptions, and JSON parameter schemas. Use tool_describe to reload a schema, then invoke with tool_call using the exact name and arguments."
}

func (t *BM25SearchTool) PromptMetadata() toolshared.PromptMetadata {
	return toolshared.PromptMetadata{
		Layer:  toolshared.ToolPromptLayerCapability,
		Slot:   toolshared.ToolPromptSlotTooling,
		Source: toolshared.ToolPromptSourceDiscovery,
	}
}

func (t *BM25SearchTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "Search query",
			},
		},
		"required": []string{"query"},
	}
}

func (t *BM25SearchTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	query, ok := args["query"].(string)
	if !ok || strings.TrimSpace(query) == "" {
		// An empty string query will match every hidden tool,
		// dumping massive payloads into the context and burning tokens.
		return toolshared.ErrorResult("Missing or invalid 'query' argument. Must be a non-empty string.")
	}

	logger.DebugCF("discovery", "BM25 search", map[string]any{"query": query})

	cached := t.getOrBuildEngine()
	if cached == nil {
		logger.DebugCF("discovery", "BM25 search: no hidden tools available", nil)
		return toolshared.SilentResult("No tools found matching the query.")
	}

	ranked := cached.engine.Search(expandSearchIdentifier(query), t.maxSearchResults)
	if len(ranked) == 0 {
		logger.DebugCF("discovery", "BM25 search: no matches", map[string]any{"query": query})
		return toolshared.SilentResult("No tools found matching the query.")
	}

	results := make([]ToolSearchResult, len(ranked))
	for i, r := range ranked {
		parameters, _ := t.registry.DeferredToolSchema(r.Document.Name)
		results[i] = ToolSearchResult{
			Name:        r.Document.Name,
			Description: compactToolDescription(r.Document.Description),
			Parameters:  compactToolSchema(parameters),
		}
	}

	logger.InfoCF("discovery", "BM25 search completed", map[string]any{"query": query, "results": len(results)})
	return formatDiscoveryResponse(results)
}

// ToolSearchResult represents one matched deferred tool returned to the LLM.
// The full parameter schema travels in the tool result, not in provider tool
// definitions, so discovery cannot invalidate the cached tools prefix.
type ToolSearchResult struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

func formatDiscoveryResponse(results []ToolSearchResult) *toolshared.ToolResult {
	if len(results) == 0 {
		return toolshared.SilentResult("No tools found matching the query.")
	}

	b, err := json.Marshal(results)
	if err != nil {
		return toolshared.ErrorResult("Failed to format search results: " + err.Error())
	}

	msg := fmt.Sprintf(
		"Found %d tools:\n%s\n\nInvoke with tool_call using the exact name and arguments. Call tool_describe to reload a parameter schema.",
		len(results),
		string(b),
	)

	result := toolshared.SilentResult(msg)
	// The schema is the payload: never replace it with a preview + artifact.
	result.NoSpill = true
	return result
}

// Lightweight internal type used as corpus document for BM25.
type searchDoc struct {
	Name        string
	Description string
}

// bm25CachedEngine wraps a BM25Engine with its corpus snapshot.
type bm25CachedEngine struct {
	engine *utils.BM25Engine[searchDoc]
}

// snapshotToSearchDocs converts a HiddenToolSnapshot to BM25 searchDoc slice.
func snapshotToSearchDocs(snap HiddenToolSnapshot) []searchDoc {
	docs := make([]searchDoc, len(snap.Docs))
	for i, d := range snap.Docs {
		docs[i] = searchDoc{Name: d.Name, Description: d.Description}
	}
	return docs
}

// buildBM25Engine creates a BM25Engine from a slice of searchDocs.
func buildBM25Engine(docs []searchDoc) *utils.BM25Engine[searchDoc] {
	return utils.NewBM25Engine(
		docs,
		func(doc searchDoc) string {
			// Expand identifiers in the tool name so callers can search by the
			// tool name they were given. Descriptions stay untouched: they are
			// natural language and splitting the identifiers they mention would
			// make cross-references match unrelated tools.
			return expandSearchIdentifier(doc.Name) + " " + doc.Description
		},
		// Tool discovery queries are natural-language descriptions of an
		// action ("searching repositories", "created issues"), while tool
		// names often use the base form. Inflection stemming keeps those
		// queries searchable without expanding the index.
		utils.WithStemming(),
		// Queries are written as sentences ("how can I create an issue"); a
		// filler word that is rare among the tool descriptions would otherwise
		// outrank the words that name the action.
		utils.WithEnglishStopwords(),
	)
}

// expandSearchIdentifier turns an identifier such as
// "mcp_acme_search_tools_1a2b3c4d" into the space-separated words that make it
// searchable, without changing how natural-language descriptions are
// tokenized. The same expansion is applied to search queries so that
// "ACME_SEARCH_TOOLS" matches "acme search tools".
func expandSearchIdentifier(s string) string {
	fields := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	return strings.Join(fields, " ")
}

// getOrBuildEngine returns a cached BM25 engine, rebuilding it only when
// the registry version has changed (new tools registered).
func (t *BM25SearchTool) getOrBuildEngine() *bm25CachedEngine {
	// Fast path: lock-free optimistic check.
	if cached := t.cachedEngine.Load(); cached != nil && t.cacheVersion.Load() == t.registry.Version() {
		return cached
	}

	t.cacheMu.Lock()
	defer t.cacheMu.Unlock()

	// Snapshot + version are read under a single registry RLock,
	// guaranteeing consistency (no TOCTOU).
	snap := t.registry.SnapshotHiddenTools()

	// Re-check: another goroutine may have rebuilt while we waited for cacheMu.
	if cached := t.cachedEngine.Load(); cached != nil && t.cacheVersion.Load() == snap.Version {
		return cached
	}

	docs := snapshotToSearchDocs(snap)
	if len(docs) == 0 {
		t.cachedEngine.Store(nil)
		t.cacheVersion.Store(snap.Version)
		return nil
	}

	cached := &bm25CachedEngine{engine: buildBM25Engine(docs)}
	t.cachedEngine.Store(cached)
	t.cacheVersion.Store(snap.Version)
	logger.DebugCF("discovery", "BM25 engine rebuilt", map[string]any{"docs": len(docs), "version": snap.Version})
	return cached
}

func isToolDiscoveryToolName(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), ToolSearchName)
}
