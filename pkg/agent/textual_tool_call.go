package agent

import (
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

const textToolCallCorrection = "[Tool Call Correction] Your last reply wrote a tool call as plain text, " +
	"so it was not executed. Invoke the tool through the native tool-calling interface instead."

// maxTextToolCallRetries bounds the correction retries per turn: a model that
// repeats the mistake after one nudge gets its text delivered as the answer.
const maxTextToolCallRetries = 1

var textToolCallMarkers = []string{
	"<tool_call", "<function_call", "<|tool_call", "[TOOL_CALL]", `"tool_calls"`,
}

var jsonWhitespaceStripper = strings.NewReplacer(" ", "", "\n", "", "\r", "", "\t", "")

// looksLikeTextToolCall reports whether a reply with no native tool calls
// carries one written as text: wrapper tags, or a bare {"name": <known tool>,
// "arguments": ...} object. It matches on markers, not a JSON parse, so
// malformed, multiple or truncated calls (cut before the closing tag) count.
func looksLikeTextToolCall(content string, defs []providers.ToolDefinition) bool {
	if len(defs) == 0 || strings.TrimSpace(content) == "" {
		return false
	}
	for _, marker := range textToolCallMarkers {
		if strings.Contains(content, marker) {
			return true
		}
	}
	flat := jsonWhitespaceStripper.Replace(content)
	if !strings.Contains(flat, `"arguments"`) && !strings.Contains(flat, `"parameters"`) {
		return false
	}
	for _, def := range defs {
		if strings.Contains(flat, `"name":"`+def.Function.Name+`"`) {
			return true
		}
	}
	return false
}
