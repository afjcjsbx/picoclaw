package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestHandleListTools(t *testing.T) {
	configPath, cleanup := setupOAuthTestEnv(t)
	defer cleanup()

	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	cfg.Tools.ReadFile.Enabled = true
	cfg.Tools.WriteFile.Enabled = false
	cfg.Tools.Cron.Enabled = true
	cfg.Tools.FindSkills.Enabled = true
	cfg.Tools.Skills.Enabled = true
	cfg.Tools.Spawn.Enabled = true
	cfg.Tools.Subagent.Enabled = false
	cfg.Tools.MCP.Enabled = true
	cfg.Tools.MCP.Discovery.Enabled = true
	cfg.Tools.Self.Enabled = true
	cfg.Tools.Self.Write = true
	err = config.SaveConfig(configPath, cfg)
	if err != nil {
		t.Fatalf("SaveConfig() error = %v", err)
	}

	h := NewHandler(configPath)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/tools", nil)
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}

	var resp toolSupportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	gotTools := make(map[string]toolSupportItem, len(resp.Tools))
	for _, tool := range resp.Tools {
		gotTools[tool.Name] = tool
	}
	if gotTools["read_file"].Status != "enabled" {
		t.Fatalf("read_file status = %q, want enabled", gotTools["read_file"].Status)
	}
	if gotTools["write_file"].Status != "disabled" {
		t.Fatalf("write_file status = %q, want disabled", gotTools["write_file"].Status)
	}
	if gotTools["cron"].Status != "enabled" {
		t.Fatalf("cron status = %q, want enabled", gotTools["cron"].Status)
	}
	if gotTools["spawn"].Status != "blocked" || gotTools["spawn"].ReasonCode != "requires_subagent" {
		t.Fatalf("spawn = %#v, want blocked/requires_subagent", gotTools["spawn"])
	}
	if gotTools["find_skills"].Status != "enabled" {
		t.Fatalf("find_skills status = %q, want enabled", gotTools["find_skills"].Status)
	}
	if gotTools["tool_search"].Status != "enabled" {
		t.Fatalf("tool_search status = %q, want enabled", gotTools["tool_search"].Status)
	}
	if gotTools["tool_search"].ConfigKey != "mcp.discovery.enabled" {
		t.Fatalf(
			"tool_search config_key = %q, want mcp.discovery.enabled",
			gotTools["tool_search"].ConfigKey,
		)
	}
	if gotTools["tool_call"].Status != "enabled" {
		t.Fatalf("tool_call status = %q, want enabled", gotTools["tool_call"].Status)
	}
	if !gotTools["tool_call"].ReadOnly {
		t.Fatal("tool_call should be read-only")
	}
	if gotTools["tool_describe"].Status != "enabled" {
		t.Fatalf("tool_describe status = %q, want enabled", gotTools["tool_describe"].Status)
	}
	if !gotTools["tool_describe"].ReadOnly {
		t.Fatal("tool_describe should be read-only")
	}
	if gotTools["tool_describe"].ConfigKey != "mcp.discovery.enabled" {
		t.Fatalf(
			"tool_describe config_key = %q, want mcp.discovery.enabled",
			gotTools["tool_describe"].ConfigKey,
		)
	}
	if gotTools["self"].Status != "enabled" {
		t.Fatalf("self status = %q, want enabled", gotTools["self"].Status)
	}
	if gotTools["self"].WriteEnabled == nil || !*gotTools["self"].WriteEnabled {
		t.Fatalf("self write_enabled = %#v, want true", gotTools["self"].WriteEnabled)
	}
	if runtime.GOOS == "linux" {
		if gotTools["i2c"].Status != "disabled" {
			t.Fatalf("i2c status = %q, want disabled on linux when config is off", gotTools["i2c"].Status)
		}
		if gotTools["serial"].Status != "disabled" {
			t.Fatalf("serial status = %q, want disabled when config is off", gotTools["serial"].Status)
		}

		cfg.Tools.Serial.Enabled = true
		if err := config.SaveConfig(configPath, cfg); err != nil {
			t.Fatalf("SaveConfig() error = %v", err)
		}

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "/api/tools", nil)
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
		}

		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("Unmarshal() error = %v", err)
		}
		gotTools = make(map[string]toolSupportItem, len(resp.Tools))
		for _, tool := range resp.Tools {
			gotTools[tool.Name] = tool
		}
		if gotTools["serial"].Status != "enabled" {
			t.Fatalf("serial = %#v, want enabled on linux when config is on", gotTools["serial"])
		}
	} else {
		cfg.Tools.I2C.Enabled = true
		cfg.Tools.SPI.Enabled = true
		cfg.Tools.Serial.Enabled = true
		if err := config.SaveConfig(configPath, cfg); err != nil {
			t.Fatalf("SaveConfig() error = %v", err)
		}

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "/api/tools", nil)
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
		}

		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("Unmarshal() error = %v", err)
		}
		gotTools = make(map[string]toolSupportItem, len(resp.Tools))
		for _, tool := range resp.Tools {
			gotTools[tool.Name] = tool
		}

		if gotTools["i2c"].Status != "blocked" || gotTools["i2c"].ReasonCode != "requires_linux" {
			t.Fatalf("i2c = %#v, want blocked/requires_linux", gotTools["i2c"])
		}
		if gotTools["spi"].Status != "blocked" || gotTools["spi"].ReasonCode != "requires_linux" {
			t.Fatalf("spi = %#v, want blocked/requires_linux", gotTools["spi"])
		}
		switch runtime.GOOS {
		case "darwin", "windows":
			if gotTools["serial"].Status != "enabled" {
				t.Fatalf("serial = %#v, want enabled on supported host", gotTools["serial"])
			}
		default:
			if gotTools["serial"].Status != "blocked" || gotTools["serial"].ReasonCode != "requires_serial_platform" {
				t.Fatalf("serial = %#v, want blocked/requires_serial_platform", gotTools["serial"])
			}
		}
	}
}

