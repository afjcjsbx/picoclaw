package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strings"

	"github.com/sipeed/picoclaw/pkg/config"
	integrationtools "github.com/sipeed/picoclaw/pkg/tools/integration"
)

type toolSupportItem struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	Category     string `json:"category"`
	ConfigKey    string `json:"config_key"`
	Status       string `json:"status"`
	ReasonCode   string `json:"reason_code,omitempty"`
	ReadOnly     bool   `json:"read_only,omitempty"`
	WriteEnabled *bool  `json:"write_enabled,omitempty"`
}

type toolSupportResponse struct {
	Tools []toolSupportItem `json:"tools"`
}

type toolStateRequest struct {
	Enabled bool  `json:"enabled"`
	Write   *bool `json:"write,omitempty"`
}

type webSearchProviderOption struct {
	ID           string `json:"id"`
	Label        string `json:"label"`
	Configured   bool   `json:"configured"`
	Current      bool   `json:"current"`
	RequiresAuth bool   `json:"requires_auth"`
}

type webSearchProviderConfig = config.WebSearchProviderSettings

type webSearchConfigResponse struct {
	Provider         string                             `json:"provider"`
	CurrentService   string                             `json:"current_service"`
	MultiConcurrency int                                `json:"multi_concurrency"`
	PreferNative     bool                               `json:"prefer_native"`
	Proxy            string                             `json:"proxy,omitempty"`
	Providers        []webSearchProviderOption          `json:"providers"`
	Settings         map[string]webSearchProviderConfig `json:"settings"`
}

type webSearchConfigRequest struct {
	Provider         string                             `json:"provider"`
	MultiConcurrency int                                `json:"multi_concurrency"`
	PreferNative     bool                               `json:"prefer_native"`
	Proxy            string                             `json:"proxy"`
	Settings         map[string]webSearchProviderConfig `json:"settings"`
}

func (h *Handler) registerToolRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/tools", h.handleListTools)
	mux.HandleFunc("PUT /api/tools/{name}/state", h.handleUpdateToolState)
	mux.HandleFunc("GET /api/tools/web-search-config", h.handleGetWebSearchConfig)
	mux.HandleFunc("PUT /api/tools/web-search-config", h.handleUpdateWebSearchConfig)
}

func (h *Handler) handleListTools(w http.ResponseWriter, r *http.Request) {
	cfg, err := config.LoadConfig(h.configPath)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to load config: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(toolSupportResponse{
		Tools: buildToolSupport(cfg),
	})
}

