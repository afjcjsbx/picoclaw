package config

import "strings"

// WebSearchProviderSettings is the editable configuration of one web-search
// provider. Secret values are never populated on read; APIKeySet only reports
// whether a credential is stored.
type WebSearchProviderSettings struct {
	Enabled    bool     `json:"enabled"`
	MaxResults int      `json:"max_results"`
	BaseURL    string   `json:"base_url,omitempty"`
	APIKey     string   `json:"api_key,omitempty"`
	APIKeys    []string `json:"api_keys,omitempty"`
	Model      string   `json:"model,omitempty"`
	APIKeySet  bool     `json:"api_key_set,omitempty"`
}

var webSearchProviderNames = []string{
	"gemini",
	"brave",
	"tavily",
	"kagi",
	"keenable",
	"firecrawl",
	"perplexity",
	"searxng",
	"glm_search",
	"baidu_search",
}

// WebSearchProviderNames returns the selectable web-search provider IDs.
//
// The returned slice is shared and must be treated as read-only.
func WebSearchProviderNames() []string {
	return webSearchProviderNames
}

// NormalizeWebSearchProviderName canonicalizes a provider name from the API.
// "auto" and "multi" are virtual providers and are accepted as-is.
func NormalizeWebSearchProviderName(provider string) (string, bool) {
	normalized := strings.ToLower(strings.TrimSpace(provider))
	switch normalized {
	case "", "auto":
		return "auto", true
	case "multi":
		return "multi", true
	}
	for _, name := range webSearchProviderNames {
		if normalized == name {
			return normalized, true
		}
	}
	return "", false
}

// SearchProviderSettings returns the editable settings of a provider. The
// secure values are represented by APIKeySet only.
func (w *WebToolsConfig) SearchProviderSettings(name string) (WebSearchProviderSettings, bool) {
	switch name {
	case "gemini":
		return WebSearchProviderSettings{
			Enabled:    w.Gemini.Enabled,
			MaxResults: w.Gemini.MaxResults,
			Model:      w.Gemini.Model,
			APIKeySet:  w.Gemini.APIKey.String() != "",
		}, true
	case "brave":
		return WebSearchProviderSettings{
			Enabled:    w.Brave.Enabled,
			MaxResults: w.Brave.MaxResults,
			APIKeySet:  len(w.Brave.APIKeys.Values()) > 0,
		}, true
	case "tavily":
		return WebSearchProviderSettings{
			Enabled:    w.Tavily.Enabled,
			MaxResults: w.Tavily.MaxResults,
			BaseURL:    w.Tavily.BaseURL,
			APIKeySet:  len(w.Tavily.APIKeys.Values()) > 0,
		}, true
	case "kagi":
		return WebSearchProviderSettings{
			Enabled:    w.Kagi.Enabled,
			MaxResults: w.Kagi.MaxResults,
			BaseURL:    w.Kagi.BaseURL,
			APIKeySet:  len(w.Kagi.APIKeys.Values()) > 0,
		}, true
	case "keenable":
		return WebSearchProviderSettings{
			Enabled:    w.Keenable.Enabled,
			MaxResults: w.Keenable.MaxResults,
			BaseURL:    w.Keenable.BaseURL,
			APIKeySet:  len(w.Keenable.APIKeys.Values()) > 0,
		}, true
	case "firecrawl":
		return WebSearchProviderSettings{
			Enabled:    w.Firecrawl.Enabled,
			MaxResults: w.Firecrawl.MaxResults,
			BaseURL:    w.Firecrawl.BaseURL,
			APIKeySet:  len(w.Firecrawl.APIKeys.Values()) > 0,
		}, true
	case "perplexity":
		return WebSearchProviderSettings{
			Enabled:    w.Perplexity.Enabled,
			MaxResults: w.Perplexity.MaxResults,
			APIKeySet:  len(w.Perplexity.APIKeys.Values()) > 0,
		}, true
	case "searxng":
		return WebSearchProviderSettings{
			Enabled:    w.SearXNG.Enabled,
			MaxResults: w.SearXNG.MaxResults,
			BaseURL:    w.SearXNG.BaseURL,
		}, true
	case "glm_search":
		return WebSearchProviderSettings{
			Enabled:    w.GLMSearch.Enabled,
			MaxResults: w.GLMSearch.MaxResults,
			BaseURL:    w.GLMSearch.BaseURL,
			APIKeySet:  w.GLMSearch.APIKey.String() != "",
		}, true
	case "baidu_search":
		return WebSearchProviderSettings{
			Enabled:    w.BaiduSearch.Enabled,
			MaxResults: w.BaiduSearch.MaxResults,
			BaseURL:    w.BaiduSearch.BaseURL,
			APIKeySet:  w.BaiduSearch.APIKey.String() != "",
		}, true
	default:
		return WebSearchProviderSettings{}, false
	}
}

