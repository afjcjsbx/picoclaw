package seahorse

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/textutil"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// GrepTool searches summaries and messages for matching content.
type GrepTool struct {
	engine          *RetrievalEngine
	promptInjection config.PromptInjectionConfig
}

func NewGrepTool(engine *RetrievalEngine) *GrepTool {
	return &GrepTool{engine: engine}
}

func (t *GrepTool) SetPromptInjectionConfig(cfg config.PromptInjectionConfig) {
	t.promptInjection = cfg
}

func (t *GrepTool) Name() string {
	return "short_grep"
}

func (t *GrepTool) Description() string {
	return `Search session summaries and messages for matching content.

Pattern syntax: words ("authentication"); AND ("auth AND login"); OR ("auth OR signin"); NOT ("bug NOT fixed", excludes fixed); wildcard %auth% (substring match).
Summary depth: 0 = created from messages, most detailed; 1+ = created from summaries, more compressed but covers longer time.

Parameters: pattern (required); scope: both (default), summary, or message; role: user or assistant (omit for all); last: time shortcut like 6h, 7d, 2w, 1m (h/d/w/m = hours/days/weeks/months; 1m = 30 days); all_conversations (default: current only); since/before: ISO8601 timestamp; limit (default: 20).

Returns JSON: success, summaries [{id, content, depth, kind, conversationId, rank}], messages [{id, snippet, role, conversationId, rank}], totalSummaries, totalMessages, hint (e.g., no matches suggests %keyword%). FTS5 rank is BM25 (more negative = higher relevance; e.g., -5 excellent, -2 good, -0.5 partial); LIKE mode (%pattern%) has no rank.

Examples: {"pattern":"authentication"}, {"pattern":"bug AND login"}, {"pattern":"%snake%"}, {"pattern":"project","scope":"summary"}, {"pattern":"error","role":"assistant","last":"7d"}, {"pattern":"error","all_conversations":true}`
}

func (t *GrepTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"pattern": map[string]any{
				"type":        "string",
				"description": "Search pattern: words, AND/OR/NOT operators, % wildcard",
			},
			"scope": map[string]any{
				"type":        "string",
				"enum":        []string{"both", "summary", "message"},
				"description": "both (default), summary, or message",
			},
			"role": map[string]any{
				"type":        "string",
				"enum":        []string{"user", "assistant"},
				"description": "Filter by message role (default: all)",
			},
			"last": map[string]any{
				"type":        "string",
				"description": "Time shortcut: 6h, 7d, 2w, 1m (h/d/w/m = hours/days/weeks/months; 1m = 30 days)",
			},
			"all_conversations": map[string]any{
				"type":        "boolean",
				"description": "Search all conversations (default: current only)",
			},
			"since": map[string]any{
				"type":        "string",
				"description": "ISO8601 timestamp; only content after this time",
			},
			"before": map[string]any{
				"type":        "string",
				"description": "ISO8601 timestamp; only content before this time",
			},
			"limit": map[string]any{
				"type":        "integer",
				"description": "Maximum results (default: 20)",
			},
		},
		"required": []string{"pattern"},
	}
}

func (t *GrepTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	pattern, ok := args["pattern"].(string)
	if !ok || pattern == "" {
		return toolshared.ErrorResult(
			"Missing required 'pattern' argument. Example: {\"pattern\": \"authentication\"}",
		)
	}
	if len(pattern) > 4096 {
		return toolshared.ErrorResult("'pattern' is too long (maximum 4096 bytes)")
	}

	input := GrepInput{Pattern: pattern}

	if scope, ok := args["scope"].(string); ok && scope != "" {
		switch scope {
		case "both", "summary", "message":
			input.Scope = scope
		default:
			return toolshared.ErrorResult("Invalid 'scope'. Use 'both', 'summary', or 'message'.")
		}
	}
	if role, ok := args["role"].(string); ok && role != "" {
		switch role {
		case "user", "assistant", "tool", "system":
			input.Role = role
		default:
			return toolshared.ErrorResult(
				"Invalid 'role'. Use 'user', 'assistant', 'tool', or 'system'.",
			)
		}
	}
	if last, ok := args["last"].(string); ok && last != "" {
		input.Last = last
	}
	if allConv, ok := args["all_conversations"].(bool); ok {
		input.AllConversations = allConv
	}
	if !input.AllConversations {
		conversationID, found, err := t.engine.ConversationIDForSession(ctx, toolshared.ToolSessionKey(ctx))
		if err != nil {
			return toolshared.ErrorResult("Grep failed: resolve current conversation: " + err.Error())
		}
		if !found {
			return t.grepJSONResult(&GrepResult{
				Success:   true,
				Summaries: make([]GrepSummaryResult, 0),
				Messages:  make([]GrepMessageResult, 0),
				Hint: "No current conversation found for this session. " +
					"Use all_conversations: true to search across conversations.",
			})
		}
		input.ConversationID = conversationID
	}
	if limit, ok := args["limit"].(float64); ok {
		if limit < 0 {
			return toolshared.ErrorResult("'limit' must be zero or positive")
		}
		if limit > 100 {
			limit = 100
		}
		input.Limit = int(limit)
	}
	if sinceStr, ok := args["since"].(string); ok && sinceStr != "" {
		parsed, err := time.Parse(time.RFC3339, sinceStr)
		if err != nil {
			return toolshared.ErrorResult(fmt.Sprintf(
				"Invalid 'since' timestamp. Use RFC3339 format like '2024-01-15T10:00:00Z'. Error: %v",
				err,
			))
		}
		input.Since = &parsed
	}
	if beforeStr, ok := args["before"].(string); ok && beforeStr != "" {
		parsed, err := time.Parse(time.RFC3339, beforeStr)
		if err != nil {
			return toolshared.ErrorResult(fmt.Sprintf("Invalid 'before' timestamp format: %v", err))
		}
		input.Before = &parsed
	}

	result, err := t.engine.Grep(ctx, input)
	if err != nil {
		return toolshared.ErrorResult("Grep failed: " + err.Error())
	}

	return t.grepJSONResult(result)
}

func (t *GrepTool) grepJSONResult(result *GrepResult) *toolshared.ToolResult {
	for i := range result.Summaries {
		result.Summaries[i].Content = textutil.TruncateRunes(result.Summaries[i].Content, 1024)
	}
	output := map[string]any{
		"success":        result.Success,
		"summaries":      result.Summaries,
		"messages":       result.Messages,
		"totalSummaries": result.TotalSummaries,
		"totalMessages":  result.TotalMessages,
	}

	if result.Hint != "" {
		output["hint"] = result.Hint
	}

	data, err := json.Marshal(output)
	if err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("failed to marshal grep result: %v", err))
	}
	raw := string(data)
	return wrapRetrievedContent(toolshared.NewToolResult(raw), raw, t.promptInjection, t.Name())
}
