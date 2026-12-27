package openai_responses_common

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/providers/protocoltypes"
)

// --- TranslateMessages tests ---

func TestTranslateMessages_SystemExtractedAsInstructions(t *testing.T) {
	msgs := []protocoltypes.Message{
		{Role: "system", Content: "You are helpful"},
		{Role: "user", Content: "Hi"},
	}
	input, instructions := TranslateMessages(msgs)
	if instructions != "You are helpful" {
		t.Errorf("instructions = %q, want %q", instructions, "You are helpful")
	}
	if len(input) != 1 {
		t.Fatalf("len(input) = %d, want 1", len(input))
	}
	if _, ok := input[0].(messageInput); !ok {
		t.Fatalf("expected message input, got %T", input[0])
	}
}

func TestTranslateMessages_MultipleSystemMessagesAreJoined(t *testing.T) {
	msgs := []protocoltypes.Message{
		{Role: "system", Content: "first"},
		{Role: "system", Content: ""},
		{Role: "user", Content: "Hi"},
		{Role: "system", Content: "second"},
	}
	input, instructions := TranslateMessages(msgs)
	if instructions != "first\n\nsecond" {
		t.Errorf("instructions = %q, want %q", instructions, "first\n\nsecond")
	}
	if len(input) != 1 {
		t.Errorf("len(input) = %d, want 1", len(input))
	}
}

func TestTranslateMessages_UserTextMessage(t *testing.T) {
	msgs := []protocoltypes.Message{
		{Role: "user", Content: "Hello"},
	}
	input, instructions := TranslateMessages(msgs)
	if instructions != "" {
		t.Errorf("instructions = %q, want empty", instructions)
	}
	if len(input) != 1 {
		t.Fatalf("len(input) = %d, want 1", len(input))
	}
	msg, ok := input[0].(messageInput)
	if !ok {
		t.Fatalf("expected message input, got %T", input[0])
	}
	if msg.Role != "user" {
		t.Errorf("role = %q, want %q", msg.Role, "user")
	}
}

func TestTranslateMessages_UserWithToolCallID(t *testing.T) {
	msgs := []protocoltypes.Message{
		{Role: "user", Content: `{"temp":72}`, ToolCallID: "call_1"},
	}
	input, _ := TranslateMessages(msgs)
	if len(input) != 1 {
		t.Fatalf("len(input) = %d, want 1", len(input))
	}
	out, ok := input[0].(functionCallOutputInput)
	if !ok {
		t.Fatalf("expected function call output for user with ToolCallID, got %T", input[0])
	}
	if out.CallID != "call_1" {
		t.Errorf("CallID = %q, want %q", out.CallID, "call_1")
	}
}

func TestTranslateMessages_UserWithMedia(t *testing.T) {
	msgs := []protocoltypes.Message{
		{Role: "user", Content: "Describe this", Media: []string{"data:image/png;base64,abc123"}},
	}
	input, _ := TranslateMessages(msgs)
	if len(input) != 1 {
		t.Fatalf("len(input) = %d, want 1", len(input))
	}
	msg, ok := input[0].(contentMessageInput)
	if !ok {
		t.Fatalf("expected content message for multipart content, got %T", input[0])
	}
	if msg.Role != "user" {
		t.Errorf("role = %q, want %q", msg.Role, "user")
	}
}

func TestTranslateMessages_AssistantWithToolCalls(t *testing.T) {
	msgs := []protocoltypes.Message{
		{Role: "user", Content: "Weather?"},
		{
			Role:    "assistant",
			Content: "Let me check",
			ToolCalls: []protocoltypes.ToolCall{
				{ID: "call_1", Name: "get_weather", Arguments: map[string]any{"city": "SF"}},
			},
		},
		{Role: "tool", Content: `{"temp":72}`, ToolCallID: "call_1"},
	}
	input, _ := TranslateMessages(msgs)
	// user + assistant text + function_call + tool output = 4 items
	if len(input) != 4 {
		t.Fatalf("len(input) = %d, want 4", len(input))
	}
	// item[1] = assistant text
	if msg, ok := input[1].(messageInput); !ok || msg.Role != "assistant" {
		t.Fatalf("item[1] = %T, want assistant text message", input[1])
	}
	// item[2] = function call
	fc, ok := input[2].(functionCallInput)
	if !ok {
		t.Fatalf("item[2] = %T, want function call", input[2])
	}
	if fc.Name != "get_weather" {
		t.Errorf("function name = %q, want %q", fc.Name, "get_weather")
	}
	// item[3] = tool output
	if _, ok := input[3].(functionCallOutputInput); !ok {
		t.Fatalf("item[3] = %T, want function call output", input[3])
	}
}

