//go:build no_mcp

package agent

import (
	"context"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// Portable Agent Plugins hooks are excluded together with MCP and plugins.

func (al *AgentLoop) portableUserPromptSubmit(
	context.Context, string, string, string, string,
) (string, []string) {
	return "", nil
}

func (al *AgentLoop) preparePortableTurnContext(context.Context, *turnState, *turnExecution) {}

func (al *AgentLoop) portablePreToolUse(
	context.Context, *turnState, string, string, map[string]any,
) (string, string) {
	return "", ""
}

func (al *AgentLoop) portablePostToolUse(
	context.Context, *turnState, string, string, map[string]any, *toolshared.ToolResult,
) []string {
	return nil
}

func (al *AgentLoop) applyPortableStop(context.Context, context.Context, *turnState, *turnExecution) bool {
	return false
}

func (al *AgentLoop) applyPortableStopAfterResponse(
	context.Context, context.Context, *turnState, *turnExecution, bool,
) bool {
	return false
}
