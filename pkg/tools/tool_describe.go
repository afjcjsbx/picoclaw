package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

// maxDescribeNames bounds one describe payload. Each schema is already
// compacted to compactSchemaMaxBytes, so the response stays bounded without a
// second budget pass.
const maxDescribeNames = 8

type ToolDescribeTool struct {
	registry *ToolRegistry
}

func NewToolDescribeTool(registry *ToolRegistry) *ToolDescribeTool {
	return &ToolDescribeTool{registry: registry}
}

func (*ToolDescribeTool) Name() string { return ToolDescribeName }

func (*ToolDescribeTool) Description() string {
	return "Load the full JSON parameter schema for one or more deferred tools returned by tool_search. Use this before tool_call when the schema is not in the current context or a call failed argument validation. Pass exact tool names."
}

func (*ToolDescribeTool) PromptMetadata() toolshared.PromptMetadata {
	return toolshared.PromptMetadata{
		Layer:  toolshared.ToolPromptLayerCapability,
		Slot:   toolshared.ToolPromptSlotTooling,
		Source: toolshared.ToolPromptSourceDiscovery,
	}
}

func (*ToolDescribeTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"names": map[string]any{
				"type":        []any{"array", "string"},
				"items":       map[string]any{"type": "string"},
				"description": "Exact deferred tool names returned by tool_search. One or more names; a single string is accepted.",
			},
		},
		"required": []string{"names"},
	}
}

type toolDescribeEntry struct {
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters"`
}

type toolDescribeResponse struct {
	Tools    map[string]toolDescribeEntry `json:"tools,omitempty"`
	NotFound []string                     `json:"not_found,omitempty"`
	Errors   map[string]string            `json:"errors,omitempty"`
	Hint     string                       `json:"hint,omitempty"`
}

func (t *ToolDescribeTool) Execute(_ context.Context, args map[string]any) *toolshared.ToolResult {
	names, err := describeToolNames(args)
	if err != nil {
		return toolshared.ErrorResult(err.Error())
	}
	if t.registry == nil {
		return toolshared.ErrorResult("tool_describe is unavailable: no tool registry")
	}

	resp := toolDescribeResponse{}
	for _, name := range names {
		tool, ok := t.registry.GetDeferred(name)
		if !ok {
			if _, direct := t.registry.Get(name); direct {
				if resp.Errors == nil {
					resp.Errors = make(map[string]string, 1)
				}
				resp.Errors[name] = fmt.Sprintf(
					"%q is directly listed; call it directly instead of tool_describe.", name,
				)
				continue
			}
			resp.NotFound = append(resp.NotFound, name)
			continue
		}
		if resp.Tools == nil {
			resp.Tools = make(map[string]toolDescribeEntry, len(names))
		}
		resp.Tools[name] = toolDescribeEntry{
			Description: compactToolDescription(tool.Description()),
			Parameters:  compactToolSchema(tool.Parameters()),
		}
	}
	if len(resp.Tools) == 0 && len(resp.NotFound) == 0 && len(resp.Errors) == 0 {
		return toolshared.ErrorResult(
			"tool_describe: none of the requested names is a registered deferred tool. Use tool_search to find the exact name.",
		)
	}
	if len(resp.NotFound) > 0 {
		resp.Hint = "Names in not_found are not registered deferred tools. Re-run tool_search to refresh."
	}

	payload, err := json.Marshal(resp)
	if err != nil {
		return toolshared.ErrorResult("tool_describe: failed to encode schemas: " + err.Error())
	}
	result := toolshared.SilentResult(string(payload))
	// The schema is the payload: keep it inline instead of spilling it to an artifact.
	result.NoSpill = true
	return result
}

// describeToolNames parses and bounds the names argument. It accepts the
// advertised array, a single string (a common model slip), and []any from the
// provider JSON decoder. Duplicates are dropped with a bounded scan; a call
// with more than maxDescribeNames names is rejected so the model can retry
// with a smaller batch instead of receiving a silently truncated one.
func describeToolNames(args map[string]any) ([]string, error) {
	raw, ok := args["names"]
	if !ok || raw == nil {
		return nil, errors.New("tool_describe requires a 'names' array of tool names")
	}
	var candidates []string
	switch typed := raw.(type) {
	case string:
		candidates = []string{typed}
	case []string:
		candidates = typed
	case []any:
		candidates = make([]string, 0, len(typed))
		for _, item := range typed {
			if name, ok := item.(string); ok {
				candidates = append(candidates, name)
			}
		}
	default:
		return nil, fmt.Errorf("tool_describe 'names' must be an array of strings, got %T", raw)
	}

	names := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		name := strings.TrimSpace(candidate)
		if name == "" {
			continue
		}
		duplicate := false
		for _, existing := range names {
			if existing == name {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		names = append(names, name)
		if len(names) > maxDescribeNames {
			return nil, fmt.Errorf(
				"tool_describe accepts at most %d names per call; retry with fewer", maxDescribeNames,
			)
		}
	}
	if len(names) == 0 {
		return nil, errors.New("tool_describe requires at least one non-empty tool name")
	}
	return names, nil
}