func TestBuildToolSupportDiscoveryBridgeStatus(t *testing.T) {
	tests := []struct {
		name             string
		mcpEnabled       bool
		discoveryEnabled bool
		want             string
	}{
		{name: "disabled by default", want: "disabled"},
		{name: "mcp disabled", discoveryEnabled: true, want: "disabled"},
		{name: "discovery switch disabled", mcpEnabled: true, want: "disabled"},
		{name: "enabled", mcpEnabled: true, discoveryEnabled: true, want: "enabled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Tools.MCP.Enabled = tt.mcpEnabled
			cfg.Tools.MCP.Discovery.Enabled = tt.discoveryEnabled

			items := make(map[string]toolSupportItem)
			for _, item := range buildToolSupport(cfg) {
				items[item.Name] = item
			}
			for _, name := range []string{"tool_search", "tool_describe", "tool_call"} {
				if got := items[name].Status; got != tt.want {
					t.Fatalf("%s status = %q, want %q", name, got, tt.want)
				}
			}
		})
	}
}

func TestHandleUpdateToolState(t *testing.T) {
	configPath, cleanup := setupOAuthTestEnv(t)
	defer cleanup()

	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	cfg.Tools.Spawn.Enabled = false
	cfg.Tools.Subagent.Enabled = false
	cfg.Tools.Cron.Enabled = false
	cfg.Tools.MCP.Enabled = false
	cfg.Tools.MCP.Discovery.Enabled = false
	err = config.SaveConfig(configPath, cfg)
	if err != nil {
		t.Fatalf("SaveConfig() error = %v", err)
	}

	h := NewHandler(configPath)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(
		http.MethodPut,
		"/api/tools/spawn/state",
		bytes.NewBufferString(`{"enabled":true}`),
	)
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("spawn status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}

	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(
		http.MethodPut,
		"/api/tools/tool_search/state",
		bytes.NewBufferString(`{"enabled":true}`),
	)
	req2.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("tool_search status = %d, want %d, body=%s", rec2.Code, http.StatusOK, rec2.Body.String())
	}

	rec3 := httptest.NewRecorder()
	req3 := httptest.NewRequest(
		http.MethodPut,
		"/api/tools/cron/state",
		bytes.NewBufferString(`{"enabled":true}`),
	)
	req3.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("cron status = %d, want %d, body=%s", rec3.Code, http.StatusOK, rec3.Body.String())
	}

	updated, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig(updated) error = %v", err)
	}
	if !updated.Tools.Spawn.Enabled || !updated.Tools.Subagent.Enabled {
		t.Fatalf("spawn/subagent should both be enabled: %#v", updated.Tools)
	}
	if !updated.Tools.MCP.Enabled || !updated.Tools.MCP.Discovery.Enabled {
		t.Fatalf("mcp discovery should be enabled: %#v", updated.Tools.MCP)
	}
	if !updated.Tools.Cron.Enabled {
		t.Fatalf("cron should be enabled: %#v", updated.Tools.Cron)
	}

	rec4 := httptest.NewRecorder()
	req4 := httptest.NewRequest(
		http.MethodPut,
		"/api/tools/serial/state",
		bytes.NewBufferString(`{"enabled":true}`),
	)
	req4.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusOK {
		t.Fatalf("serial status = %d, want %d, body=%s", rec4.Code, http.StatusOK, rec4.Body.String())
	}

	updated, err = config.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig(updated serial) error = %v", err)
	}
	if !updated.Tools.Serial.Enabled {
		t.Fatalf("serial should be enabled: %#v", updated.Tools.Serial)
	}

	recSelf := httptest.NewRecorder()
	reqSelf := httptest.NewRequest(
		http.MethodPut,
		"/api/tools/self/state",
		bytes.NewBufferString(`{"enabled":true,"write":true}`),
	)
	reqSelf.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(recSelf, reqSelf)
	if recSelf.Code != http.StatusOK {
		t.Fatalf("self status = %d, want %d, body=%s", recSelf.Code, http.StatusOK, recSelf.Body.String())
	}

	updated, err = config.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig(updated self) error = %v", err)
	}
	if !updated.Tools.Self.Enabled || !updated.Tools.Self.Write {
		t.Fatalf("self should be enabled with write mode: %#v", updated.Tools.Self)
	}

	recSelfWriteOff := httptest.NewRecorder()
	reqSelfWriteOff := httptest.NewRequest(
		http.MethodPut,
		"/api/tools/self/state",
		bytes.NewBufferString(`{"enabled":true,"write":false}`),
	)
	reqSelfWriteOff.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(recSelfWriteOff, reqSelfWriteOff)
	if recSelfWriteOff.Code != http.StatusOK {
		t.Fatalf(
			"self write-off status = %d, want %d, body=%s",
			recSelfWriteOff.Code,
			http.StatusOK,
			recSelfWriteOff.Body.String(),
		)
	}

	updated, err = config.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig(updated self write-off) error = %v", err)
	}
	if !updated.Tools.Self.Enabled || updated.Tools.Self.Write {
		t.Fatalf("self should stay enabled with write mode off: %#v", updated.Tools.Self)
	}
}

