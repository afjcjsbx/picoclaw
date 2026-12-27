package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// ToolCallTool is the stable execution bridge for deferred tools. The model
// discovers a deferred tool through tool_search, reloads its schema with
// tool_describe when needed, then invokes it here. The deferred schema never
// enters the provider tool list, so discovery cannot invalidate the cached
// tools prefix.
type ToolCallTool struct {
	registry *ToolRegistry
}

func NewToolCallTool(registry *ToolRegistry) *ToolCallTool {
	return &ToolCallTool{registry: registry}
}

// IsToolCallName reports whether name is the stable deferred-tool execution
// bridge. It is intentionally case-insensitive to match registry lookups.
func IsToolCallName(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), ToolCallName)
}

func (*ToolCallTool) Name() string { return ToolCallName }

func (*ToolCallTool) Description() string {
	return "Invoke a deferred tool discovered with tool_search. Pass the exact tool name and arguments matching the schema returned by tool_search or tool_describe."
}

func (*ToolCallTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name": map[string]any{
				"type":        "string",
				"description": "Exact deferred tool name returned by tool_search.",
			},
			"arguments": map[string]any{
				"type":        "object",
				"description": "Arguments matching the tool schema returned by tool_search.",
			},
		},
		"required": []string{"name"},
	}
}

func (*ToolCallTool) PromptMetadata() toolshared.PromptMetadata {
	return toolshared.PromptMetadata{
		Layer:  toolshared.ToolPromptLayerCapability,
		Slot:   toolshared.ToolPromptSlotTooling,
		Source: toolshared.ToolPromptSourceDiscovery,
	}
}

// ParallelSafety delegates to the underlying deferred tool, so a tool_call
// batch keeps the same concurrency and filesystem-conflict policy as direct
// calls. Unknown or malformed bridge payloads are barriers.
func (t *ToolCallTool) ParallelSafety(args map[string]any) toolshared.ParallelSafety {
	_, callArgs, tool, err := t.registry.ResolveDeferredToolCall(args)
	if err != nil {
		return toolshared.ParallelSafety{}
	}
	aware, ok := tool.(toolshared.ParallelAware)
	if !ok {
		return toolshared.ParallelSafety{}
	}
	return aware.ParallelSafety(callArgs)
}

func (t *ToolCallTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	name, callArgs, _, err := t.registry.ResolveDeferredToolCall(args)
	if err != nil {
		return toolshared.ErrorResult(err.Error())
	}
	return t.registry.ExecuteDeferredWithContext(
		ctx,
		name,
		callArgs,
		toolshared.ToolChannel(ctx),
		toolshared.ToolChatID(ctx),
		nil,
	)
}

// ResolveDeferredToolCall parses a tool_call payload and resolves its target to
// a registered deferred tool. The pipeline and direct execution share this path
// so both reject the same names with the same messages.
func (r *ToolRegistry) ResolveDeferredToolCall(args map[string]any) (string, map[string]any, toolshared.Tool, error) {
	name, callArgs, err := ResolveToolCallArgs(args)
	if err != nil {
		return "", nil, nil, err
	}
	if r == nil {
		return "", nil, nil, errors.New("tool_call is unavailable: no tool registry")
	}
	tool, ok := r.GetDeferred(name)
	if !ok {
		return "", nil, nil, fmt.Errorf(
			"tool_call: %q is not a registered deferred tool. Use tool_search to find a valid name.",
			name,
		)
	}
	return name, callArgs, tool, nil
}

// ResolveToolCallArgs parses the tool_call payload into the underlying tool
// name and argument map. A missing arguments object means an empty argument
// map; a JSON string is accepted because some models serialize the object.
func ResolveToolCallArgs(args map[string]any) (string, map[string]any, error) {
	if args == nil {
		return "", nil, errors.New("tool_call requires a 'name' argument")
	}
	rawName, ok := args["name"].(string)
	if !ok || strings.TrimSpace(rawName) == "" {
		return "", nil, errors.New("tool_call requires a non-empty 'name' string")
	}
	name := strings.TrimSpace(rawName)
	if IsDiscoveryToolName(name) {
		return "", nil, fmt.Errorf("tool_call cannot invoke %q: it is a discovery bridge tool", name)
	}

	rawArgs, exists := args["arguments"]
	if !exists || rawArgs == nil {
		return name, map[string]any{}, nil
	}
	switch typed := rawArgs.(type) {
	case map[string]any:
		return name, typed, nil
	case string:
		if strings.TrimSpace(typed) == "" {
			return name, map[string]any{}, nil
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(typed), &decoded); err != nil {
			return "", nil, fmt.Errorf("tool_call 'arguments' is not valid JSON: %w", err)
		}
		if decoded == nil {
			decoded = map[string]any{}
		}
		return name, decoded, nil
	default:
		return "", nil, fmt.Errorf("tool_call 'arguments' must be an object, got %T", rawArgs)
	}
}
