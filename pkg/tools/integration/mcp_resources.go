//go:build !no_mcp

package integrationtools

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/textutil"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

const (
	MCPListResourcesToolName = "list_resources"
	MCPReadResourceToolName  = "read_resource"
)

// MCPResourceManager is the subset of the MCP manager used by the resource
// tools. Keeping it separate from MCPManager leaves existing tool mocks intact.
type MCPResourceManager interface {
	ListResources(ctx context.Context, serverName string) ([]*mcp.Resource, []*mcp.ResourceTemplate, error)
	ReadResource(ctx context.Context, serverName, uri string) (*mcp.ReadResourceResult, error)
	ResourceCapableServers() []string
}

type MCPListResourcesTool struct {
	manager     MCPResourceManager
	workspace   string
	allowServer func(string) bool
}

func NewMCPListResourcesTool(
	manager MCPResourceManager,
	workspace string,
	allowServer func(string) bool,
) *MCPListResourcesTool {
	return &MCPListResourcesTool{
		manager:     manager,
		workspace:   strings.TrimSpace(workspace),
		allowServer: allowServer,
	}
}

func (*MCPListResourcesTool) Name() string { return MCPListResourcesToolName }

func (*MCPListResourcesTool) Description() string {
	return "List resources and resource templates exposed by connected MCP servers. Pass server to narrow the listing, then use read_resource with a server and URI."
}

func (*MCPListResourcesTool) Parameters() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"server": map[string]any{
				"type":        "string",
				"description": "Optional MCP server name. When omitted, all resource-capable servers are listed.",
			},
		},
	}
}

func (*MCPListResourcesTool) PromptMetadata() toolshared.PromptMetadata {
	return toolshared.PromptMetadata{
		Layer:  toolshared.ToolPromptLayerCapability,
		Slot:   toolshared.ToolPromptSlotMCP,
		Source: "mcp:resources",
	}
}

func (t *MCPListResourcesTool) SetWorkspace(workspace string) {
	t.workspace = strings.TrimSpace(workspace)
}

func (t *MCPListResourcesTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	if t == nil || t.manager == nil {
		return toolshared.ErrorResult("MCP resource tools are unavailable")
	}
	server, _ := args["server"].(string)
	server = strings.TrimSpace(server)
	if server != "" {
		if !t.allowed(server) {
			return toolshared.ErrorResult(fmt.Sprintf("MCP server %q is not available to this agent", server))
		}
		resources, templates, err := t.manager.ListResources(ctx, server)
		if err != nil {
			return toolshared.ErrorResult(fmt.Sprintf("list MCP resources: %v", err))
		}
		return toolshared.NewToolResult(
			formatResourceListing(
				[]string{server},
				map[string][]*mcp.Resource{server: resources},
				map[string][]*mcp.ResourceTemplate{server: templates},
			),
		)
	}

	servers := t.manager.ResourceCapableServers()
	filtered := make([]string, 0, len(servers))
	for _, name := range servers {
		if t.allowed(name) {
			filtered = append(filtered, name)
		}
	}
	if len(filtered) == 0 {
		return toolshared.ErrorResult("no connected MCP servers advertise resources")
	}
	resourcesByServer := make(map[string][]*mcp.Resource, len(filtered))
	templatesByServer := make(map[string][]*mcp.ResourceTemplate, len(filtered))
	listed := make([]string, 0, len(filtered))
	var errs []string
	for _, name := range filtered {
		resources, templates, err := t.manager.ListResources(ctx, name)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		listed = append(listed, name)
		resourcesByServer[name] = resources
		templatesByServer[name] = templates
	}
	if len(listed) == 0 {
		return toolshared.ErrorResult("list MCP resources: " + strings.Join(errs, "; "))
	}
	text := formatResourceListing(listed, resourcesByServer, templatesByServer)
	if len(errs) > 0 {
		text += "\nErrors:\n- " + strings.Join(errs, "\n- ")
	}
	return toolshared.NewToolResult(text)
}

func (t *MCPListResourcesTool) allowed(server string) bool {
	return t.allowServer == nil || t.allowServer(server)
}

type MCPReadResourceTool struct {
	manager            MCPResourceManager
	workspace          string
	maxInlineTextRunes int
	allowServer        func(string) bool
}

func NewMCPReadResourceTool(
	manager MCPResourceManager,
	workspace string,
	allowServer func(string) bool,
) *MCPReadResourceTool {
	return &MCPReadResourceTool{
		manager:            manager,
		workspace:          strings.TrimSpace(workspace),
		maxInlineTextRunes: maxMCPInlineTextRunes,
		allowServer:        allowServer,
	}
}

func (*MCPReadResourceTool) Name() string { return MCPReadResourceToolName }

func (*MCPReadResourceTool) Description() string {
	return "Read an MCP resource by server and URI (from list_resources). Large text is saved under the workspace .artifacts/mcp directory."
}

func (*MCPReadResourceTool) Parameters() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"server": map[string]any{
				"type":        "string",
				"description": "MCP server name that exposes the resource.",
			},
			"uri": map[string]any{
				"type":        "string",
				"description": "Resource URI as returned by list_resources.",
			},
		},
		"required": []string{"server", "uri"},
	}
}

func (*MCPReadResourceTool) PromptMetadata() toolshared.PromptMetadata {
	return toolshared.PromptMetadata{
		Layer:  toolshared.ToolPromptLayerCapability,
		Slot:   toolshared.ToolPromptSlotMCP,
		Source: "mcp:resources",
	}
}