func TestHandleUpdateToolState_RejectsWriteForNonSelfTool(t *testing.T) {
	configPath, cleanup := setupOAuthTestEnv(t)
	defer cleanup()

	h := NewHandler(configPath)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(
		http.MethodPut,
		"/api/tools/exec/state",
		bytes.NewBufferString(`{"enabled":true,"write":true}`),
	)
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusBadRequest, rec.Body.String())
	}
}

func TestHandleListTools_ReportsWebSearchEnabledWhenToolIsOn(t *testing.T) {
	tests := []struct {
		name         string
		preferNative bool
	}{
		{name: "without prefer_native", preferNative: false},
		{name: "with prefer_native", preferNative: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			configPath, cleanup := setupOAuthTestEnv(t)
			defer cleanup()

			cfg, err := config.LoadConfig(configPath)
			if err != nil {
				t.Fatalf("LoadConfig() error = %v", err)
			}
			cfg.Tools.Web.PreferNative = tt.preferNative
			cfg.Tools.Web.Provider = "brave"
			cfg.Tools.Web.Brave.Enabled = true
			cfg.Tools.Web.Brave.SetAPIKeys(nil)
			if err := config.SaveConfig(configPath, cfg); err != nil {
				t.Fatalf("SaveConfig() error = %v", err)
			}

			h := NewHandler(configPath)
			mux := http.NewServeMux()
			h.RegisterRoutes(mux)

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/tools", nil)
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
			}

			var resp toolSupportResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("Unmarshal() error = %v", err)
			}

			for _, tool := range resp.Tools {
				if tool.Name != "web_search" {
					continue
				}
				if tool.Status != "enabled" || tool.ReasonCode != "" {
					t.Fatalf("web_search = %#v, want enabled with no reason code", tool)
				}
				return
			}

			t.Fatal("expected web_search in response")
		})
	}
}

