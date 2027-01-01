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
	result, ok := tool.PortableToolProfileResult(
		map[string]any{"query": "x"},
		&toolshared.ToolResult{ForLLM: "found", MCPResultPresent: true},
	)
	if !ok {
		t.Fatal("missing mcp profile result")
	}
	mcpResult := result.Result
	if _, hasContent := mcpResult["content"]; !hasContent {
		t.Fatalf("result = %+v", mcpResult)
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
	errorResult, ok := tool.PortableToolProfileResult(
		map[string]any{"query": "x"},
		&toolshared.ToolResult{ForLLM: "server error", IsError: true, MCPResultPresent: true},
	)
	if !ok || errorResult.Result["isError"] != true {
		t.Fatalf("error result = %+v ok=%v", errorResult, ok)
	}
}