func TestTranslateMessages_AssistantWithoutToolCalls(t *testing.T) {
	msgs := []protocoltypes.Message{
		{Role: "assistant", Content: "Sure thing"},
	}
	input, _ := TranslateMessages(msgs)
	if len(input) != 1 {
		t.Fatalf("len(input) = %d, want 1", len(input))
	}
	if msg, ok := input[0].(messageInput); !ok || msg.Role != "assistant" {
		t.Fatalf("expected assistant message, got %T", input[0])
	}
}

func TestTranslateMessages_SkipsEmptyAssistantMessage(t *testing.T) {
	msgs := []protocoltypes.Message{
		{Role: "user", Content: "Hi"},
		{Role: "assistant", Content: "", ReasoningContent: "thinking only"},
		{Role: "user", Content: "Again"},
	}
	input, _ := TranslateMessages(msgs)
	if len(input) != 2 {
		t.Fatalf("len(input) = %d, want 2 (empty assistant message dropped)", len(input))
	}
}

func TestTranslateMessages_ToolMessage(t *testing.T) {
	msgs := []protocoltypes.Message{
		{Role: "tool", Content: "result data", ToolCallID: "call_99"},
	}
	input, _ := TranslateMessages(msgs)
	if len(input) != 1 {
		t.Fatalf("len(input) = %d, want 1", len(input))
	}
	out, ok := input[0].(functionCallOutputInput)
	if !ok {
		t.Fatalf("expected function call output, got %T", input[0])
	}
	if out.CallID != "call_99" {
		t.Errorf("CallID = %q, want %q", out.CallID, "call_99")
	}
}

// --- ResolveToolCall tests ---

func TestResolveToolCall_FromNameAndArguments(t *testing.T) {
	tc := protocoltypes.ToolCall{
		Name:      "get_weather",
		Arguments: map[string]any{"city": "SF"},
	}
	name, args, ok := ResolveToolCall(tc)
	if !ok {
		t.Fatal("expected ok=true")
	}
	if name != "get_weather" {
		t.Errorf("name = %q, want %q", name, "get_weather")
	}
	if !strings.Contains(args, "SF") {
		t.Errorf("args = %q, want to contain SF", args)
	}
}

func TestResolveToolCall_FromFunctionField(t *testing.T) {
	tc := protocoltypes.ToolCall{
		ID: "call_1",
		Function: &protocoltypes.FunctionCall{
			Name:      "read_file",
			Arguments: `{"path":"README.md"}`,
		},
	}
	name, args, ok := ResolveToolCall(tc)
	if !ok {
		t.Fatal("expected ok=true")
	}
	if name != "read_file" {
		t.Errorf("name = %q, want %q", name, "read_file")
	}
	if args != `{"path":"README.md"}` {
		t.Errorf("args = %q, want %q", args, `{"path":"README.md"}`)
	}
}

func TestResolveToolCall_EmptyName(t *testing.T) {
	tc := protocoltypes.ToolCall{}
	_, _, ok := ResolveToolCall(tc)
	if ok {
		t.Error("expected ok=false for empty tool call")
	}
}

func TestResolveToolCall_NoArgsFallsBackToEmptyObject(t *testing.T) {
	tc := protocoltypes.ToolCall{Name: "do_something"}
	name, args, ok := ResolveToolCall(tc)
	if !ok {
		t.Fatal("expected ok=true")
	}
	if name != "do_something" {
		t.Errorf("name = %q, want %q", name, "do_something")
	}
	if args != "{}" {
		t.Errorf("args = %q, want %q", args, "{}")
	}
}