func TestHandleGetWebSearchConfig(t *testing.T) {
	configPath, cleanup := setupOAuthTestEnv(t)
	defer cleanup()

	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	cfg.Tools.Web.PreferNative = false
	cfg.Tools.Web.Provider = "firecrawl"
	cfg.Tools.Web.MultiConcurrency = 4
	cfg.Tools.Web.Firecrawl.Enabled = true
	cfg.Tools.Web.Firecrawl.MaxResults = 6
	cfg.Tools.Web.Brave.Enabled = true
	cfg.Tools.Web.Brave.SetAPIKey("brave-test-key")
	if err := config.SaveConfig(configPath, cfg); err != nil {
		t.Fatalf("SaveConfig() error = %v", err)
	}

	h := NewHandler(configPath)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/tools/web-search-config", nil)
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}

	var resp webSearchConfigResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if resp.Provider != "firecrawl" {
		t.Fatalf("provider = %q, want firecrawl", resp.Provider)
	}
	if resp.CurrentService != "firecrawl" {
		t.Fatalf("current_service = %q, want firecrawl", resp.CurrentService)
	}
	if resp.MultiConcurrency != 4 {
		t.Fatalf("multi_concurrency = %d, want 4", resp.MultiConcurrency)
	}
	foundMulti := false
	for _, provider := range resp.Providers {
		if provider.ID == "multi" {
			foundMulti = true
			if !provider.Configured {
				t.Fatal("multi provider should be configured when Firecrawl is ready")
			}
		}
	}
	if !foundMulti {
		t.Fatal("expected multi provider option")
	}
	if !resp.Settings["brave"].APIKeySet {
		t.Fatalf("brave api_key_set should be true: %#v", resp.Settings["brave"])
	}
}

func TestHandleGetWebSearchConfig_DoesNotExposeNativeAsCurrentService(t *testing.T) {
	configPath, cleanup := setupOAuthTestEnv(t)
	defer cleanup()

	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	cfg.Tools.Web.PreferNative = true
	cfg.Tools.Web.Provider = "brave"
	cfg.Tools.Web.Keenable.Enabled = false
	cfg.Tools.Web.Firecrawl.Enabled = false
	cfg.Tools.Web.Brave.Enabled = true
	cfg.Tools.Web.Brave.SetAPIKeys(nil)
	if err := config.SaveConfig(configPath, cfg); err != nil {
		t.Fatalf("SaveConfig() error = %v", err)
	}

	h := NewHandler(configPath)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/tools/web-search-config", nil)
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}

	var resp webSearchConfigResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if !resp.PreferNative {
		t.Fatal("prefer_native should remain true in response")
	}
	if resp.CurrentService != "" {
		t.Fatalf("current_service = %q, want empty when no external provider is ready", resp.CurrentService)
	}
}

func TestHandleUpdateWebSearchConfig(t *testing.T) {
	configPath, cleanup := setupOAuthTestEnv(t)
	defer cleanup()

	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	cfg.Tools.Web.Brave.SetAPIKeys([]string{"brave-old-1", "brave-old-2"})
	if saveErr := config.SaveConfig(configPath, cfg); saveErr != nil {
		t.Fatalf("SaveConfig() error = %v", saveErr)
	}

	h := NewHandler(configPath)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(
		http.MethodPut,
		"/api/tools/web-search-config",
		bytes.NewBufferString(`{
			"provider":"brave",
			"multi_concurrency":4,
			"prefer_native":false,
			"proxy":"http://127.0.0.1:7890",
			"settings":{
				"firecrawl":{"enabled":true,"max_results":4},
				"brave":{"enabled":true,"max_results":7,"api_key":"brave-new-key"},
				"keenable":{"enabled":false,"max_results":3}
			}
		}`),
	)
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}

	updated, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if updated.Tools.Web.Provider != "brave" {
		t.Fatalf("provider = %q, want brave", updated.Tools.Web.Provider)
	}
	if updated.Tools.Web.MultiConcurrency != 4 {
		t.Fatalf("multi_concurrency = %d, want 4", updated.Tools.Web.MultiConcurrency)
	}
	if updated.Tools.Web.PreferNative {
		t.Fatal("prefer_native should be false after update")
	}
	if updated.Tools.Web.Proxy != "http://127.0.0.1:7890" {
		t.Fatalf("proxy = %q", updated.Tools.Web.Proxy)
	}
	if !updated.Tools.Web.Firecrawl.Enabled || updated.Tools.Web.Firecrawl.MaxResults != 4 {
		t.Fatalf("firecrawl config not updated: %#v", updated.Tools.Web.Firecrawl)
	}
	if updated.Tools.Web.Keenable.Enabled || updated.Tools.Web.Keenable.MaxResults != 3 {
		t.Fatalf("keenable config not updated: %#v", updated.Tools.Web.Keenable)
	}
	if !updated.Tools.Web.Brave.Enabled || updated.Tools.Web.Brave.MaxResults != 7 {
		t.Fatalf("brave config not updated: %#v", updated.Tools.Web.Brave)
	}
	if updated.Tools.Web.Brave.APIKey() != "brave-new-key" {
		t.Fatalf("brave api key not updated")
	}
}

