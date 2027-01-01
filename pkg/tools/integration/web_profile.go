package integrationtools

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

var webSearchEntryPattern = regexp.MustCompile(`^\d+\. (.*)$`)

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
// portable web.search result profile.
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
		projected["items"] = webSearchProfileItems(result.ForLLM)
	}
	return toolshared.ToolProfileResult{Name: input.Name, Input: input.Input, Result: projected}, true
}

func webSearchProfileItems(text string) []any {
	items := []any{}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); {
		match := webSearchEntryPattern.FindStringSubmatch(lines[i])
		if match == nil {
			i++
			continue
		}
		title := strings.TrimSpace(match[1])
		i++
		resultURL := ""
		if i < len(lines) && strings.HasPrefix(lines[i], " ") {
			candidate := strings.TrimSpace(lines[i])
			if candidate != "" {
				resultURL = candidate
				i++
			}
		}
		var details []string
		for i < len(lines) && webSearchEntryPattern.FindStringSubmatch(lines[i]) == nil {
			if detail := strings.TrimSpace(lines[i]); detail != "" {
				details = append(details, detail)
			}
			i++
		}
		if resultURL == "" {
			continue
		}
		item := map[string]any{
			"url":   resultURL,
			"title": title,
		}
		if snippet := strings.Join(details, "\n"); snippet != "" {
			item["snippet"] = snippet
		}
		items = append(items, item)
	}
	return items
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
// portable web.fetch result profile. When the HTTP status is unavailable the
// profile is omitted.
func (t *WebFetchTool) PortableToolProfileResult(
	args map[string]any,
	result *toolshared.ToolResult,
) (toolshared.ToolProfileResult, bool) {
	input, ok := t.PortableToolProfile(args)
	if !ok || result == nil {
		return toolshared.ToolProfileResult{}, false
	}
	header, body, _ := strings.Cut(result.ForLLM, "\n\n")
	if !strings.HasPrefix(header, "URL: ") {
		return toolshared.ToolProfileResult{}, false
	}
	status := 0
	for _, line := range strings.Split(header, "\n") {
		if value, ok := strings.CutPrefix(line, "Status: "); ok {
			parsed, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil {
				return toolshared.ToolProfileResult{}, false
			}
			status = parsed
		}
	}
	if status < 100 || status > 599 {
		return toolshared.ToolProfileResult{}, false
	}
	return toolshared.ToolProfileResult{
		Name:  input.Name,
		Input: input.Input,
		Result: map[string]any{
			"status_code": status,
			"content": []any{
				map[string]any{"type": "text", "text": body},
			},
		},
	}, true
}
