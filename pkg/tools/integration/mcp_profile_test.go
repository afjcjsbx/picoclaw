//go:build !no_mcp

package integrationtools

import (
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestMCPPortableProfile(t *testing.T) {
	tool := &MCPTool{tool: &sdk.Tool{Name: "search"}}
	profile, ok := tool.PortableToolProfile(map[string]any{"query": "x"})
	if !ok || profile.Name != toolshared.ProfileMCP {
		t.Fatalf("profile = %+v ok=%v", profile, ok)
	}
	if profile.Input["name"] != "search" {
		t.Fatalf("input = %+v", profile.Input)
	}
	arguments, _ := profile.Input["arguments"].(map[string]any)
	if arguments["query"] != "x" {
		t.Fatalf("arguments = %+v", arguments)
	}
	completed := mcpCallToolResultObject(&sdk.CallToolResult{
		Content: []sdk.Content{
			&sdk.TextContent{Text: "found"},
			&sdk.ImageContent{MIMEType: "image/png", Data: []byte("png")},
		},
		StructuredContent: map[string]any{"answer": 42},
	})
	result, ok := tool.PortableToolProfileResult(
		map[string]any{"query": "x"},
		&toolshared.ToolResult{
			ForLLM: "found",
			PortableProfile: &toolshared.PortableProfile{
				MCPResultPresent:  true,
				MCPCallToolResult: completed,
			},
		},
	)
	if !ok {
		t.Fatal("missing mcp profile result")
	}
	mcpResult := result.Result
	content, _ := mcpResult["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("content = %+v", mcpResult["content"])
	}
	if text, _ := content[0].(map[string]any); text["type"] != "text" || text["text"] != "found" {
		t.Fatalf("text content = %+v", content[0])
	}
	if image, _ := content[1].(map[string]any); image["type"] != "image" || image["mimeType"] != "image/png" {
		t.Fatalf("image content = %+v", content[1])
	}
	structured, _ := mcpResult["structuredContent"].(map[string]any)
	if structured["answer"] == nil {
		t.Fatalf("structuredContent = %+v", mcpResult["structuredContent"])
	}
	if _, hasError := mcpResult["isError"]; hasError {
		t.Fatalf("success must omit isError: %+v", mcpResult)
	}
	if _, found := tool.PortableToolProfileResult(
		map[string]any{"query": "x"},
		&toolshared.ToolResult{ForLLM: "transport failed", IsError: true},
	); found {
		t.Fatal("transport failure must not carry the mcp profile")
	}
	errorObject := mcpCallToolResultObject(&sdk.CallToolResult{
		Content: []sdk.Content{&sdk.TextContent{Text: "server error"}},
		IsError: true,
	})
	errorResult, ok := tool.PortableToolProfileResult(
		map[string]any{"query": "x"},
		&toolshared.ToolResult{
			ForLLM:  "MCP tool returned error: server error",
			IsError: true,
			PortableProfile: &toolshared.PortableProfile{
				MCPResultPresent:  true,
				MCPCallToolResult: errorObject,
			},
		},
	)
	if !ok || errorResult.Result["isError"] != true {
		t.Fatalf("error result = %+v ok=%v", errorResult, ok)
	}
}