func TestHandleUpdateWebSearchConfig_PreservesAndReplacesMultiKeys(t *testing.T) {
	configPath, cleanup := setupOAuthTestEnv(t)
	defer cleanup()

	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	cfg.Tools.Web.Brave.SetAPIKeys([]string{"brave-old-1", "brave-old-2"})
	if saveErr := config.SaveConfig(configPath, cfg); saveErr != nil {
		t.Fatalf("SaveConfig() error = %v", saveErr)
	}

	h := NewHandler(configPath)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(
		http.MethodPut,
		"/api/tools/web-search-config",
		bytes.NewBufferString(`{
			"provider":"auto",
			"prefer_native":true,
			"proxy":"",
			"settings":{
				"brave":{"enabled":true,"max_results":7}
			}
		}`),
	)
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}

	updated, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if got := updated.Tools.Web.Brave.APIKeys.Values(); len(got) != 2 ||
		got[0] != "brave-old-1" || got[1] != "brave-old-2" {
		t.Fatalf("brave api keys should be preserved, got %#v", got)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(
		http.MethodPut,
		"/api/tools/web-search-config",
		bytes.NewBufferString(`{
			"provider":"auto",
			"prefer_native":true,
			"proxy":"",
			"settings":{
				"brave":{"enabled":true,"max_results":7,"api_keys":["brave-new-1","brave-new-2","brave-new-1"]}
			}
		}`),
	)
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}

	updated, err = config.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if got := updated.Tools.Web.Brave.APIKeys.Values(); len(got) != 2 ||
		got[0] != "brave-new-1" || got[1] != "brave-new-2" {
		t.Fatalf("brave api keys should be replaced by api_keys, got %#v", got)
	}
}

func TestWebSearchProviderCatalogMatchesConfig(t *testing.T) {
	configured := make(map[string]bool, len(config.WebSearchProviderNames()))
	for _, name := range config.WebSearchProviderNames() {
		configured[name] = true
	}
	seen := make(map[string]bool, len(webSearchProviderCatalog))
	for _, meta := range webSearchProviderCatalog {
		if seen[meta.ID] {
			t.Fatalf("duplicate UI provider %q", meta.ID)
		}
		seen[meta.ID] = true
		switch meta.ID {
		case "auto", "multi":
		default:
			if !configured[meta.ID] {
				t.Fatalf("UI provider %q is not in config.WebSearchProviderNames()", meta.ID)
			}
		}
	}
	for name := range configured {
		if !seen[name] {
			t.Fatalf("config provider %q is missing from the UI catalog", name)
		}
	}
}

func TestNormalizeWebSearchProvider_Multi(t *testing.T) {
	got, ok := config.NormalizeWebSearchProviderName(" Multi ")
	if !ok || got != "multi" {
		t.Fatalf("NormalizeWebSearchProviderName() = %q, %v, want multi, true", got, ok)
	}
}

func TestResolveCurrentWebSearchProvider_MultiMode(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Web.Provider = "multi"

	if got := resolveCurrentWebSearchProvider(cfg); got != "multi" {
		t.Fatalf("resolveCurrentWebSearchProvider() = %q, want multi", got)
	}
}

func TestResolveCurrentWebSearchProvider_PrefersConfiguredProvidersInAutoMode(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Web.Provider = "auto"
	cfg.Tools.Web.Brave.Enabled = true
	cfg.Tools.Web.Brave.SetAPIKey("brave-test-key")

	if got := resolveCurrentWebSearchProvider(cfg); got != "brave" {
		t.Fatalf("resolveCurrentWebSearchProvider() = %q, want brave", got)
	}
}

func TestResolveCurrentWebSearchProvider_DefaultUsesKeylessProvider(t *testing.T) {
	cfg := config.DefaultConfig()
	if got := resolveCurrentWebSearchProvider(cfg); got != "keenable" {
		t.Fatalf("resolveCurrentWebSearchProvider() = %q, want keenable on a fresh keyless config", got)
	}
}

