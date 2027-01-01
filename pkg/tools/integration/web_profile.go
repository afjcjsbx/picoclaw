package integrationtools

import (
	"net/url"
	"strings"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// PortableToolProfile projects web_search into the Agent Plugins 1.1.0
// web.search tool profile.
func (t *WebSearchTool) PortableToolProfile(args map[string]any) (toolshared.ToolProfile, bool) {
	query, ok := args["query"].(string)
	query = strings.TrimSpace(query)
	if !ok || query == "" {
		return toolshared.ToolProfile{}, false
	}
	return toolshared.ToolProfile{
		Name:  toolshared.ProfileWebSearch,
		Input: map[string]any{"queries": []string{query}},
	}, true
}

// PortableToolProfileResult projects a completed web_search call into the
// portable web.search result profile using the structured sources captured by
// the tool instead of re-parsing its rendered text.
func (t *WebSearchTool) PortableToolProfileResult(
	args map[string]any,
	result *toolshared.ToolResult,
) (toolshared.ToolProfileResult, bool) {
	input, ok := t.PortableToolProfile(args)
	if !ok || result == nil {
		return toolshared.ToolProfileResult{}, false
	}
	projected := map[string]any{}
	if result.IsError {
		projected["error"] = result.ContentForLLM()
	} else {
		if result.PortableProfile == nil || result.PortableProfile.WebSearch == nil {
			return toolshared.ToolProfileResult{}, false
		}
		items := []any{}
		for _, item := range result.PortableProfile.WebSearch.Items {
			if strings.TrimSpace(item.URL) == "" {
				continue
			}
			entry := map[string]any{
				"url":   item.URL,
				"title": item.Title,
			}
			if item.Snippet != "" {
				entry["snippet"] = item.Snippet
			}
			items = append(items, entry)
		}
		projected["items"] = items
	}
	return toolshared.ToolProfileResult{Name: input.Name, Input: input.Input, Result: projected}, true
}

// PortableToolProfile projects web_fetch into the Agent Plugins 1.1.0
// web.fetch tool profile.
func (t *WebFetchTool) PortableToolProfile(args map[string]any) (toolshared.ToolProfile, bool) {
	rawURL, ok := args["url"].(string)
	if !ok || strings.TrimSpace(rawURL) == "" {
		return toolshared.ToolProfile{}, false
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed == nil || parsed.Host == "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") {
		return toolshared.ToolProfile{}, false
	}
	return toolshared.ToolProfile{
		Name:  toolshared.ProfileWebFetch,
		Input: map[string]any{"url": rawURL},
	}, true
}

// PortableToolProfileResult projects a completed web_fetch call into the
// portable web.fetch result profile using the structured HTTP status and
// content captured by the tool. When the HTTP status is unavailable the
// profile is omitted.
func (t *WebFetchTool) PortableToolProfileResult(
	args map[string]any,
	result *toolshared.ToolResult,
) (toolshared.ToolProfileResult, bool) {
	input, ok := t.PortableToolProfile(args)
	if !ok || result == nil || result.PortableProfile == nil || result.PortableProfile.WebFetch == nil {
		return toolshared.ToolProfileResult{}, false
	}
	webFetch := result.PortableProfile.WebFetch
	status := webFetch.StatusCode
	if status < 100 || status > 599 {
		return toolshared.ToolProfileResult{}, false
	}
	return toolshared.ToolProfileResult{
		Name:  input.Name,
		Input: input.Input,
		Result: map[string]any{
			"status_code": status,
			"content": []any{
				map[string]any{"type": "text", "text": webFetch.Content},
			},
		},
	}, true
}
