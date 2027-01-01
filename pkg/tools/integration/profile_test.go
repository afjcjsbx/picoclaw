package integrationtools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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
		&toolshared.ToolResult{
			ForLLM: "Results for: portable hooks\n" +
				"1. First result\n   https://example.org/a\n   first snippet\n" +
				"2. Second result\n   https://example.org/b\n",
			PortableProfile: &toolshared.PortableProfile{
				WebSearch: &toolshared.WebSearchProfileResult{
					Items: []toolshared.WebSearchProfileItem{
						{URL: "https://example.org/a", Title: "First result", Snippet: "first snippet"},
						{URL: "https://example.org/b", Title: "Second result"},
					},
				},
			},
		},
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
		&toolshared.ToolResult{
			ForLLM: "No results for: nothing",
			PortableProfile: &toolshared.PortableProfile{
				WebSearch: &toolshared.WebSearchProfileResult{},
			},
		},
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
	if _, ok := tool.PortableToolProfileResult(
		map[string]any{"query": "prose only"},
		&toolshared.ToolResult{ForLLM: "1. Looks like a result\n   https://example.org/c"},
	); ok {
		t.Fatal("successful result without structured sources must omit web.search profile")
	}
}

func TestWebSearchProfileIncludesEveryStructuredSource(t *testing.T) {
	provider := searchProviderFunc(func(context.Context, string, int, string) (SearchOutput, error) {
		return buildSearchOutput("Results for: q", nil, []SearchResultItem{
			{Title: "First", URL: "https://example.org/a", Snippet: "one"},
			{Title: "Second", URL: "https://example.org/b"},
		}), nil
	})
	tool := &WebSearchTool{provider: provider, maxResults: 5}
	result := tool.Execute(
		toolshared.WithPortableProfileCapture(context.Background()),
		map[string]any{"query": "q"},
	)
	if result.IsError {
		t.Fatalf("Execute error: %s", result.ForLLM)
	}
	profile, ok := tool.PortableToolProfileResult(map[string]any{"query": "q"}, result)
	if !ok {
		t.Fatal("missing web.search profile")
	}
	items, _ := profile.Result["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("items = %+v, want every source", profile.Result["items"])
	}
	second, _ := items[1].(map[string]any)
	if second["url"] != "https://example.org/b" || second["title"] != "Second" {
		t.Fatalf("second item = %+v", second)
	}
	if _, hasSnippet := second["snippet"]; hasSnippet {
		t.Fatalf("empty snippet must be omitted: %+v", second)
	}
}

func TestPerplexitySearchIncludesCitationSources(t *testing.T) {
	provider := &PerplexitySearchProvider{
		keyPool: NewAPIKeyPool([]string{"k"}),
		client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			rec.WriteHeader(http.StatusOK)
			fmt.Fprint(rec, `{
				"choices":[{"message":{"content":"Free form answer without a numbered list."}}],
				"citations":["https://example.org/a","https://example.org/b"]
			}`)
			return rec.Result(), nil
		})},
	}
	output, err := provider.Search(context.Background(), "q", 5, "")
	if err != nil {
		t.Fatalf("Search error: %v", err)
	}
	if len(output.Items) != 2 {
		t.Fatalf("items = %+v, want citation sources", output.Items)
	}
	if output.Items[0].URL != "https://example.org/a" || output.Items[1].URL != "https://example.org/b" {
		t.Fatalf("items = %+v", output.Items)
	}
	tool := &WebSearchTool{provider: provider, maxResults: 5}
	result := tool.Execute(
		toolshared.WithPortableProfileCapture(context.Background()),
		map[string]any{"query": "q"},
	)
	profile, ok := tool.PortableToolProfileResult(map[string]any{"query": "q"}, result)
	if !ok {
		t.Fatal("missing web.search profile")
	}
	items, _ := profile.Result["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("profile items = %+v", profile.Result["items"])
	}
}

func TestWebFetchProfileIncludesAvailableStatusOnDiagnostics(t *testing.T) {
	withPrivateWebFetchHostsAllowed(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/payment":
			w.WriteHeader(http.StatusPaymentRequired)
			w.Write([]byte("pay up"))
		default:
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("<html><body></body></html>"))
		}
	}))
	defer server.Close()
	tool, err := NewWebFetchTool(50000, format, testFetchLimit)
	if err != nil {
		t.Fatalf("NewWebFetchTool: %v", err)
	}

	captureCtx := toolshared.WithPortableProfileCapture(context.Background())
	paymentURL := server.URL + "/payment"
	payment := tool.Execute(captureCtx, map[string]any{"url": paymentURL})
	paymentProfile, ok := tool.PortableToolProfileResult(map[string]any{"url": paymentURL}, payment)
	if !ok || paymentProfile.Result["status_code"] != http.StatusPaymentRequired {
		t.Fatalf("payment profile = %+v ok=%v", paymentProfile, ok)
	}

	emptyURL := server.URL + "/empty"
	empty := tool.Execute(captureCtx, map[string]any{"url": emptyURL})
	if !empty.IsError {
		t.Fatalf("empty page should be an error result: %+v", empty)
	}
	emptyProfile, ok := tool.PortableToolProfileResult(map[string]any{"url": emptyURL}, empty)
	if !ok || emptyProfile.Result["status_code"] != http.StatusOK {
		t.Fatalf("no-readable profile = %+v ok=%v", emptyProfile, ok)
	}
	content, _ := emptyProfile.Result["content"].([]any)
	block, _ := content[0].(map[string]any)
	if block["text"] != noReadableContentMessage {
		t.Fatalf("no-readable content = %+v", block)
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
			PortableProfile: &toolshared.PortableProfile{
				WebFetch: &toolshared.WebFetchProfileResult{
					StatusCode: 404,
					Content:    "not found",
				},
			},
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
	if _, ok := tool.PortableToolProfileResult(
		map[string]any{"url": "https://example.org/docs"},
		&toolshared.ToolResult{ForLLM: "URL: https://example.org/docs\nStatus: 200\n\nprose"},
	); ok {
		t.Fatal("result without structured fetch data must omit web.fetch profile")
	}
}