func TestResolveCurrentWebSearchProvider_FallsBackWhenExplicitProviderUnavailable(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Web.Provider = "brave"
	cfg.Tools.Web.Brave.Enabled = true
	cfg.Tools.Web.Keenable.Enabled = false
	cfg.Tools.Web.Firecrawl.Enabled = false
	cfg.Tools.Web.SearXNG.Enabled = true
	cfg.Tools.Web.SearXNG.BaseURL = "http://localhost:8888"

	if got := resolveCurrentWebSearchProvider(cfg); got != "searxng" {
		t.Fatalf("resolveCurrentWebSearchProvider() = %q, want searxng", got)
	}
}

func TestResolveCurrentWebSearchProvider_FallsBackWhenProviderIsUnknown(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Web.Provider = "totally_unknown"
	cfg.Tools.Web.Keenable.Enabled = false
	cfg.Tools.Web.Firecrawl.Enabled = false
	cfg.Tools.Web.SearXNG.Enabled = true
	cfg.Tools.Web.SearXNG.BaseURL = "http://localhost:8888"

	if got := resolveCurrentWebSearchProvider(cfg); got != "searxng" {
		t.Fatalf("resolveCurrentWebSearchProvider() = %q, want searxng", got)
	}
}

func TestResolveCurrentWebSearchProvider_IgnoresPreferNativeInConfigView(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.ModelList = []*config.ModelConfig{{
		ModelName: "custom-default",
		Model:     "openai/gpt-4o",
		APIKeys:   config.SimpleSecureStrings("sk-default"),
	}}
	cfg.Agents.Defaults.ModelName = "custom-default"
	cfg.Tools.Web.PreferNative = true
	cfg.Tools.Web.Provider = "brave"
	cfg.Tools.Web.Keenable.Enabled = false
	cfg.Tools.Web.Firecrawl.Enabled = false
	cfg.Tools.Web.Brave.Enabled = true

	if got := resolveCurrentWebSearchProvider(cfg); got != "" {
		t.Fatalf("resolveCurrentWebSearchProvider() = %q, want empty when only native search would be available", got)
	}
}

func TestTodoToolSupportAndToggle(t *testing.T) {
	cfg := config.DefaultConfig()
	for _, enabled := range []bool{true, false, true} {
		if err := cfg.SetToolEnabled("todo", enabled); err != nil {
			t.Fatal(err)
		}
		if cfg.Tools.IsToolEnabled("todo") != enabled {
			t.Fatal("todo toggle not applied")
		}
		found := false
		for _, item := range buildToolSupport(cfg) {
			if item.Name != "todo" {
				continue
			}
			found = true
			want := "disabled"
			if enabled {
				want = "enabled"
			}
			if item.Status != want {
				t.Fatalf("status = %s, want %s", item.Status, want)
			}
		}
		if !found {
			t.Fatal("todo missing from catalog")
		}
	}
}

func TestToolCatalogIncludesRuntimeTools(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Agents.List = []config.AgentConfig{{ID: "main"}, {ID: "helper"}}
	cfg.Agents.Defaults.ContextManager = "seahorse"

	items := make(map[string]toolSupportItem, len(config.ToolCatalog()))
	for _, item := range buildToolSupport(cfg) {
		items[item.Name] = item
	}

	for _, name := range []string{
		"read_file", "write_file", "edit_file", "append_file", "delete_file", "list_dir", "search_files", "exec",
		"cron", "web_search", "web_fetch", "message", "reaction", "send_file", "load_image",
		"send_tts", "image_generate", "find_skills", "install_skill", "spawn", "subagent",
		"spawn_status", "self", "todo", "memory", "short_grep", "short_expand",
		"i2c", "spi", "serial", "tool_search", "tool_describe", "tool_call",
	} {
		if _, ok := items[name]; !ok {
			t.Errorf("tool %q missing from catalog", name)
		}
	}

	for _, name := range []string{"short_grep", "short_expand"} {
		item, ok := items[name]
		if !ok {
			continue
		}
		if !item.ReadOnly {
			t.Errorf("%s should be read-only", name)
		}
	}

	if items["reaction"].Status != "disabled" {
		t.Errorf("reaction status = %q, want disabled by default", items["reaction"].Status)
	}
	if items["reaction"].ReadOnly {
		t.Error("reaction should be toggleable from the web UI")
	}
	if items["todo"].Status != "disabled" {
		t.Errorf("todo status = %q, want disabled by default", items["todo"].Status)
	}
	if items["todo"].ReadOnly {
		t.Error("todo should be toggleable from the web UI")
	}
	if items["short_grep"].Status != "enabled" || items["short_expand"].Status != "enabled" {
		t.Errorf("seahorse tools should be enabled: grep=%q expand=%q",
			items["short_grep"].Status, items["short_expand"].Status)
	}
	if items["subagent"].Status != "enabled" {
		t.Errorf("subagent status = %q, want enabled", items["subagent"].Status)
	}
}