func (h *Handler) handleUpdateToolState(w http.ResponseWriter, r *http.Request) {
	cfg, err := config.LoadConfig(h.configPath)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to load config: %v", err), http.StatusInternalServerError)
		return
	}

	var req toolStateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, fmt.Sprintf("Invalid JSON: %v", err), http.StatusBadRequest)
		return
	}

	toolName := r.PathValue("name")
	if req.Write != nil && toolName != "self" {
		http.Error(w, "write is only supported for the self tool", http.StatusBadRequest)
		return
	}
	if err := cfg.SetToolEnabled(toolName, req.Enabled); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if toolName == "self" && req.Write != nil {
		cfg.Tools.Self.Write = *req.Write
	}

	if err := config.SaveConfig(h.configPath, cfg); err != nil {
		http.Error(w, fmt.Sprintf("Failed to save config: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

func buildToolSupport(cfg *config.Config) []toolSupportItem {
	catalog := config.ToolCatalog()
	items := make([]toolSupportItem, 0, len(catalog))
	for _, entry := range catalog {
		status := "disabled"
		reasonCode := ""

		switch entry.Name {
		case "find_skills", "install_skill":
			if cfg.Tools.IsToolEnabled(entry.Key()) {
				if cfg.Tools.IsToolEnabled("skills") {
					status = "enabled"
				} else {
					status = "blocked"
					reasonCode = "requires_skills"
				}
			}
		case "spawn", "spawn_status":
			if cfg.Tools.IsToolEnabled(entry.Key()) {
				if cfg.Tools.IsToolEnabled("subagent") {
					status = "enabled"
				} else {
					status = "blocked"
					reasonCode = "requires_subagent"
				}
			}
		case "subagent":
			status, reasonCode = resolveSubagentToolSupport(cfg)
		case "memory":
			if cfg.Agents.Defaults.Memory.Enabled {
				status = "enabled"
			}
		case "delegate":
			if len(cfg.Agents.List) > 1 {
				status = "enabled"
			}
		case "short_grep", "short_expand":
			if isSeahorseContextManager(cfg) {
				status = "enabled"
			}
		case "tool_search_tool_regex":
			status, reasonCode = resolveDiscoveryToolSupport(cfg, cfg.Tools.MCP.Discovery.UseRegex)
		case "tool_search_tool_bm25":
			status, reasonCode = resolveDiscoveryToolSupport(cfg, cfg.Tools.MCP.Discovery.UseBM25)
		case "web_search":
			status, reasonCode = resolveWebSearchToolSupport(cfg)
		case "i2c", "spi":
			status, reasonCode = resolveHardwareToolSupport(cfg.Tools.IsToolEnabled(entry.Key()))
		case "serial":
			status, reasonCode = resolveSerialToolSupport(cfg.Tools.IsToolEnabled(entry.Key()))
		default:
			if cfg.Tools.IsToolEnabled(entry.Key()) {
				status = "enabled"
			}
		}

		item := toolSupportItem{
			Name:        entry.Name,
			Description: entry.Description,
			Category:    entry.Category,
			ConfigKey:   entry.Key(),
			Status:      status,
			ReasonCode:  reasonCode,
			ReadOnly:    entry.ReadOnly,
		}
		if entry.Name == "self" {
			writeEnabled := cfg.Tools.Self.Write
			item.WriteEnabled = &writeEnabled
		}
		items = append(items, item)
	}
	return items
}

func resolveSubagentToolSupport(cfg *config.Config) (string, string) {
	if !cfg.Tools.IsToolEnabled("subagent") {
		return "disabled", ""
	}
	if !cfg.Tools.IsToolEnabled("spawn") && !cfg.Tools.IsToolEnabled("spawn_status") {
		return "blocked", "requires_spawn"
	}
	return "enabled", ""
}

func isSeahorseContextManager(cfg *config.Config) bool {
	return strings.EqualFold(strings.TrimSpace(cfg.Agents.Defaults.ContextManager), "seahorse")
}

func resolveHardwareToolSupport(enabled bool) (string, string) {
	if !enabled {
		return "disabled", ""
	}
	if runtime.GOOS != "linux" {
		return "blocked", "requires_linux"
	}
	return "enabled", ""
}

func resolveSerialToolSupport(enabled bool) (string, string) {
	if !enabled {
		return "disabled", ""
	}
	switch runtime.GOOS {
	case "linux", "darwin", "windows":
		return "enabled", ""
	default:
		return "blocked", "requires_serial_platform"
	}
}

func resolveDiscoveryToolSupport(cfg *config.Config, methodEnabled bool) (string, string) {
	if !cfg.Tools.IsToolEnabled("mcp") {
		return "disabled", ""
	}
	if !cfg.Tools.MCP.Discovery.Enabled {
		return "blocked", "requires_mcp_discovery"
	}
	if !methodEnabled {
		return "disabled", ""
	}
	return "enabled", ""
}

func resolveWebSearchToolSupport(cfg *config.Config) (string, string) {
	if !cfg.Tools.IsToolEnabled("web") {
		return "disabled", ""
	}
	return "enabled", ""
}

func (h *Handler) handleGetWebSearchConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := config.LoadConfig(h.configPath)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to load config: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(buildWebSearchConfigResponse(cfg)); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

func (h *Handler) handleUpdateWebSearchConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := config.LoadConfig(h.configPath)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to load config: %v", err), http.StatusInternalServerError)
		return
	}

	var req webSearchConfigRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, fmt.Sprintf("Invalid JSON: %v", err), http.StatusBadRequest)
		return
	}

	provider, ok := config.NormalizeWebSearchProviderName(req.Provider)
	if !ok {
		http.Error(w, "invalid web search provider", http.StatusBadRequest)
		return
	}

	cfg.Tools.Web.Provider = provider
	if req.MultiConcurrency > 0 {
		cfg.Tools.Web.MultiConcurrency = req.MultiConcurrency
	}
	cfg.Tools.Web.PreferNative = req.PreferNative
	cfg.Tools.Web.Proxy = strings.TrimSpace(req.Proxy)
	for name, settings := range req.Settings {
		cfg.Tools.Web.SetSearchProviderSettings(name, settings)
	}

	if err := config.SaveConfig(h.configPath, cfg); err != nil {
		http.Error(w, fmt.Sprintf("Failed to save config: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(buildWebSearchConfigResponse(cfg)); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

type webSearchProviderMeta struct {
	ID           string
	Label        string
	RequiresAuth bool
}

// webSearchProviderCatalog holds the presentation order and labels of the
// providers exposed by the Web UI. Provider IDs themselves come from config.
var webSearchProviderCatalog = []webSearchProviderMeta{
	{ID: "auto", Label: "Auto"},
	{ID: "multi", Label: "Multi (random parallel)"},
	{ID: "sogou", Label: "Sogou"},
	{ID: "duckduckgo", Label: "DuckDuckGo"},
	{ID: "gemini", Label: "Gemini (Google Search)", RequiresAuth: true},
	{ID: "brave", Label: "Brave Search", RequiresAuth: true},
	{ID: "tavily", Label: "Tavily", RequiresAuth: true},
	{ID: "kagi", Label: "Kagi Search", RequiresAuth: true},
	{ID: "keenable", Label: "Keenable"},
	{ID: "perplexity", Label: "Perplexity", RequiresAuth: true},
	{ID: "searxng", Label: "SearXNG"},
	{ID: "glm_search", Label: "GLM Search", RequiresAuth: true},
	{ID: "baidu_search", Label: "Baidu Search", RequiresAuth: true},
}

func buildWebSearchConfigResponse(cfg *config.Config) webSearchConfigResponse {
	opts := integrationtools.WebSearchToolOptionsFromConfig(cfg)
	current := resolveCurrentWebSearchProvider(cfg)

	names := config.WebSearchProviderNames()
	settings := make(map[string]webSearchProviderConfig, len(names))
	for _, name := range names {
		if providerSettings, ok := cfg.Tools.Web.SearchProviderSettings(name); ok {
			settings[name] = providerSettings
		}
	}

	providers := make([]webSearchProviderOption, 0, len(webSearchProviderCatalog))
	for _, meta := range webSearchProviderCatalog {
		option := webSearchProviderOption{
			ID:           meta.ID,
			Label:        meta.Label,
			RequiresAuth: meta.RequiresAuth,
		}
		switch meta.ID {
		case "auto":
			option.Configured = current != ""
			option.Current = cfg.Tools.Web.Provider == "" || cfg.Tools.Web.Provider == "auto"
		case "multi":
			option.Configured = integrationtools.WebSearchProviderReady(opts, meta.ID)
			option.Current = cfg.Tools.Web.Provider == "multi"
		default:
			option.Configured = integrationtools.WebSearchProviderReady(opts, meta.ID)
			option.Current = current == meta.ID
		}
		providers = append(providers, option)
	}

	provider := cfg.Tools.Web.Provider
	if provider == "" {
		provider = "auto"
	}

	return webSearchConfigResponse{
		Provider:         provider,
		CurrentService:   current,
		MultiConcurrency: cfg.Tools.Web.MultiConcurrency,
		PreferNative:     cfg.Tools.Web.PreferNative,
		Proxy:            cfg.Tools.Web.Proxy,
		Providers:        providers,
		Settings:         settings,
	}
}

func resolveCurrentWebSearchProvider(cfg *config.Config) string {
	if cfg == nil || !cfg.Tools.IsToolEnabled("web") {
		return ""
	}
	selected, err := integrationtools.ResolveWebSearchProviderName(
		integrationtools.WebSearchToolOptionsFromConfig(cfg), "",
	)
	if err != nil {
		return ""
	}
	return selected
}