// --- TranslateTools tests ---

func TestTranslateTools_FunctionTools(t *testing.T) {
	tools := []protocoltypes.ToolDefinition{
		{
			Type: "function",
			Function: protocoltypes.ToolFunctionDefinition{
				Name:        "get_weather",
				Description: "Get weather",
				Parameters:  map[string]any{"type": "object"},
			},
		},
	}
	result := TranslateTools(tools, false)
	if len(result) != 1 {
		t.Fatalf("len(result) = %d, want 1", len(result))
	}
	ft, ok := result[0].(functionTool)
	if !ok {
		t.Fatalf("expected function tool, got %T", result[0])
	}
	if ft.Name != "get_weather" {
		t.Errorf("name = %q, want %q", ft.Name, "get_weather")
	}
}

func TestTranslateTools_SkipsNonFunction(t *testing.T) {
	tools := []protocoltypes.ToolDefinition{
		{Type: "not_function"},
	}
	result := TranslateTools(tools, false)
	if len(result) != 0 {
		t.Errorf("len(result) = %d, want 0", len(result))
	}
}

func TestTranslateTools_WebSearchAppended(t *testing.T) {
	result := TranslateTools(nil, true)
	if len(result) != 1 {
		t.Fatalf("len(result) = %d, want 1", len(result))
	}
	if _, ok := result[0].(webSearchTool); !ok {
		t.Fatalf("expected web_search tool, got %T", result[0])
	}
}

func TestTranslateTools_WebSearchReplacesUserDefined(t *testing.T) {
	tools := []protocoltypes.ToolDefinition{
		{
			Type: "function",
			Function: protocoltypes.ToolFunctionDefinition{
				Name:       "web_search",
				Parameters: map[string]any{"type": "object"},
			},
		},
		{
			Type: "function",
			Function: protocoltypes.ToolFunctionDefinition{
				Name:       "read_file",
				Parameters: map[string]any{"type": "object"},
			},
		},
	}
	result := TranslateTools(tools, true)
	if len(result) != 2 {
		t.Fatalf("len(result) = %d, want 2", len(result))
	}
	if ft, ok := result[0].(functionTool); !ok || ft.Name != "read_file" {
		t.Errorf("first tool should be read_file, got %T", result[0])
	}
	if _, ok := result[1].(webSearchTool); !ok {
		t.Error("second tool should be web_search")
	}
}

