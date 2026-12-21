//go:build !no_mcp

package mcp

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

// maxCachedPrompts bounds the prompt metadata kept per server so a server with
// hundreds of prompts cannot inflate the cache file or slash-command listing.
const maxCachedPrompts = 100

// listServerPrompts caches only prompt names, descriptions and arguments. A
// prompt's content is fetched only when the user invokes /mcp-prompt.
func listServerPrompts(
	ctx context.Context,
	name string,
	session *mcp.ClientSession,
	initResult *mcp.InitializeResult,
) []*mcp.Prompt {
	if initResult == nil || initResult.Capabilities.Prompts == nil {
		return nil
	}
	var prompts []*mcp.Prompt
	for prompt, err := range session.Prompts(ctx, nil) {
		if err != nil {
			logger.WarnCF("mcp", "Error listing prompts",
				map[string]any{"server": name, "error": err.Error()})
			break
		}
		if prompt == nil || strings.TrimSpace(prompt.Name) == "" {
			continue
		}
		prompts = append(prompts, prompt)
		if len(prompts) >= maxCachedPrompts {
			break
		}
	}
	sort.SliceStable(prompts, func(i, j int) bool {
		return prompts[i].Name < prompts[j].Name
	})
	logger.DebugCF("mcp", "Listed prompts from MCP server",
		map[string]any{"server": name, "prompt_count": len(prompts)})
	return prompts
}

// FormatPromptResult renders a server prompt as plain text for injection into
// a turn. Binary or embedded content is summarized instead of inlined.
func FormatPromptResult(result *mcp.GetPromptResult) string {
	if result == nil {
		return ""
	}
	parts := make([]string, 0, len(result.Messages))
	for _, message := range result.Messages {
		if message == nil || message.Content == nil {
			continue
		}
		text := promptContentText(message.Content)
		if strings.TrimSpace(text) == "" {
			continue
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, "\n\n")
}

func promptContentText(content mcp.Content) string {
	switch v := content.(type) {
	case *mcp.TextContent:
		return v.Text
	case *mcp.ImageContent:
		return fmt.Sprintf("[image content omitted: %s]", v.MIMEType)
	case *mcp.AudioContent:
		return fmt.Sprintf("[audio content omitted: %s]", v.MIMEType)
	case *mcp.ResourceLink:
		return fmt.Sprintf("[resource link: %s (%s)]", v.URI, v.Name)
	case *mcp.EmbeddedResource:
		if v.Resource == nil {
			return "[embedded resource]"
		}
		if len(v.Resource.Blob) > 0 {
			return fmt.Sprintf(
				"[embedded binary resource %s (%s), %d bytes omitted]",
				v.Resource.URI,
				v.Resource.MIMEType,
				len(v.Resource.Blob),
			)
		}
		if strings.TrimSpace(v.Resource.Text) != "" {
			return v.Resource.Text
		}
		return fmt.Sprintf("[embedded resource %s (%s)]", v.Resource.URI, v.Resource.MIMEType)
	default:
		return fmt.Sprintf("[unsupported prompt content %T]", content)
	}
}
