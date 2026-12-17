//go:build !no_mcp

package integrationtools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fakeMCPResourceManager struct {
	resources map[string][]*mcp.Resource
	templates map[string][]*mcp.ResourceTemplate
	contents  map[string][]*mcp.ResourceContents
}

func (f *fakeMCPResourceManager) ListResources(
	_ context.Context,
	server string,
) ([]*mcp.Resource, []*mcp.ResourceTemplate, error) {
	return f.resources[server], f.templates[server], nil
}

func (f *fakeMCPResourceManager) ReadResource(_ context.Context, server, uri string) (*mcp.ReadResourceResult, error) {
	return &mcp.ReadResourceResult{Contents: f.contents[server+uri]}, nil
}

func (f *fakeMCPResourceManager) ResourceCapableServers() []string {
	return []string{"a", "b"}
}

func TestMCPListResourcesRespectsAgentAllowlist(t *testing.T) {
	manager := &fakeMCPResourceManager{
		resources: map[string][]*mcp.Resource{
			"a": {{URI: "memory://a/one", Name: "one", Description: "A resource"}},
			"b": {{URI: "memory://b/two", Name: "two"}},
		},
		templates: map[string][]*mcp.ResourceTemplate{
			"a": {{URITemplate: "memory://a/{id}", Name: "item"}},
		},
	}
	tool := NewMCPListResourcesTool(manager, t.TempDir(), func(server string) bool { return server == "a" })
	result := tool.Execute(context.Background(), map[string]any{})
	if result.IsError || !strings.Contains(result.ForLLM, "memory://a/one") ||
		!strings.Contains(result.ForLLM, "memory://a/{id}") {
		t.Fatalf("list result = %#v", result)
	}
	if strings.Contains(result.ForLLM, "memory://b/two") || strings.Contains(result.ForLLM, "`b`") {
		t.Fatalf("result leaked disallowed server: %q", result.ForLLM)
	}
	denied := tool.Execute(context.Background(), map[string]any{"server": "b"})
	if !denied.IsError {
		t.Fatalf("disallowed server read succeeded: %#v", denied)
	}
}

func TestMCPReadResourceSpillsLargeTextToArtifact(t *testing.T) {
	workspace := t.TempDir()
	big := strings.Repeat("resource line\n", 200)
	manager := &fakeMCPResourceManager{
		contents: map[string][]*mcp.ResourceContents{
			"docs" + "memory://big": {{
				URI:      "memory://big",
				MIMEType: "text/plain",
				Text:     big,
			}},
		},
	}
	tool := NewMCPReadResourceTool(manager, workspace, nil)
	tool.SetMaxInlineTextRunes(200)
	result := tool.Execute(context.Background(), map[string]any{
		"server": "docs",
		"uri":    "memory://big",
	})
	if result.IsError {
		t.Fatalf("read result error = %#v", result)
	}
	if !result.LargeResultSpilled || len(result.ArtifactTags) != 1 ||
		!strings.Contains(result.ForLLM, "saved as a local artifact") {
		t.Fatalf("large result = %#v", result)
	}
	path := strings.TrimSuffix(strings.TrimPrefix(result.ArtifactTags[0], "[file:"), "]")
	if !strings.HasPrefix(path, filepath.Join(workspace, ".artifacts", "mcp")) {
		t.Fatalf("artifact path = %q, want under workspace .artifacts/mcp", path)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "resource line") {
		t.Fatalf("artifact read error = %v, data len = %d", err, len(data))
	}
}

func TestMCPReadResourceSummarizesBinaryContent(t *testing.T) {
	manager := &fakeMCPResourceManager{
		contents: map[string][]*mcp.ResourceContents{
			"docs" + "memory://blob": {{
				URI:      "memory://blob",
				MIMEType: "application/octet-stream",
				Blob:     []byte{1, 2, 3},
			}},
		},
	}
	tool := NewMCPReadResourceTool(manager, t.TempDir(), nil)
	result := tool.Execute(context.Background(), map[string]any{
		"server": "docs",
		"uri":    "memory://blob",
	})
	if result.IsError || !strings.Contains(result.ForLLM, "binary resource content") ||
		!strings.Contains(result.ForLLM, "3 bytes omitted") {
		t.Fatalf("binary result = %#v", result)
	}
}