func TestTranslateTools_DescriptionOmittedWhenEmpty(t *testing.T) {
	tools := []protocoltypes.ToolDefinition{
		{
			Type: "function",
			Function: protocoltypes.ToolFunctionDefinition{
				Name:       "no_desc",
				Parameters: map[string]any{"type": "object"},
			},
		},
	}
	result := TranslateTools(tools, false)
	if len(result) != 1 {
		t.Fatalf("len(result) = %d, want 1", len(result))
	}
	raw, err := json.Marshal(result[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "description") {
		t.Errorf("description should not be set when empty: %s", raw)
	}
}

// --- ParseResponseBody tests ---

func TestParseResponseBody_TextOutput(t *testing.T) {
	body := strings.NewReader(fmt.Sprintf(`{
		"id": "resp_123",
		"object": "response",
		"status": "%s",
		"output": [
			{
				"type": "message",
				"content": [{"type": "output_text", "text": "Hello!"}]
			}
		],
		"usage": {
			"input_tokens": 10,
			"output_tokens": 5,
			"total_tokens": 15,
			"input_tokens_details": {"cached_tokens": 0},
			"output_tokens_details": {"reasoning_tokens": 0}
		}
	}`, ResponseStatusCompleted))

	result, err := ParseResponseBody(body)
	if err != nil {
		t.Fatalf("ParseResponseBody error: %v", err)
	}
	if result.Content != "Hello!" {
		t.Errorf("Content = %q, want %q", result.Content, "Hello!")
	}
	if result.FinishReason != "stop" {
		t.Errorf("FinishReason = %q, want %q", result.FinishReason, "stop")
	}
	if result.Usage.TotalTokens != 15 {
		t.Errorf("TotalTokens = %d, want 15", result.Usage.TotalTokens)
	}
}

func TestParseResponseBody_FunctionCall(t *testing.T) {
	body := strings.NewReader(fmt.Sprintf(`{
		"id": "resp_456",
		"object": "response",
		"status": "%s",
		"output": [
			{
				"type": "function_call",
				"call_id": "call_abc",
				"name": "get_weather",
				"arguments": "{\"city\":\"SF\"}"
			}
		],
		"usage": {
			"input_tokens": 10,
			"output_tokens": 8,
			"total_tokens": 18,
			"input_tokens_details": {"cached_tokens": 0},
			"output_tokens_details": {"reasoning_tokens": 0}
		}
	}`, ResponseStatusCompleted))

	result, err := ParseResponseBody(body)
	if err != nil {
		t.Fatalf("ParseResponseBody error: %v", err)
	}
	if len(result.ToolCalls) != 1 {
		t.Fatalf("len(ToolCalls) = %d, want 1", len(result.ToolCalls))
	}
	if result.ToolCalls[0].Name != "get_weather" {
		t.Errorf("Name = %q, want %q", result.ToolCalls[0].Name, "get_weather")
	}
	if result.ToolCalls[0].ID != "call_abc" {
		t.Errorf("ID = %q, want %q", result.ToolCalls[0].ID, "call_abc")
	}
	if result.ToolCalls[0].Arguments["city"] != "SF" {
		t.Errorf("Arguments[city] = %v, want SF", result.ToolCalls[0].Arguments["city"])
	}
	if result.FinishReason != "tool_calls" {
		t.Errorf("FinishReason = %q, want %q", result.FinishReason, "tool_calls")
	}
}

func TestParseResponseBody_FunctionCallObjectArguments(t *testing.T) {
	body := strings.NewReader(`{
		"status":"completed",
		"output":[{"type":"function_call","call_id":"call_abc","name":"get_weather","arguments":{"city":"SF"}}]
	}`)
	result, err := ParseResponseBody(body)
	if err != nil {
		t.Fatalf("ParseResponseBody error: %v", err)
	}
	if len(result.ToolCalls) != 1 {
		t.Fatalf("len(ToolCalls) = %d, want 1", len(result.ToolCalls))
	}
	if result.ToolCalls[0].Arguments["city"] != "SF" {
		t.Errorf("Arguments[city] = %v, want SF", result.ToolCalls[0].Arguments["city"])
	}
}

func TestReasoningItemsRoundTripThroughToolCalls(t *testing.T) {
	body := strings.NewReader(`{
		"id": "resp_1", "object": "response", "status": "completed",
		"output": [
			{"type": "reasoning", "id": "rs_1", "encrypted_content": "enc-1",
			 "summary": [{"type": "summary_text", "text": "plan"}]},
			{"type": "reasoning", "id": "rs_2", "summary": []},
			{"type": "function_call", "call_id": "call_1", "name": "lookup", "arguments": "{}"}
		]
	}`)
	result, err := ParseResponseBody(body)
	if err != nil {
		t.Fatalf("ParseResponseBody error: %v", err)
	}
	extra := result.ToolCalls[0].ExtraContent
	if extra == nil || extra.OpenAI == nil || len(extra.OpenAI.ReasoningItems) != 1 {
		t.Fatalf("ExtraContent = %+v, want only the reasoning item that has encrypted content", extra)
	}

	input, _ := TranslateMessages([]protocoltypes.Message{
		{Role: "user", Content: "go"},
		{Role: "assistant", ToolCalls: result.ToolCalls},
		{Role: "tool", Content: "ok", ToolCallID: "call_1"},
	})
	if len(input) != 4 {
		t.Fatalf("len(input) = %d, want 4", len(input))
	}
	if _, ok := input[1].(reasoningInput); !ok {
		t.Fatalf("input[1] = %T, want reasoning", input[1])
	}
	if _, ok := input[2].(functionCallInput); !ok {
		t.Fatalf("input[2] = %T, want function_call", input[2])
	}
	raw, err := json.Marshal(input[1])
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"rs_1","summary":[{"text":"plan","type":"summary_text"}],` +
		`"encrypted_content":"enc-1","type":"reasoning"}`
	if string(raw) != want {
		t.Errorf("reasoning item = %s, want %s", raw, want)
	}
}

func TestParseResponseBody_Reasoning(t *testing.T) {
	body := strings.NewReader(fmt.Sprintf(`{
		"id": "resp_789",
		"object": "response",
		"status": "%s",
		"output": [
			{
				"type": "reasoning",
				"id": "rs_1",
				"summary": [{"type": "summary_text", "text": "Thinking about it..."}]
			},
			{
				"type": "message",
				"content": [{"type": "output_text", "text": "The answer is 42."}]
			}
		],
		"usage": {
			"input_tokens": 10,
			"output_tokens": 20,
			"total_tokens": 30,
			"input_tokens_details": {"cached_tokens": 0},
			"output_tokens_details": {"reasoning_tokens": 10}
		}
	}`, ResponseStatusCompleted))

	result, err := ParseResponseBody(body)
	if err != nil {
		t.Fatalf("ParseResponseBody error: %v", err)
	}
	if result.Content != "The answer is 42." {
		t.Errorf("Content = %q, want %q", result.Content, "The answer is 42.")
	}
	if result.ReasoningContent != "Thinking about it..." {
		t.Errorf("ReasoningContent = %q, want %q", result.ReasoningContent, "Thinking about it...")
	}
}

func TestParseResponseBody_CachedTokens(t *testing.T) {
	body := strings.NewReader(`{
		"id": "resp_cache", "object": "response", "status": "completed",
		"output": [{"type": "message", "content": [{"type": "output_text", "text": "hi"}]}],
		"usage": {
			"input_tokens": 100, "output_tokens": 5, "total_tokens": 105,
			"input_tokens_details": {"cached_tokens": 64},
			"output_tokens_details": {"reasoning_tokens": 0}
		}
	}`)
	result, err := ParseResponseBody(body)
	if err != nil {
		t.Fatalf("ParseResponseBody error: %v", err)
	}
	if result.Usage == nil || result.Usage.CacheReadTokens != 64 || result.Usage.PromptTokens != 100 {
		t.Errorf("Usage = %+v, want PromptTokens 100 and CacheReadTokens 64", result.Usage)
	}
}

func TestParseResponseBody_Refusal(t *testing.T) {
	body := strings.NewReader(fmt.Sprintf(`{
		"id": "resp_ref",
		"object": "response",
		"status": "%s",
		"output": [
			{
				"type": "message",
				"content": [{"type": "refusal", "refusal": "I cannot help with that."}]
			}
		],
		"usage": {
			"input_tokens": 5,
			"output_tokens": 5,
			"total_tokens": 10,
			"input_tokens_details": {"cached_tokens": 0},
			"output_tokens_details": {"reasoning_tokens": 0}
		}
	}`, ResponseStatusCompleted))

	result, err := ParseResponseBody(body)
	if err != nil {
		t.Fatalf("ParseResponseBody error: %v", err)
	}
	if result.Content != "I cannot help with that." {
		t.Errorf("Content = %q, want %q", result.Content, "I cannot help with that.")
	}
}

func TestParseResponseBody_IncompleteStatus(t *testing.T) {
	body := strings.NewReader(fmt.Sprintf(`{
		"id": "resp_inc",
		"object": "response",
		"status": "%s",
		"output": [
			{
				"type": "message",
				"content": [{"type": "output_text", "text": "partial"}]
			}
		],
		"usage": {"input_tokens": 5, "output_tokens": 2, "total_tokens": 7,
			"input_tokens_details": {"cached_tokens": 0},
			"output_tokens_details": {"reasoning_tokens": 0}}
	}`, ResponseStatusIncomplete))

	result, err := ParseResponseBody(body)
	if err != nil {
		t.Fatalf("error: %v", err)
	}
	if result.FinishReason != "length" {
		t.Errorf("FinishReason = %q, want %q", result.FinishReason, "length")
	}
}

func TestParseResponseBody_FailedStatus(t *testing.T) {
	body := strings.NewReader(fmt.Sprintf(`{
		"id": "resp_fail",
		"object": "response",
		"status": "%s",
		"output": [],
		"usage": {"input_tokens": 0, "output_tokens": 0, "total_tokens": 0,
			"input_tokens_details": {"cached_tokens": 0},
			"output_tokens_details": {"reasoning_tokens": 0}}
	}`, ResponseStatusFailed))

	result, err := ParseResponseBody(body)
	if err != nil {
		t.Fatalf("error: %v", err)
	}
	if result.FinishReason != "error" {
		t.Errorf("FinishReason = %q, want %q", result.FinishReason, "error")
	}
}

func TestParseResponseBody_CanceledStatus(t *testing.T) {
	body := strings.NewReader(fmt.Sprintf(`{
		"id": "resp_cancel",
		"object": "response",
		"status": "%s",
		"output": [],
		"usage": {"input_tokens": 0, "output_tokens": 0, "total_tokens": 0,
			"input_tokens_details": {"cached_tokens": 0},
			"output_tokens_details": {"reasoning_tokens": 0}}
	}`, ResponseStatusCancelled))

	result, err := ParseResponseBody(body)
	if err != nil {
		t.Fatalf("error: %v", err)
	}
	if result.FinishReason != "canceled" {
		t.Errorf("FinishReason = %q, want %q", result.FinishReason, "canceled")
	}
}

// --- BuildMultipartContent tests ---

func TestBuildMultipartContent_TextOnly(t *testing.T) {
	parts := BuildMultipartContent("hello", nil)
	if len(parts) != 1 {
		t.Fatalf("len(parts) = %d, want 1", len(parts))
	}
	if _, ok := parts[0].(textContent); !ok {
		t.Fatalf("expected text part, got %T", parts[0])
	}
}

func TestBuildMultipartContent_TextAndImage(t *testing.T) {
	parts := BuildMultipartContent("describe", []string{"data:image/png;base64,abc"})
	if len(parts) != 2 {
		t.Fatalf("len(parts) = %d, want 2", len(parts))
	}
	if _, ok := parts[0].(textContent); !ok {
		t.Error("first part should be text")
	}
	if _, ok := parts[1].(imageContent); !ok {
		t.Error("second part should be image")
	}
}

func TestBuildMultipartContent_AudioFile(t *testing.T) {
	parts := BuildMultipartContent("", []string{"data:audio/wav;base64,AAAA"})
	if len(parts) != 1 {
		t.Fatalf("len(parts) = %d, want 1", len(parts))
	}
	audioPart, ok := parts[0].(inputAudioContent)
	if !ok {
		t.Fatalf("expected input_audio part for audio, got %T", parts[0])
	}
	if audioPart.Type != "input_audio" {
		t.Fatalf("part type = %q, want input_audio", audioPart.Type)
	}
	if audioPart.InputAudio.Format != "wav" || audioPart.InputAudio.Data != "AAAA" {
		t.Fatalf("input_audio = %+v, want format wav and data AAAA", audioPart.InputAudio)
	}
}

func TestBuildMultipartContent_EmptyTextSkipped(t *testing.T) {
	parts := BuildMultipartContent("", []string{"data:image/png;base64,abc"})
	if len(parts) != 1 {
		t.Fatalf("len(parts) = %d, want 1", len(parts))
	}
	if _, ok := parts[0].(imageContent); !ok {
		t.Error("should only have image part")
	}
}

// --- JSON serialization sanity checks ---

func TestTranslateTools_SerializesToJSON(t *testing.T) {
	tools := []protocoltypes.ToolDefinition{
		{
			Type: "function",
			Function: protocoltypes.ToolFunctionDefinition{
				Name:        "test_tool",
				Description: "A test",
				Parameters:  map[string]any{"type": "object"},
			},
		},
	}
	result := TranslateTools(tools, true)
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("json.Marshal error: %v", err)
	}
	s := string(data)
	if !strings.Contains(s, "test_tool") {
		t.Errorf("JSON should contain test_tool, got: %s", s)
	}
	if !strings.Contains(s, "web_search") {
		t.Errorf("JSON should contain web_search, got: %s", s)
	}
}