func TestToolCatalogDerivedStates(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Spawn.Enabled = false
	cfg.Tools.SpawnStatus.Enabled = false
	cfg.Tools.Subagent.Enabled = true

	items := make(map[string]toolSupportItem, len(config.ToolCatalog()))
	for _, item := range buildToolSupport(cfg) {
		items[item.Name] = item
	}
	if items["subagent"].Status != "blocked" || items["subagent"].ReasonCode != "requires_spawn" {
		t.Fatalf("subagent = %#v, want blocked/requires_spawn", items["subagent"])
	}
	if items["short_grep"].Status != "disabled" {
		t.Fatalf("short_grep status = %q, want disabled without seahorse", items["short_grep"].Status)
	}

	if err := cfg.SetToolEnabled("subagent", true); err != nil {
		t.Fatal(err)
	}
	if !cfg.Tools.Spawn.Enabled {
		t.Fatal("enabling subagent should re-enable spawn when no other subagent tool is active")
	}
}

func TestToolCatalogNewToggles(t *testing.T) {
	tests := []struct {
		name    string
		enabled func(*config.Config) bool
	}{
		{name: "search_files", enabled: func(c *config.Config) bool { return c.Tools.SearchFiles.Enabled }},
		{name: "load_image", enabled: func(c *config.Config) bool { return c.Tools.LoadImage.Enabled }},
		{name: "send_tts", enabled: func(c *config.Config) bool { return c.Tools.SendTTS.Enabled }},
		{name: "reaction", enabled: func(c *config.Config) bool { return c.Tools.Reaction.Enabled }},
		{name: "image_generate", enabled: func(c *config.Config) bool { return c.Tools.ImageGenerate.Enabled }},
		{name: "memory", enabled: func(c *config.Config) bool { return c.Agents.Defaults.Memory.Enabled }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			for _, enabled := range []bool{false, true} {
				if err := cfg.SetToolEnabled(tt.name, enabled); err != nil {
					t.Fatalf("SetToolEnabled(%q, %v): %v", tt.name, enabled, err)
				}
				if got := tt.enabled(cfg); got != enabled {
					t.Fatalf("enabled(%q) = %v, want %v", tt.name, got, enabled)
				}

				var status string
				for _, item := range buildToolSupport(cfg) {
					if item.Name == tt.name {
						status = item.Status
						break
					}
				}
				want := "enabled"
				if !enabled {
					want = "disabled"
				}
				if status != want {
					t.Fatalf("status = %q, want %q", status, want)
				}
			}
		})
	}
}

func TestToolCatalogSessionSearchStates(t *testing.T) {
	tests := []struct {
		name          string
		enabled       bool
		contextMgr    string
		wantStatus    string
		wantReasonKey string
	}{
		{"legacy default", true, "", "enabled", ""},
		{"legacy explicit", true, "legacy", "enabled", ""},
		{"seahorse blocks", true, "seahorse", "blocked", "requires_legacy_context_manager"},
		{"switched off", false, "", "disabled", ""},
		{"switched off under seahorse", false, "seahorse", "disabled", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Tools.SessionSearch.Enabled = tt.enabled
			cfg.Agents.Defaults.ContextManager = tt.contextMgr

			var got *toolSupportItem
			for _, item := range buildToolSupport(cfg) {
				if item.Name == "session_search" {
					got = &item
				}
			}
			if got == nil {
				t.Fatal("session_search missing from the catalog")
			}
			if got.Status != tt.wantStatus || got.ReasonCode != tt.wantReasonKey {
				t.Fatalf("session_search = %q/%q, want %q/%q",
					got.Status, got.ReasonCode, tt.wantStatus, tt.wantReasonKey)
			}
			if got.ReadOnly {
				t.Fatal("session_search must be toggleable from the web UI")
			}
		})
	}
}
