package config

import "testing"

func TestDefaultConfig_KeylessWebSearchProvidersEnabled(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Tools.Web.Provider != "auto" {
		t.Fatalf("provider = %q, want auto", cfg.Tools.Web.Provider)
	}
	if !cfg.Tools.Web.Keenable.Enabled {
		t.Fatal("Keenable should be enabled by default so fresh installs can search without a key")
	}
	if !cfg.Tools.Web.Firecrawl.Enabled {
		t.Fatal("Firecrawl should be enabled by default so fresh installs can search without a key")
	}
	if cfg.Tools.Web.Firecrawl.BaseURL != "https://api.firecrawl.dev" {
		t.Fatalf("firecrawl base_url = %q, want https://api.firecrawl.dev", cfg.Tools.Web.Firecrawl.BaseURL)
	}
}

func TestWebSearchProviderSettingsRoundTrip(t *testing.T) {
	usesBaseURL := map[string]bool{
		"tavily": true, "kagi": true, "keenable": true, "firecrawl": true,
		"searxng": true, "glm_search": true, "baidu_search": true,
	}
	usesAPIKey := map[string]bool{
		"gemini": true, "brave": true, "tavily": true, "kagi": true,
		"keenable": true, "firecrawl": true, "perplexity": true, "glm_search": true, "baidu_search": true,
	}

	cfg := DefaultConfig()
	for _, name := range WebSearchProviderNames() {
		t.Run(name, func(t *testing.T) {
			input := WebSearchProviderSettings{
				Enabled:    true,
				MaxResults: 9,
				BaseURL:    "https://example.com/" + name,
				APIKey:     "secret-" + name,
				Model:      "model-" + name,
			}
			if !cfg.Tools.Web.SetSearchProviderSettings(name, input) {
				t.Fatalf("SetSearchProviderSettings(%q) rejected a catalog provider", name)
			}
			got, ok := cfg.Tools.Web.SearchProviderSettings(name)
			if !ok {
				t.Fatalf("SearchProviderSettings(%q) not found", name)
			}
			if !got.Enabled || got.MaxResults != 9 {
				t.Fatalf("common settings = %#v", got)
			}
			if got.APIKey != "" || got.APIKeys != nil {
				t.Fatalf("secret values must not be returned: %#v", got)
			}
			if got.APIKeySet != usesAPIKey[name] {
				t.Fatalf("api_key_set = %v, want %v", got.APIKeySet, usesAPIKey[name])
			}
			if usesBaseURL[name] && got.BaseURL != input.BaseURL {
				t.Fatalf("base_url = %q, want %q", got.BaseURL, input.BaseURL)
			}
			if name == "gemini" && got.Model != input.Model {
				t.Fatalf("model = %q, want %q", got.Model, input.Model)
			}
		})
	}
}

func TestWebSearchProviderSettingsPreservesOrClearsKeys(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Tools.Web.Brave.SetAPIKeys([]string{"a", "b"})

	// Omitted keys preserve stored credentials.
	if !cfg.Tools.Web.SetSearchProviderSettings("brave", WebSearchProviderSettings{Enabled: true}) {
		t.Fatal("brave update rejected")
	}
	if got := cfg.Tools.Web.Brave.APIKeys.Values(); len(got) != 2 {
		t.Fatalf("api keys = %#v, want preserved", got)
	}

	// An explicit empty list clears them.
	if !cfg.Tools.Web.SetSearchProviderSettings(
		"brave",
		WebSearchProviderSettings{Enabled: true, APIKeys: []string{}},
	) {
		t.Fatal("brave update rejected")
	}
	if got := cfg.Tools.Web.Brave.APIKeys.Values(); len(got) != 0 {
		t.Fatalf("api keys = %#v, want cleared", got)
	}
}

func TestNormalizeWebSearchProviderName(t *testing.T) {
	tests := map[string]string{
		"":            "auto",
		" Auto ":      "auto",
		"multi":       "multi",
		"GEMINI":      "gemini",
		" glm_search": "glm_search",
	}
	for input, want := range tests {
		got, ok := NormalizeWebSearchProviderName(input)
		if !ok || got != want {
			t.Fatalf("NormalizeWebSearchProviderName(%q) = %q, %v, want %q", input, got, ok, want)
		}
	}
	if _, ok := NormalizeWebSearchProviderName("unknown"); ok {
		t.Fatal("unknown provider should be rejected")
	}
}
