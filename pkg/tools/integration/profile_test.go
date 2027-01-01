package integrationtools

import (
	"testing"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestWebSearchPortableProfile(t *testing.T) {
	tool := &WebSearchTool{}
	profile, ok := tool.PortableToolProfile(map[string]any{"query": "  portable hooks "})
	if !ok || profile.Name != toolshared.ProfileWebSearch {
		t.Fatalf("profile = %+v ok=%v", profile, ok)
	}
	queries, _ := profile.Input["queries"].([]string)
	if len(queries) != 1 || queries[0] != "portable hooks" {
		t.Fatalf("queries = %+v", profile.Input["queries"])
	}
	result, ok := tool.PortableToolProfileResult(
		map[string]any{"query": "portable hooks"},
		&toolshared.ToolResult{ForLLM: "Results for: portable hooks\n" +
			"1. First result\n   https://example.org/a\n   first snippet\n" +
			"2. Second result\n   https://example.org/b\n"},
	)
	if !ok {
		t.Fatal("missing web.search profile")
	}
	items, _ := result.Result["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("items = %+v", result.Result["items"])
	}
	first, _ := items[0].(map[string]any)
	if first["url"] != "https://example.org/a" || first["title"] != "First result" ||
		first["snippet"] != "first snippet" {
		t.Fatalf("first item = %+v", first)
	}
	second, _ := items[1].(map[string]any)
	if _, hasSnippet := second["snippet"]; hasSnippet {
		t.Fatalf("empty snippet must be omitted: %+v", second)
	}
	empty, ok := tool.PortableToolProfileResult(
		map[string]any{"query": "nothing"},
		&toolshared.ToolResult{ForLLM: "No results for: nothing"},
	)
	if !ok {
		t.Fatal("missing empty web.search profile")
	}
	emptyItems, _ := empty.Result["items"].([]any)
	if len(emptyItems) != 0 {
		t.Fatalf("empty items = %+v", emptyItems)
	}
	failed, ok := tool.PortableToolProfileResult(
		map[string]any{"query": "bad"},
		&toolshared.ToolResult{ForLLM: "search failed", IsError: true},
	)
	if !ok || failed.Result["error"] != "search failed" {
		t.Fatalf("failed = %+v ok=%v", failed, ok)
	}
}

func TestWebFetchPortableProfile(t *testing.T) {
	tool := &WebFetchTool{}
	profile, ok := tool.PortableToolProfile(map[string]any{"url": "https://example.org/docs"})
	if !ok || profile.Name != toolshared.ProfileWebFetch {
		t.Fatalf("profile = %+v ok=%v", profile, ok)
	}
	if _, found := tool.PortableToolProfile(map[string]any{"url": "/relative"}); found {
		t.Fatal("relative url must not match web.fetch")
	}
	result, ok := tool.PortableToolProfileResult(
		map[string]any{"url": "https://example.org/docs"},
		&toolshared.ToolResult{
			ForLLM: "URL: https://example.org/docs\nStatus: 404\nExtractor: text\nTruncated: false\nLength: 6\n\nnot found",
		},
	)
	if !ok || result.Result["status_code"] != 404 {
		t.Fatalf("result = %+v ok=%v", result, ok)
	}
	content, _ := result.Result["content"].([]any)
	block, _ := content[0].(map[string]any)
	if block["type"] != "text" || block["text"] != "not found" {
		t.Fatalf("content = %+v", result.Result["content"])
	}
	if _, ok := tool.PortableToolProfileResult(
		map[string]any{"url": "https://example.org/docs"},
		&toolshared.ToolResult{ForLLM: "request failed", IsError: true},
	); ok {
		t.Fatal("missing status must omit web.fetch profile")
	}
}