// SetSearchProviderSettings applies editable provider settings. An omitted
// APIKey/APIKeys keeps the stored credential; an explicit empty APIKeys slice
// clears the list.
func (w *WebToolsConfig) SetSearchProviderSettings(name string, s WebSearchProviderSettings) bool {
	switch name {
	case "gemini":
		w.Gemini.Enabled = s.Enabled
		w.Gemini.MaxResults = s.MaxResults
		w.Gemini.Model = strings.TrimSpace(s.Model)
		if key := strings.TrimSpace(s.APIKey); key != "" {
			w.Gemini.APIKey = *NewSecureString(key)
		}
	case "brave":
		w.Brave.Enabled = s.Enabled
		w.Brave.MaxResults = s.MaxResults
		if keys, ok := normalizeWebSearchAPIKeys(s.APIKeys, s.APIKey); ok {
			w.Brave.SetAPIKeys(keys)
		}
	case "tavily":
		w.Tavily.Enabled = s.Enabled
		w.Tavily.MaxResults = s.MaxResults
		w.Tavily.BaseURL = strings.TrimSpace(s.BaseURL)
		if keys, ok := normalizeWebSearchAPIKeys(s.APIKeys, s.APIKey); ok {
			w.Tavily.SetAPIKeys(keys)
		}
	case "kagi":
		w.Kagi.Enabled = s.Enabled
		w.Kagi.MaxResults = s.MaxResults
		w.Kagi.BaseURL = strings.TrimSpace(s.BaseURL)
		if keys, ok := normalizeWebSearchAPIKeys(s.APIKeys, s.APIKey); ok {
			w.Kagi.SetAPIKeys(keys)
		}
	case "keenable":
		w.Keenable.Enabled = s.Enabled
		w.Keenable.MaxResults = s.MaxResults
		w.Keenable.BaseURL = strings.TrimSpace(s.BaseURL)
		if keys, ok := normalizeWebSearchAPIKeys(s.APIKeys, s.APIKey); ok {
			w.Keenable.SetAPIKeys(keys)
		}
	case "firecrawl":
		w.Firecrawl.Enabled = s.Enabled
		w.Firecrawl.MaxResults = s.MaxResults
		w.Firecrawl.BaseURL = strings.TrimSpace(s.BaseURL)
		if keys, ok := normalizeWebSearchAPIKeys(s.APIKeys, s.APIKey); ok {
			w.Firecrawl.SetAPIKeys(keys)
		}
	case "perplexity":
		w.Perplexity.Enabled = s.Enabled
		w.Perplexity.MaxResults = s.MaxResults
		if keys, ok := normalizeWebSearchAPIKeys(s.APIKeys, s.APIKey); ok {
			w.Perplexity.APIKeys = SimpleSecureStrings(keys...)
		}
	case "searxng":
		w.SearXNG.Enabled = s.Enabled
		w.SearXNG.MaxResults = s.MaxResults
		w.SearXNG.BaseURL = strings.TrimSpace(s.BaseURL)
	case "glm_search":
		w.GLMSearch.Enabled = s.Enabled
		w.GLMSearch.MaxResults = s.MaxResults
		w.GLMSearch.BaseURL = strings.TrimSpace(s.BaseURL)
		if key := strings.TrimSpace(s.APIKey); key != "" {
			w.GLMSearch.APIKey = *NewSecureString(key)
		}
	case "baidu_search":
		w.BaiduSearch.Enabled = s.Enabled
		w.BaiduSearch.MaxResults = s.MaxResults
		w.BaiduSearch.BaseURL = strings.TrimSpace(s.BaseURL)
		if key := strings.TrimSpace(s.APIKey); key != "" {
			w.BaiduSearch.APIKey = *NewSecureString(key)
		}
	default:
		return false
	}
	return true
}

func normalizeWebSearchAPIKeys(apiKeys []string, apiKey string) ([]string, bool) {
	if apiKeys != nil {
		keys := make([]string, 0, len(apiKeys))
		seen := make(map[string]struct{}, len(apiKeys))
		for _, key := range apiKeys {
			trimmed := strings.TrimSpace(key)
			if trimmed == "" {
				continue
			}
			if _, ok := seen[trimmed]; ok {
				continue
			}
			seen[trimmed] = struct{}{}
			keys = append(keys, trimmed)
		}
		return keys, true
	}
	if trimmed := strings.TrimSpace(apiKey); trimmed != "" {
		return []string{trimmed}, true
	}
	return nil, false
}