func (t *MCPReadResourceTool) SetWorkspace(workspace string) {
	t.workspace = strings.TrimSpace(workspace)
}

func (t *MCPReadResourceTool) SetMaxInlineTextRunes(limit int) {
	if limit > 0 {
		t.maxInlineTextRunes = limit
	}
}

func (t *MCPReadResourceTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	if t == nil || t.manager == nil {
		return toolshared.ErrorResult("MCP resource tools are unavailable")
	}
	server, _ := args["server"].(string)
	uri, _ := args["uri"].(string)
	server = strings.TrimSpace(server)
	uri = strings.TrimSpace(uri)
	if server == "" || uri == "" {
		return toolshared.ErrorResult("read_resource requires server and uri")
	}
	if t.allowServer != nil && !t.allowServer(server) {
		return toolshared.ErrorResult(fmt.Sprintf("MCP server %q is not available to this agent", server))
	}
	result, err := t.manager.ReadResource(ctx, server, uri)
	if err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("read MCP resource: %v", err))
	}
	if result == nil || len(result.Contents) == 0 {
		return toolshared.ErrorResult("MCP resource returned no contents")
	}
	var rawParts, llmParts []string
	for _, content := range result.Contents {
		if content == nil {
			continue
		}
		header := fmt.Sprintf("[resource %s", content.URI)
		if content.MIMEType != "" {
			header += " (" + content.MIMEType + ")"
		}
		header += "]"
		if len(content.Blob) > 0 {
			note := fmt.Sprintf(
				"[binary resource content (%s) %d bytes omitted]",
				normalizedMIMEType(content.MIMEType),
				len(content.Blob),
			)
			rawParts = append(rawParts, header+"\n"+note)
			llmParts = append(llmParts, header+"\n"+note)
			continue
		}
		raw := content.Text
		safe := toolshared.SanitizeToolLLMContent(raw)
		if strings.TrimSpace(safe) == "" {
			continue
		}
		rawParts = append(rawParts, header+"\n"+raw)
		llmParts = append(llmParts, header+"\n"+safe)
	}
	rawText := strings.TrimSpace(strings.Join(rawParts, "\n\n"))
	llmText := strings.TrimSpace(strings.Join(llmParts, "\n\n"))
	if llmText == "" {
		return toolshared.ErrorResult("MCP resource has no textual content")
	}
	return t.boundResult(server, rawText, llmText)
}

func (t *MCPReadResourceTool) boundResult(
	server, rawText, llmText string,
) *toolshared.ToolResult {
	limit := t.maxInlineTextRunes
	if limit <= 0 {
		limit = maxMCPInlineTextRunes
	}
	if utf8.RuneCountInString(rawText) <= limit || t.workspace == "" {
		return toolshared.NewToolResult(llmText)
	}
	dir := filepath.Join(t.workspace, ".artifacts", "mcp")
	pattern := fmt.Sprintf(
		"%s_resource_*.txt",
		toolshared.SanitizeIdentifierComponent(server),
	)
	path, err := toolshared.PersistTextArtifact(dir, pattern, rawText)
	if err != nil {
		return &toolshared.ToolResult{
			ForLLM:   mcpTextResultMessage(llmText, limit, mcpArtifactFailedNote),
			FullText: rawText,
		}
	}
	return &toolshared.ToolResult{
		ForLLM:             mcpTextResultMessage(llmText, limit, mcpArtifactSavedNote),
		ArtifactTags:       []string{"[file:" + path + "]"},
		LargeResultSpilled: true,
	}
}

func formatResourceListing(
	servers []string,
	resourcesByServer map[string][]*mcp.Resource,
	templatesByServer map[string][]*mcp.ResourceTemplate,
) string {
	var b strings.Builder
	for _, server := range servers {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "MCP server `%s`:\n", server)
		resources := resourcesByServer[server]
		templates := templatesByServer[server]
		if len(resources) == 0 && len(templates) == 0 {
			b.WriteString("  (no resources)\n")
			continue
		}
		for _, resource := range resources {
			if resource == nil {
				continue
			}
			fmt.Fprintf(&b, "- `%s`", textutil.TruncateRunes(resource.URI, 512))
			name := strings.TrimSpace(resource.Name)
			if name != "" {
				fmt.Fprintf(&b, " — %s", textutil.TruncateRunes(name, 128))
			}
			if resource.MIMEType != "" {
				fmt.Fprintf(&b, " [%s]", textutil.TruncateRunes(resource.MIMEType, 64))
			}
			if desc := strings.TrimSpace(resource.Description); desc != "" {
				fmt.Fprintf(&b, ": %s", textutil.TruncateRunes(desc, 200))
			}
			b.WriteString("\n")
		}
		if len(templates) > 0 {
			b.WriteString("  Resource templates:\n")
			for _, template := range templates {
				if template == nil {
					continue
				}
				fmt.Fprintf(&b, "  - `%s`", textutil.TruncateRunes(template.URITemplate, 512))
				name := strings.TrimSpace(template.Name)
				if name != "" {
					fmt.Fprintf(&b, " — %s", textutil.TruncateRunes(name, 128))
				}
				if template.MIMEType != "" {
					fmt.Fprintf(&b, " [%s]", textutil.TruncateRunes(template.MIMEType, 64))
				}
				if desc := strings.TrimSpace(template.Description); desc != "" {
					fmt.Fprintf(&b, ": %s", textutil.TruncateRunes(desc, 200))
				}
				b.WriteString("\n")
			}
		}
	}
	return strings.TrimSpace(b.String())
}
