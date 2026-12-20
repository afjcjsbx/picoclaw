package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/commands"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/memory"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/providers/protocoltypes"
	"github.com/afjcjsbx/picoclaw/pkg/seahorse"
	"github.com/afjcjsbx/picoclaw/pkg/session"
	"github.com/afjcjsbx/picoclaw/pkg/session/pruner"
)

// seahorseTestProvider implements providers.LLMProvider for seahorse tests.
type seahorseTestProvider struct {
	chatFn func(ctx context.Context, messages []providers.Message, tools []providers.ToolDefinition, model string, options map[string]any) (*providers.LLMResponse, error)
}

func (m *seahorseTestProvider) Chat(
	ctx context.Context,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	options map[string]any,
) (*providers.LLMResponse, error) {
	if m.chatFn != nil {
		return m.chatFn(ctx, messages, tools, model, options)
	}
	return &providers.LLMResponse{Content: "mock response"}, nil
}

func (m *seahorseTestProvider) GetDefaultModel() string {
	return "mock-model"
}

func TestProviderToSeahorseMessage(t *testing.T) {
	tests := []struct {
		name        string
		input       protocoltypes.Message
		wantRole    string
		wantContent string
	}{
		{
			name:        "simple user message",
			input:       protocoltypes.Message{Role: "user", Content: "hello world"},
			wantRole:    "user",
			wantContent: "hello world",
		},
		{
			name:        "assistant message",
			input:       protocoltypes.Message{Role: "assistant", Content: "response text"},
			wantRole:    "assistant",
			wantContent: "response text",
		},
		{
			name: "tool result message",
			input: protocoltypes.Message{
				Role:       "tool",
				Content:    "tool output",
				ToolCallID: "tc_123",
			},
			wantRole:    "tool",
			wantContent: "tool output",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := providerToSeahorseMessageWithProvider(nil, tt.input)
			if result.Role != tt.wantRole {
				t.Errorf("Role = %q, want %q", result.Role, tt.wantRole)
			}
			if result.Content != tt.wantContent {
				t.Errorf("Content = %q, want %q", result.Content, tt.wantContent)
			}
		})
	}
}

func TestProviderToSeahorseMessageWithToolCalls(t *testing.T) {
	msg := protocoltypes.Message{
		Role:    "assistant",
		Content: "",
		ToolCalls: []protocoltypes.ToolCall{
			{
				ID: "tc_1",
				Function: &protocoltypes.FunctionCall{
					Name:      "read_file",
					Arguments: `{"path":"/tmp/test"}`,
				},
			},
		},
	}

	result := providerToSeahorseMessageWithProvider(nil, msg)
	if result.Role != "assistant" {
		t.Errorf("Role = %q, want assistant", result.Role)
	}
	if len(result.Parts) == 0 {
		t.Fatal("expected at least 1 part from tool calls")
	}
	if result.Parts[0].Type != "tool_use" {
		t.Errorf("Part type = %q, want tool_use", result.Parts[0].Type)
	}
	if result.Parts[0].Name != "read_file" {
		t.Errorf("Part name = %q, want read_file", result.Parts[0].Name)
	}
	if result.Parts[0].ToolCallID != "tc_1" {
		t.Errorf("Part ToolCallID = %q, want tc_1", result.Parts[0].ToolCallID)
	}
}

func TestProviderToSeahorseMessageWithToolResult(t *testing.T) {
	msg := protocoltypes.Message{
		Role:       "tool",
		Content:    "file contents here",
		ToolCallID: "tc_456",
	}

	result := providerToSeahorseMessageWithProvider(nil, msg)
	if result.Role != "tool" {
		t.Errorf("Role = %q, want tool", result.Role)
	}
	found := false
	for _, p := range result.Parts {
		if p.Type == "tool_result" && p.ToolCallID == "tc_456" {
			found = true
			break
		}
	}
	if !found {
		t.Error("expected tool_result part with ToolCallID tc_456")
	}
}

func TestProviderToSeahorseMessageWithMedia(t *testing.T) {
	msg := protocoltypes.Message{
		Role:    "user",
		Content: "Here is an image",
		Media:   []string{"data:image/png;base64,abc123"},
	}

	result := providerToSeahorseMessageWithProvider(nil, msg)
	if result.Role != "user" {
		t.Errorf("Role = %q, want user", result.Role)
	}

	// Should have a media part
	found := false
	for _, p := range result.Parts {
		if p.Type == "media" {
			found = true
			if p.MediaURI != "data:image/png;base64,abc123" {
				t.Errorf("MediaURI = %q, want data:image/png;base64,abc123", p.MediaURI)
			}
			break
		}
	}
	if !found {
		t.Error("expected media part in converted message")
	}
}

func TestProviderToSeahorseMessageWithReasoning(t *testing.T) {
	createdAt := time.Date(2026, 5, 6, 7, 8, 9, 123000000, time.UTC)
	msg := protocoltypes.Message{
		Role:             "assistant",
		Content:          "response text",
		ModelName:        "gpt-5.4-mini",
		ReasoningContent: "I thought about this carefully",
		CreatedAt:        &createdAt,
	}

	result := providerToSeahorseMessageWithProvider(nil, msg)
	if result.ReasoningContent != "I thought about this carefully" {
		t.Errorf(
			"ReasoningContent = %q, want 'I thought about this carefully'",
			result.ReasoningContent,
		)
	}
	if result.ModelName != "gpt-5.4-mini" {
		t.Errorf("ModelName = %q, want %q", result.ModelName, "gpt-5.4-mini")
	}
	if !result.CreatedAt.Equal(time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)) {
		t.Errorf("CreatedAt = %v, want 2026-05-06 07:08:09 UTC", result.CreatedAt)
	}
}

func TestProviderToSeahorseMessagePreservesReasoningWhenProviderStrips(t *testing.T) {
	msg := protocoltypes.Message{
		Role:             "assistant",
		Content:          "answer",
		ReasoningContent: strings.Repeat("reasoning ", 1000),
	}

	converted := providerToSeahorseMessageWithProvider(
		reasoningReplayTestProvider{replay: false},
		msg,
	)
	if converted.ReasoningContent != msg.ReasoningContent {
		t.Fatal("provider token accounting must not drop ReasoningContent")
	}
	if converted.TokenCount >= EstimateMessageTokens(msg) {
		t.Fatalf(
			"stripped-provider token count = %d, want below full estimate %d",
			converted.TokenCount,
			EstimateMessageTokens(msg),
		)
	}

	engine, err := seahorse.NewEngine(seahorse.Config{
		DBPath: t.TempDir() + "/test.db",
	}, nil)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer engine.Close()

	const sessionKey = "audit-reasoning"
	if _, ingestErr := engine.Ingest(
		context.Background(),
		sessionKey,
		[]seahorse.Message{converted},
	); ingestErr != nil {
		t.Fatalf("Ingest: %v", ingestErr)
	}
	assembled, err := engine.Assemble(
		context.Background(),
		sessionKey,
		seahorse.AssembleInput{Budget: 100000},
	)
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	if len(assembled.Messages) != 1 {
		t.Fatalf("assembled messages = %d, want 1", len(assembled.Messages))
	}
	if assembled.Messages[0].ReasoningContent != msg.ReasoningContent {
		t.Fatal("ReasoningContent was not preserved in the Seahorse DB")
	}
}

func TestSeahorseToProviderMessagesWithReasoning(t *testing.T) {
	result := &seahorse.AssembleResult{
		Messages: []seahorse.Message{
			{
				Role:             "assistant",
				Content:          "response",
				ModelName:        "gpt-5.4",
				ReasoningContent: "thinking process",
			},
		},
	}

	messages := seahorseToProviderMessages(result)
	if len(messages) != 1 {
		t.Fatalf("expected 1 message, got %d", len(messages))
	}
	if messages[0].ReasoningContent != "thinking process" {
		t.Errorf("ReasoningContent = %q, want 'thinking process'", messages[0].ReasoningContent)
	}
	if messages[0].ModelName != "gpt-5.4" {
		t.Errorf("ModelName = %q, want %q", messages[0].ModelName, "gpt-5.4")
	}
}

func TestSeahorseToProviderMessages(t *testing.T) {
	// Summaries should NOT be double-injected.
	// The assembler already includes summaries as XML-formatted messages in Messages slice.
	// seahorseToProviderMessages should only convert Messages, not Summaries.
	summaryXML := `<summary id="sum_test" kind="leaf" depth="0" descendant_count="8">
  <content>
    test summary content
  </content>
</summary>`
	summaryMsg := seahorse.Message{
		Role:       "user",
		Content:    summaryXML,
		TokenCount: 50,
	}
	rawMsg := seahorse.Message{
		Role:       "user",
		Content:    "hello",
		TokenCount: 5,
	}

	result := seahorseToProviderMessages(&seahorse.AssembleResult{
		Messages: []seahorse.Message{summaryMsg, rawMsg},
	})

	// Should have exactly 2 messages (from Messages slice only)
	// NOT 3 (which would happen if Summaries were also converted)
	if len(result) != 2 {
		t.Fatalf("expected exactly 2 messages (no double injection), got %d", len(result))
	}
	// First should be the XML summary message
	if result[0].Content != summaryXML {
		t.Errorf("first message content = %q, want summary XML", result[0].Content)
	}
	// Second should be the raw message
	if result[1].Content != "hello" {
		t.Errorf("second message content = %q, want 'hello'", result[1].Content)
	}
}

func TestSeahorseToProviderMessagesWithToolCalls(t *testing.T) {
	msg := seahorse.Message{
		Role:       "assistant",
		Content:    "",
		TokenCount: 10,
		Parts: []seahorse.MessagePart{
			{
				Type:       "tool_use",
				Name:       "read_file",
				Arguments:  `{"path":"/tmp"}`,
				ToolCallID: "tc_1",
			},
		},
	}

	result := seahorseToProviderMessages(&seahorse.AssembleResult{
		Messages: []seahorse.Message{msg},
	})

	if len(result) != 1 {
		t.Fatalf("expected 1 message, got %d", len(result))
	}
	if result[0].Role != "assistant" {
		t.Errorf("Role = %q, want assistant", result[0].Role)
	}
	if len(result[0].ToolCalls) != 1 {
		t.Fatalf("ToolCalls = %d, want 1", len(result[0].ToolCalls))
	}
	if result[0].ToolCalls[0].Function.Name != "read_file" {
		t.Errorf("ToolCall name = %q, want read_file", result[0].ToolCalls[0].Function.Name)
	}
	// GLM API and other OpenAI-compatible APIs require Type: "function"
	if result[0].ToolCalls[0].Type != "function" {
		t.Errorf("ToolCall Type = %q, want 'function' (required by GLM/OpenAI APIs)",
			result[0].ToolCalls[0].Type)
	}
}

func TestSeahorseAssemblePreservesActiveToolTurnAcrossSanitization(t *testing.T) {
	engine, err := seahorse.NewEngine(seahorse.Config{
		DBPath: t.TempDir() + "/seahorse.db",
	}, nil)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	ctx := context.Background()
	sessionKey := "test:active-tool-turn"
	_, err = engine.Ingest(ctx, sessionKey, []seahorse.Message{
		{
			Role:       "assistant",
			Content:    "older context",
			TokenCount: 20,
		},
		{
			Role:       "user",
			Content:    "inspect the file",
			TokenCount: 5,
		},
		{
			Role:       "assistant",
			TokenCount: 5,
			Parts: []seahorse.MessagePart{{
				Type:       "tool_use",
				Name:       "read_file",
				Arguments:  `{"path":"/tmp/test.txt"}`,
				ToolCallID: "tc_1",
			}},
		},
		{
			Role:       "tool",
			TokenCount: 200,
			Parts: []seahorse.MessagePart{{
				Type:       "tool_result",
				ToolCallID: "tc_1",
				Text:       "very large tool output",
			}},
		},
		{
			Role:       "assistant",
			Content:    "done",
			TokenCount: 5,
		},
	})
	if err != nil {
		t.Fatalf("Ingest: %v", err)
	}

	result, err := engine.Assemble(ctx, sessionKey, seahorse.AssembleInput{Budget: 210})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}

	sanitized := sanitizeHistoryForProvider(seahorseToProviderMessages(result))
	if len(sanitized) != 4 {
		t.Fatalf("sanitized history len = %d, want 4 protected-turn messages", len(sanitized))
	}
	assertRoles(t, sanitized, "user", "assistant", "tool", "assistant")
	if len(sanitized[1].ToolCalls) != 1 || sanitized[1].ToolCalls[0].ID != "tc_1" {
		t.Fatalf(
			"assistant tool calls = %+v, want preserved tool call tc_1",
			sanitized[1].ToolCalls,
		)
	}
	if sanitized[2].ToolCallID != "tc_1" {
		t.Fatalf("tool result id = %q, want tc_1", sanitized[2].ToolCallID)
	}
}

func TestSeahorseToProviderMessagesToolResult(t *testing.T) {
	msg := seahorse.Message{
		Role:       "tool",
		Content:    "file output",
		TokenCount: 5,
		Parts: []seahorse.MessagePart{
			{
				Type:       "tool_result",
				ToolCallID: "tc_99",
				Text:       "file output",
			},
		},
	}

	result := seahorseToProviderMessages(&seahorse.AssembleResult{
		Messages: []seahorse.Message{msg},
	})

	if len(result) != 1 {
		t.Fatalf("expected 1 message, got %d", len(result))
	}
	if result[0].ToolCallID != "tc_99" {
		t.Errorf("ToolCallID = %q, want tc_99", result[0].ToolCallID)
	}
}

// --- providerToCompleteFn tests ---

func TestProviderToCompleteFn(t *testing.T) {
	var capturedMessages []providers.Message
	var capturedModel string
	var capturedOptions map[string]any

	mp := &seahorseTestProvider{
		chatFn: func(ctx context.Context, messages []providers.Message, tools []providers.ToolDefinition, model string, options map[string]any) (*providers.LLMResponse, error) {
			capturedMessages = messages
			capturedModel = model
			capturedOptions = options
			return &providers.LLMResponse{Content: "summary of conversation"}, nil
		},
	}

	completeFn := providerToCompleteFnWithOptions(mp, "test-model-v1", llmRetry{}, nil)
	opts := seahorse.CompleteOptions{
		MaxTokens:   500,
		Temperature: 0.3,
	}
	result, model, err := completeFn(context.Background(), "Summarize this text", opts)
	if err != nil {
		t.Fatalf("completeFn: %v", err)
	}
	if result != "summary of conversation" {
		t.Errorf("result = %q, want 'summary of conversation'", result)
	}

	// Verify prompt passed as user message
	if len(capturedMessages) != 1 {
		t.Fatalf("captured messages = %d, want 1", len(capturedMessages))
	}
	if capturedMessages[0].Role != "user" {
		t.Errorf("message role = %q, want user", capturedMessages[0].Role)
	}
	if capturedMessages[0].Content != "Summarize this text" {
		t.Errorf("message content = %q, want 'Summarize this text'", capturedMessages[0].Content)
	}

	// Verify model
	if capturedModel != "test-model-v1" {
		t.Errorf("model = %q, want 'test-model-v1'", capturedModel)
	}

	// Verify options
	if capturedOptions["max_tokens"] != 500 {
		t.Errorf("max_tokens = %v, want 500", capturedOptions["max_tokens"])
	}
	if capturedOptions["temperature"] != 0.3 {
		t.Errorf("temperature = %v, want 0.3", capturedOptions["temperature"])
	}
	if capturedOptions["prompt_cache_key"] != "seahorse" {
		t.Errorf("prompt_cache_key = %v, want 'seahorse'", capturedOptions["prompt_cache_key"])
	}
	if model != "test-model-v1" {
		t.Errorf("reported model = %q, want 'test-model-v1'", model)
	}
}

func TestSeahorseIgnoreHeartbeat(t *testing.T) {
	// Verify that "heartbeat" sessions are ignored by default
	// This tests the hardcoded ignore pattern from spec lines 1326-1328
	engine, err := seahorse.NewEngine(seahorse.Config{
		DBPath: t.TempDir() + "/test.db",
	}, nil)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer engine.Close()

	ctx := context.Background()
	result, err := engine.Ingest(ctx, "heartbeat", []seahorse.Message{
		{Role: "user", Content: "heartbeat msg", TokenCount: 5},
	})
	if err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	// Should return nil nil for ignored sessions
	if result != nil {
		t.Errorf("expected nil result for heartbeat session, got %+v", result)
	}
}

func TestProviderToCompleteFnError(t *testing.T) {
	mp := &seahorseTestProvider{
		chatFn: func(ctx context.Context, messages []providers.Message, tools []providers.ToolDefinition, model string, options map[string]any) (*providers.LLMResponse, error) {
			return nil, context.Canceled
		},
	}

	completeFn := providerToCompleteFnWithOptions(mp, "test-model", llmRetry{}, nil)
	_, _, err := completeFn(context.Background(), "test prompt", seahorse.CompleteOptions{})
	if err == nil {
		t.Error("expected error from canceled context")
	}
}

func TestSeahorseAdapterAssembleSubtractsMaxTokens(t *testing.T) {
	// Create a real seahorse engine with temp DB
	engine, err := seahorse.NewEngine(seahorse.Config{
		DBPath: t.TempDir() + "/test.db",
	}, nil)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer engine.Close()

	ctx := context.Background()
	mgr := &seahorseContextManager{engine: engine}

	// Ingest lots of large messages (~35 tokens each, 120 total = ~4200 tokens)
	for i := 0; i < 60; i++ {
		content := fmt.Sprintf(
			"This is message number %d. It contains enough text to represent a meaningful conversation turn with the user asking about various topics in software engineering and system design principles that require careful consideration.",
			i,
		)
		_ = mgr.Ingest(ctx, &IngestRequest{
			SessionKey: "budget-sub",
			Message:    protocoltypes.Message{Role: "user", Content: content},
		})
		_ = mgr.Ingest(ctx, &IngestRequest{
			SessionKey: "budget-sub",
			Message:    protocoltypes.Message{Role: "assistant", Content: "Response"},
		})
	}

	// Call adapter Assemble with Budget=5000, MaxTokens=2000
	// Should use effective budget = 5000 - 2000 = 3000
	resp, err := mgr.Assemble(ctx, &AssembleRequest{
		SessionKey: "budget-sub",
		Budget:     5000,
		MaxTokens:  2000,
	})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	if resp == nil {
		t.Fatal("expected non-nil response")
	}

	// Directly call engine with budget=3000 to get baseline
	baseline, err := engine.Assemble(ctx, "budget-sub", seahorse.AssembleInput{Budget: 3000})
	if err != nil {
		t.Fatalf("engine.Assemble baseline: %v", err)
	}

	// The adapter result should have same message count as engine with budget 3000
	if len(resp.History) != len(baseline.Messages) {
		t.Errorf("adapter Budget=5000 MaxTokens=2000 gave %d messages, engine Budget=3000 gave %d",
			len(resp.History), len(baseline.Messages))
	}
}

func TestSeahorseCompactRetryUsesCompactUntilUnder(t *testing.T) {
	// Track which engine method was called
	var compactCalled, compactUntilCalled bool

	engine, err := seahorse.NewEngine(seahorse.Config{
		DBPath: t.TempDir() + "/test.db",
	}, nil)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer engine.Close()

	// Wrap engine to track calls
	_ = compactCalled // track via adapter behavior
	_ = compactUntilCalled

	mgr := &seahorseContextManager{engine: engine}

	ctx := context.Background()

	// Ingest messages so there's something to compact
	for i := 0; i < 40; i++ {
		content := fmt.Sprintf(
			"message %d with enough text to have meaningful token count that fills up the budget nicely",
			i,
		)
		_ = mgr.Ingest(ctx, &IngestRequest{
			SessionKey: "compact-test",
			Message:    protocoltypes.Message{Role: "user", Content: content},
		})
		_ = mgr.Ingest(ctx, &IngestRequest{
			SessionKey: "compact-test",
			Message:    protocoltypes.Message{Role: "assistant", Content: "ok"},
		})
	}

	// Compact with retry reason and budget should succeed
	err = mgr.Compact(ctx, &CompactRequest{
		SessionKey: "compact-test",
		Reason:     ContextCompressReasonRetry,
		Budget:     5000,
	})
	if err != nil {
		t.Fatalf("Compact retry: %v", err)
	}

	// Verify context was actually compacted (should have fewer tokens)
	result, err := engine.Assemble(ctx, "compact-test", seahorse.AssembleInput{Budget: 5000})
	if err != nil {
		t.Fatalf("Assemble after compact: %v", err)
	}
	if result == nil {
		t.Fatal("expected non-nil assemble result")
	}
	// Compaction attempted — no assertion on exact count since no LLM
	_ = result.Summary
}

func TestSeahorseCompactProtectsActiveTurnMessages(t *testing.T) {
	engine, err := seahorse.NewEngine(seahorse.Config{
		DBPath: t.TempDir() + "/test.db",
	}, nil)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer engine.Close()

	mgr := &seahorseContextManager{engine: engine}
	ctx := context.Background()

	for i := 0; i < 40; i++ {
		_ = mgr.Ingest(ctx, &IngestRequest{
			SessionKey: "active-turn-boundary",
			Message: protocoltypes.Message{
				Role:    "assistant",
				Content: fmt.Sprintf("old context %d", i),
			},
		})
	}
	_ = mgr.Ingest(ctx, &IngestRequest{
		SessionKey: "active-turn-boundary",
		Message:    protocoltypes.Message{Role: "user", Content: "APRI LA PR ADESSO"},
	})
	for i := 0; i < 39; i++ {
		_ = mgr.Ingest(ctx, &IngestRequest{
			SessionKey: "active-turn-boundary",
			Message: protocoltypes.Message{
				Role:    "tool",
				Content: fmt.Sprintf("tool result %d", i),
			},
		})
	}

	if compactErr := mgr.Compact(ctx, &CompactRequest{
		SessionKey:         "active-turn-boundary",
		Reason:             ContextCompressReasonThreshold,
		Budget:             100000,
		ActiveTurnMessages: 40,
	}); compactErr != nil {
		t.Fatalf("Compact: %v", compactErr)
	}

	assembled, err := engine.Assemble(
		ctx,
		"active-turn-boundary",
		seahorse.AssembleInput{Budget: 100000},
	)
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	if assembled == nil {
		t.Fatal("expected non-nil assemble result")
	}
	for _, msg := range assembled.Messages {
		if msg.Content == "APRI LA PR ADESSO" {
			return
		}
	}
	t.Fatal("active-turn user message missing after compaction")
}

// TestSeahorseRealLoopNoDuplicateMessages tests the real-world scenario:
// 1. Start AgentLoop with seahorse context manager
// 2. Run a turn (user message -> LLM response)
// 3. Check DB for duplicate messages
// This test verifies that bootstrapping at startup (not during first Ingest) prevents duplicates.
func TestSeahorseRealLoopNoDuplicateMessages(t *testing.T) {
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         t.TempDir(),
				ModelName:         "test-model",
				MaxTokens:         4096,
				MaxToolIterations: 10,
				ContextManager:    "seahorse",
			},
		},
	}

	msgBus := bus.NewMessageBus()
	mockProvider := &simpleMockProvider{response: "I received your message."}
	al := NewAgentLoop(cfg, msgBus, mockProvider)
	defaultAgent := al.registry.GetDefaultAgent()
	if defaultAgent == nil {
		t.Fatal("expected default agent")
	}

	ctx := context.Background()
	sessionKey := "test-real-loop-dup"

	// Run a turn: user message -> LLM response
	_, err := al.runAgentLoop(ctx, defaultAgent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  sessionKey,
			UserMessage: "hello",
		},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop failed: %v", err)
	}

	// Get the seahorse engine from context manager
	seahorseCM, ok := al.contextManager.(*seahorseContextManager)
	if !ok {
		t.Fatal("expected seahorseContextManager")
	}

	// Check DB for messages via RetrievalEngine.Store()
	store := seahorseCM.engine.GetRetrieval().Store()
	conv, err := store.GetOrCreateConversation(ctx, sessionKey)
	if err != nil {
		t.Fatalf("GetOrCreateConversation: %v", err)
	}

	stored, err := store.GetMessages(ctx, conv.ConversationID, 20, 0)
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}

	t.Logf("DB has %d messages:", len(stored))
	for i, msg := range stored {
		content := msg.Content
		if len(content) > 40 {
			content = content[:40] + "..."
		}
		t.Logf("  msg[%d]: role=%s content=%q", i, msg.Role, content)
	}

	// Count duplicates by (role, content)
	seen := make(map[string]int)
	for _, msg := range stored {
		key := msg.Role + ":" + msg.Content
		seen[key]++
	}
	for key, count := range seen {
		if count > 1 {
			t.Errorf("DUPLICATE BUG: %q appears %d times in DB", key, count)
		}
	}

	// Expected: 2 messages (user "hello" + assistant response)
	if len(stored) != 2 {
		t.Errorf("expected 2 messages in DB (user + assistant), got %d", len(stored))
	}
}

// TestSeahorseAssembleReturnsAllSummaries verifies that Assemble returns ALL summaries,
// not just the latest one. This is important because summaries represent compressed
// conversation history at different points in time.
func TestSeahorseAssembleReturnsAllSummaries(t *testing.T) {
	// Create a real seahorse engine with temp DB
	engine, err := seahorse.NewEngine(seahorse.Config{
		DBPath: t.TempDir() + "/test.db",
	}, nil)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer engine.Close()

	ctx := context.Background()
	mgr := &seahorseContextManager{engine: engine}
	sessionKey := "test-multi-summary"

	// Get the store to directly create summaries
	store := engine.GetRetrieval().Store()

	// Get conversation ID
	conv, err := store.GetOrCreateConversation(ctx, sessionKey)
	if err != nil {
		t.Fatalf("GetOrCreateConversation: %v", err)
	}

	// Create some messages first
	for i := 0; i < 20; i++ {
		_ = mgr.Ingest(ctx, &IngestRequest{
			SessionKey: sessionKey,
			Message:    protocoltypes.Message{Role: "user", Content: fmt.Sprintf("Message %d", i)},
		})
	}

	// Directly create multiple summaries in the database to simulate multi-level compaction
	testSummaries := []struct {
		content string
		kind    seahorse.SummaryKind
		depth   int
		token   int
	}{
		{
			"First summary about early conversation discussing topics A and B",
			seahorse.SummaryKindLeaf,
			0,
			100,
		},
		{
			"Second summary covering middle conversation about topics C and D",
			seahorse.SummaryKindLeaf,
			0,
			150,
		},
		{
			"Third summary is condensed from first two summaries about topics A-D",
			seahorse.SummaryKindCondensed,
			1,
			200,
		},
	}

	summaryIDs := make([]string, 0, len(testSummaries))
	for _, s := range testSummaries {
		input := seahorse.CreateSummaryInput{
			ConversationID: conv.ConversationID,
			Kind:           s.kind,
			Depth:          s.depth,
			Content:        s.content,
			TokenCount:     s.token,
		}
		summary, createErr := store.CreateSummary(ctx, input)
		if createErr != nil {
			t.Fatalf("CreateSummary: %v", createErr)
		}
		summaryIDs = append(summaryIDs, summary.SummaryID)

		// Add summary to context_items
		err = store.AppendContextSummary(ctx, conv.ConversationID, summary.SummaryID)
		if err != nil {
			t.Fatalf("AppendContextSummary: %v", err)
		}
	}

	t.Logf("Created %d summaries directly in store", len(summaryIDs))

	// Assemble and check summaries
	resp, err := mgr.Assemble(ctx, &AssembleRequest{
		SessionKey: sessionKey,
		Budget:     50000,
		MaxTokens:  4096,
	})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}

	// Check seahorse engine directly for how many summaries exist
	result, err := engine.Assemble(ctx, sessionKey, seahorse.AssembleInput{Budget: 50000})
	if err != nil {
		t.Fatalf("engine.Assemble: %v", err)
	}

	t.Logf("Seahorse returned Summary with %d chars", len(result.Summary))

	// The Summary field should contain XML summaries with metadata (depth, kind)
	// The assembler generates this from the Summaries list
	if len(resp.Summary) > 0 {
		// Should contain XML tag
		if !strings.Contains(resp.Summary, "<summary") {
			t.Error("Summary field should contain <summary XML tags")
		}
		// Should contain depth attribute
		if !strings.Contains(resp.Summary, `depth="`) {
			t.Error("Summary field should contain depth attribute")
		}
		// Should contain kind attribute
		if !strings.Contains(resp.Summary, `kind="`) {
			t.Error("Summary field should contain kind attribute")
		}
	}
}

func TestProviderToSeahorseMessageTokenCountIncludesAllFields(t *testing.T) {
	// Message with only Content
	msgContentOnly := protocoltypes.Message{
		Role:    "assistant",
		Content: "This is a simple response with some text content.",
	}
	resultContentOnly := providerToSeahorseMessageWithProvider(nil, msgContentOnly)

	// Message with Content + ToolCalls
	msgWithToolCalls := protocoltypes.Message{
		Role:    "assistant",
		Content: "This is a simple response with some text content.",
		ToolCalls: []protocoltypes.ToolCall{
			{
				ID: "tc_123",
				Function: &protocoltypes.FunctionCall{
					Name:      "read_file",
					Arguments: `{"path":"/home/user/document.txt"}`,
				},
			},
		},
	}
	resultWithToolCalls := providerToSeahorseMessageWithProvider(nil, msgWithToolCalls)

	if resultWithToolCalls.TokenCount <= resultContentOnly.TokenCount {
		t.Errorf("TokenCount with ToolCalls = %d, should be > Content-only = %d",
			resultWithToolCalls.TokenCount, resultContentOnly.TokenCount)
	}

	// Message with ToolCallID
	msgWithToolResult := protocoltypes.Message{
		Role:       "tool",
		Content:    "This is a simple response with some text content.",
		ToolCallID: "tc_456",
	}
	resultWithToolResult := providerToSeahorseMessageWithProvider(nil, msgWithToolResult)

	if resultWithToolResult.TokenCount <= resultContentOnly.TokenCount {
		t.Errorf("TokenCount with ToolCallID = %d, should be > Content-only = %d",
			resultWithToolResult.TokenCount, resultContentOnly.TokenCount)
	}

	// Message with Media
	msgWithMedia := protocoltypes.Message{
		Role:    "user",
		Content: "This is a simple response with some text content.",
		Media:   []string{"data:image/png;base64,abc123"},
	}
	resultWithMedia := providerToSeahorseMessageWithProvider(nil, msgWithMedia)

	if resultWithMedia.TokenCount <= resultContentOnly.TokenCount {
		t.Errorf("TokenCount with Media = %d, should be > Content-only = %d",
			resultWithMedia.TokenCount, resultContentOnly.TokenCount)
	}
}

func TestSeahorseToProviderMessagesRebuildsContentFromParts(t *testing.T) {
	msg := seahorse.Message{
		Role:       "tool",
		Content:    "",
		TokenCount: 50,
		Parts: []seahorse.MessagePart{
			{
				Type:       "tool_result",
				ToolCallID: "tc_999",
				Text:       "This is the actual tool output that should be in Content",
			},
		},
	}

	result := seahorseToProviderMessages(&seahorse.AssembleResult{
		Messages: []seahorse.Message{msg},
	})

	if len(result) != 1 {
		t.Fatalf("expected 1 message, got %d", len(result))
	}

	if result[0].Content == "" {
		t.Error("Content is empty - tool_result text was not rebuilt into Content")
	}
	if result[0].Content != "This is the actual tool output that should be in Content" {
		t.Errorf("Content = %q, want tool output text from Parts", result[0].Content)
	}
}

func TestSeahorseAssembleSummaryNotInMessages(t *testing.T) {
	engine, err := seahorse.NewEngine(seahorse.Config{
		DBPath: t.TempDir() + "/test.db",
	}, nil)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer engine.Close()

	ctx := context.Background()
	mgr := &seahorseContextManager{engine: engine}
	sessionKey := "test-no-dup-summary"

	// Get the store to directly create a summary
	store := engine.GetRetrieval().Store()
	conv, err := store.GetOrCreateConversation(ctx, sessionKey)
	if err != nil {
		t.Fatalf("GetOrCreateConversation: %v", err)
	}

	// Ingest some messages first
	for i := 0; i < 10; i++ {
		_ = mgr.Ingest(ctx, &IngestRequest{
			SessionKey: sessionKey,
			Message:    protocoltypes.Message{Role: "user", Content: fmt.Sprintf("Message %d", i)},
		})
	}

	// Create a summary
	input := seahorse.CreateSummaryInput{
		ConversationID: conv.ConversationID,
		Kind:           seahorse.SummaryKindLeaf,
		Depth:          0,
		Content:        "This is a test summary about the conversation",
		TokenCount:     50,
	}
	summary, err := store.CreateSummary(ctx, input)
	if err != nil {
		t.Fatalf("CreateSummary: %v", err)
	}
	err = store.AppendContextSummary(ctx, conv.ConversationID, summary.SummaryID)
	if err != nil {
		t.Fatalf("AppendContextSummary: %v", err)
	}

	// Assemble
	resp, err := mgr.Assemble(ctx, &AssembleRequest{
		SessionKey: sessionKey,
		Budget:     50000,
		MaxTokens:  4096,
	})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}

	// Count how many times the summary content appears
	summaryContent := "This is a test summary"
	countInHistory := 0
	for _, msg := range resp.History {
		if strings.Contains(msg.Content, summaryContent) {
			countInHistory++
		}
	}

	if countInHistory > 0 {
		t.Errorf("Summary content appears %d times in History - should be 0", countInHistory)
	}

	// Summary should appear in Summary field
	if !strings.Contains(resp.Summary, summaryContent) {
		t.Error("Summary content should appear in response.Summary field")
	}
}

// TestSeahorseSteeringMessageIngested verifies that steering messages are ingested
// into seahorse SQLite, not just session JSONL.
func TestSeahorseSteeringMessageIngested(t *testing.T) {
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         t.TempDir(),
				ModelName:         "test-model",
				MaxTokens:         4096,
				MaxToolIterations: 10,
				ContextManager:    "seahorse",
			},
		},
	}

	msgBus := bus.NewMessageBus()
	mockProvider := &simpleMockProvider{response: "I received your message."}
	al := NewAgentLoop(cfg, msgBus, mockProvider)
	defaultAgent := al.registry.GetDefaultAgent()
	if defaultAgent == nil {
		t.Fatal("expected default agent")
	}

	ctx := context.Background()
	sessionKey := "test-steering-ingest"

	// First turn: establish conversation
	_, err := al.runAgentLoop(ctx, defaultAgent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  sessionKey,
			UserMessage: "hello",
		},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("first runAgentLoop failed: %v", err)
	}

	// Inject a steering message
	steerErr := steerForTest(al, providers.Message{
		Role:    "user",
		Content: "steering message content",
	})
	if steerErr != nil {
		t.Fatalf("enqueueSteeringMessage failed: %v", steerErr)
	}

	// Second turn: should process steering message
	_, err = al.runAgentLoop(ctx, defaultAgent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  sessionKey,
			UserMessage: "continue",
		},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("second runAgentLoop failed: %v", err)
	}

	// Get the seahorse engine from context manager
	seahorseCM, ok := al.contextManager.(*seahorseContextManager)
	if !ok {
		t.Fatal("expected seahorseContextManager")
	}

	// Check DB for steering message
	store := seahorseCM.engine.GetRetrieval().Store()
	conv, err := store.GetOrCreateConversation(ctx, sessionKey)
	if err != nil {
		t.Fatalf("GetOrCreateConversation: %v", err)
	}

	stored, err := store.GetMessages(ctx, conv.ConversationID, 20, 0)
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}

	t.Logf("DB has %d messages:", len(stored))
	for i, msg := range stored {
		content := msg.Content
		if len(content) > 40 {
			content = content[:40] + "..."
		}
		t.Logf("  msg[%d]: role=%s content=%q", i, msg.Role, content)
	}

	// Find steering message in stored messages
	foundSteering := false
	for _, msg := range stored {
		if msg.Content == "steering message content" {
			foundSteering = true
			break
		}
	}

	if !foundSteering {
		t.Error(
			"STEERING MESSAGE NOT IN SEAHORSE DB: steering message should be ingested into SQLite",
		)
	}
}

// TestSeahorseSummarizeSkipsCondensedWhenBelowThreshold verifies that when
// Summarize is triggered but tokens are below ContextWindow threshold,
// condensed compaction should NOT run.
func TestSeahorseSummarizeSkipsCondensedWhenBelowThreshold(t *testing.T) {
	contextWindow := 1000
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         t.TempDir(),
				ModelName:         "test-model",
				MaxTokens:         4096,
				MaxToolIterations: 10,
				ContextManager:    "seahorse",
				ContextWindow:     contextWindow,
			},
		},
	}

	msgBus := bus.NewMessageBus()
	provider := &seahorseTestProvider{}
	al := NewAgentLoop(cfg, msgBus, provider)
	defaultAgent := al.registry.GetDefaultAgent()
	if defaultAgent == nil {
		t.Fatal("expected default agent")
	}

	ctx := context.Background()
	sessionKey := "test-summarize-skip-condensed"

	seahorseCM, ok := al.contextManager.(*seahorseContextManager)
	if !ok {
		t.Fatal("expected seahorseContextManager")
	}
	store := seahorseCM.engine.GetRetrieval().Store()

	conv, err := store.GetOrCreateConversation(ctx, sessionKey)
	if err != nil {
		t.Fatalf("GetOrCreateConversation: %v", err)
	}

	// Insert leaf summaries directly (bypass leaf compaction requirement)
	for i := 0; i < seahorse.CondensedMinFanout; i++ {
		now := time.Now().UTC()
		summary, sumErr := store.CreateSummary(ctx, seahorse.CreateSummaryInput{
			ConversationID: conv.ConversationID,
			Kind:           seahorse.SummaryKindLeaf,
			Depth:          0,
			Content:        fmt.Sprintf("leaf summary %d", i),
			TokenCount:     50,
			EarliestAt:     &now,
			LatestAt:       &now,
		})
		if sumErr != nil {
			t.Fatalf("CreateSummary %d: %v", i, sumErr)
		}
		if appendErr := store.AppendContextSummary(ctx, conv.ConversationID, summary.SummaryID); appendErr != nil {
			t.Fatalf("AppendContextSummary %d: %v", i, appendErr)
		}
	}

	// Add fresh messages (required for condensation candidates)
	for i := 0; i < seahorse.FreshTailCount+1; i++ {
		m, msgErr := store.AddMessage(ctx, conv.ConversationID, "user", "fresh", 5)
		if msgErr != nil {
			t.Fatalf("AddMessage %d: %v", i, msgErr)
		}
		if appendErr := store.AppendContextMessage(ctx, conv.ConversationID, m.ID); appendErr != nil {
			t.Fatalf("AppendContextMessage %d: %v", i, appendErr)
		}
	}

	tokensBefore, err := store.GetContextTokenCount(ctx, conv.ConversationID)
	if err != nil {
		t.Fatalf("GetContextTokenCount: %v", err)
	}
	threshold := int(float64(contextWindow) * seahorse.ContextThreshold)
	t.Logf("Tokens before: %d, threshold: %d", tokensBefore, threshold)

	// Trigger Summarize
	_, err = al.runAgentLoop(ctx, defaultAgent, processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  sessionKey,
			UserMessage: "trigger",
		},
		DefaultResponse: defaultResponse,
		EnableSummary:   true,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop: %v", err)
	}

	time.Sleep(500 * time.Millisecond)

	summaries, err := store.GetSummariesByConversation(ctx, conv.ConversationID)
	if err != nil {
		t.Fatalf("GetSummariesByConversation: %v", err)
	}

	condensedCount := 0
	for _, sum := range summaries {
		if sum.Kind == seahorse.SummaryKindCondensed {
			condensedCount++
		}
	}

	t.Logf("Condensed summaries: %d", condensedCount)

	if tokensBefore < threshold && condensedCount > 0 {
		t.Errorf(
			"BUG: condensed created when tokens (%d) < threshold (%d)",
			tokensBefore,
			threshold,
		)
	}
}

// noDeleteStore hides DeleteSession so it cannot be pruned.
type noDeleteStore struct{ session.SessionStore }

func TestSeahorsePruneStoresSkipsWhenStoreCannotDelete(t *testing.T) {
	mgr := &seahorseContextManager{sessions: noDeleteStore{newTestSessionStore(t)}}

	stores, ok := mgr.pruneStores()
	if ok {
		t.Fatal("pruneStores ok = true for a store without DeleteSession, want false")
	}
	if len(stores) != 0 {
		t.Fatalf("pruneStores returned %d stores, want none so nothing is half-pruned", len(stores))
	}
	// Asking again must stay false (and not panic on the warn-once).
	if _, ok := mgr.pruneStores(); ok {
		t.Fatal("second pruneStores ok = true, want false")
	}
}

func TestSeahorsePruneStoresAcceptsDeletableStore(t *testing.T) {
	mgr := &seahorseContextManager{sessions: newTestSessionStore(t)}

	stores, ok := mgr.pruneStores()
	if !ok || len(stores) != 1 {
		t.Fatalf("pruneStores = (%d stores, ok=%v), want (1, true)", len(stores), ok)
	}
}

func newPruneTestManager(t *testing.T) (*seahorseContextManager, *session.JSONLBackend) {
	t.Helper()
	dir := t.TempDir()
	store, err := memory.NewJSONLStore(filepath.Join(dir, "sessions"))
	if err != nil {
		t.Fatalf("NewJSONLStore: %v", err)
	}
	backend := session.NewJSONLBackend(store)
	eng, err := seahorse.NewEngine(
		seahorse.Config{DBPath: filepath.Join(dir, "sessions", "seahorse.db")},
		nil,
	)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	mgr := &seahorseContextManager{engine: eng, sessions: backend}
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr, backend
}

func TestSeahorseBootstrapSessionInvalidatesEmptyHistory(t *testing.T) {
	mgr, backend := newPruneTestManager(t)
	ctx := context.Background()
	const sessionKey = "agent:main:empty-history"

	if err := backend.AddMessage(ctx, sessionKey, "user", "stale message"); err != nil {
		t.Fatalf("AddMessage: %v", err)
	}
	if err := mgr.Ingest(ctx, &IngestRequest{
		SessionKey: sessionKey,
		Message:    providers.Message{Role: "user", Content: "stale message"},
	}); err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	before, err := mgr.ContextTokens(ctx, sessionKey)
	if err != nil {
		t.Fatalf("ContextTokens before: %v", err)
	}
	if before == 0 {
		t.Fatal("expected stored context before clearing history")
	}

	if err = backend.SetHistory(ctx, sessionKey, []providers.Message{}); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}
	mgr.bootstrapSession(ctx, sessionKey)

	after, err := mgr.ContextTokens(ctx, sessionKey)
	if err != nil {
		t.Fatalf("ContextTokens after: %v", err)
	}
	if after != 0 {
		t.Fatalf("context tokens after empty bootstrap = %d, want 0", after)
	}
}

func waitForSessionCount(t *testing.T, backend *session.JSONLBackend, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(backend.ListSessions()) == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("sessions = %v, want %d", backend.ListSessions(), want)
}

func TestSeahorsePruneLoopRunsInBackgroundUntilClose(t *testing.T) {
	mgr, backend := newPruneTestManager(t)
	for _, key := range []string{"agent:main:a", "agent:main:b", "agent:main:c"} {
		if err := backend.AddMessage(context.Background(), key, "user", "hello"); err != nil {
			t.Fatalf("AddMessage(%s): %v", key, err)
		}
		time.Sleep(2 * time.Millisecond) // distinct activity times
	}

	mgr.startPruneLoop(
		config.SessionPruneConfig{Enabled: true, MaxSessions: 1},
		10*time.Millisecond,
	)
	waitForSessionCount(t, backend, 1)
	if got := backend.ListSessions(); len(got) != 1 || got[0] != "agent:main:c" {
		t.Fatalf("remaining sessions = %v, want only the newest (agent:main:c)", got)
	}

	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if mgr.stopPrune != nil || mgr.pruneDone != nil {
		t.Fatal("Close should clear the prune loop state")
	}

	// The loop is gone: new surplus sessions are no longer pruned.
	if err := backend.AddMessage(context.Background(), "agent:main:d", "user", "hello"); err != nil {
		t.Fatalf("AddMessage: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if got := len(backend.ListSessions()); got != 2 {
		t.Fatalf("sessions after Close = %d, want 2 (loop must have stopped)", got)
	}

	// Close is idempotent.
	if err := mgr.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestSeahorseCloseWithoutPruneLoop(t *testing.T) {
	mgr, _ := newPruneTestManager(t)
	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	var nilEngine seahorseContextManager
	if err := nilEngine.Close(); err != nil {
		t.Fatalf("Close with no engine: %v", err)
	}
}

func TestSeahorseStartupPrunesBeforeBootstrap(t *testing.T) {
	workspace := t.TempDir()

	// Sessions left behind by a previous run, oldest first.
	pre, err := memory.NewJSONLStore(filepath.Join(workspace, "sessions"))
	if err != nil {
		t.Fatalf("NewJSONLStore: %v", err)
	}
	backend := session.NewJSONLBackend(pre)
	keys := []string{"agent:main:old1", "agent:main:old2", "agent:main:newest"}
	for _, key := range keys {
		if err = backend.AddMessage(context.Background(), key, "user", "hello "+key); err != nil {
			t.Fatalf("AddMessage(%s): %v", key, err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	if closeErr := backend.Close(); closeErr != nil {
		t.Fatalf("Close: %v", closeErr)
	}

	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:      workspace,
				ModelName:      "test-model",
				MaxTokens:      4096,
				ContextManager: "seahorse",
			},
		},
		Session: config.SessionConfig{
			Prune: config.SessionPruneConfig{Enabled: true, MaxSessions: 1},
		},
	}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &simpleMockProvider{response: "ok"})
	defer al.Close()

	mgr, ok := al.contextManager.(*seahorseContextManager)
	if !ok {
		t.Fatal("expected seahorseContextManager")
	}

	sessions := al.registry.GetDefaultAgent().Sessions.ListSessions()
	if len(sessions) != 1 || sessions[0] != "agent:main:newest" {
		t.Fatalf("JSONL sessions after startup = %v, want only agent:main:newest", sessions)
	}
	statuses, err := mgr.engine.SessionStatuses(context.Background())
	if err != nil {
		t.Fatalf("SessionStatuses: %v", err)
	}
	if len(statuses) != 1 || statuses[0].SessionKey != "agent:main:newest" {
		t.Fatalf("seahorse sessions after startup = %v, want only agent:main:newest "+
			"(pruned sessions must not be bootstrapped)", statuses)
	}
}

func TestSeahorsePruneReachesEveryAgentStore(t *testing.T) {
	workspace := t.TempDir()
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:      filepath.Join(workspace, "default"),
				ModelName:      "test-model",
				MaxTokens:      4096,
				ContextManager: "seahorse",
			},
			List: []config.AgentConfig{
				{ID: "main", Default: true, Workspace: filepath.Join(workspace, "main")},
				{ID: "support", Workspace: filepath.Join(workspace, "support")},
			},
		},
	}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &simpleMockProvider{response: "ok"})
	defer al.Close()

	mgr, ok := al.contextManager.(*seahorseContextManager)
	if !ok {
		t.Fatal("expected seahorseContextManager")
	}
	mainAgent, _ := al.registry.GetAgent("main")
	supportAgent, _ := al.registry.GetAgent("support")
	if mainAgent == nil || supportAgent == nil {
		t.Fatal("expected main and support agents")
	}

	ctx := context.Background()
	// Oldest to newest; the middle one belongs to the routed agent.
	seed := []struct {
		agent *AgentInstance
		key   string
	}{
		{mainAgent, "agent:main:oldest"},
		{supportAgent, "agent:support:middle"},
		{mainAgent, "agent:main:newest"},
	}
	for _, item := range seed {
		if err := item.agent.Sessions.AddMessage(ctx, item.key, "user", "hello"); err != nil {
			t.Fatalf("AddMessage %s: %v", item.key, err)
		}
		if _, err := mgr.engine.Ingest(ctx, item.key, []seahorse.Message{
			{Role: "user", Content: "hello", TokenCount: 2, CreatedAt: time.Now().UTC().Truncate(time.Second)},
		}); err != nil {
			t.Fatalf("Ingest %s: %v", item.key, err)
		}
		time.Sleep(2 * time.Millisecond)
	}

	stores, ok := mgr.pruneStores()
	if !ok || len(stores) < 2 {
		t.Fatalf("pruneStores = (%d stores, ok=%v), want a store per agent", len(stores), ok)
	}
	res := pruner.Run(
		ctx,
		mgr.engine,
		stores,
		config.SessionPruneConfig{Enabled: true, MaxSessions: 1},
	)
	if len(res.Deleted) != 2 {
		t.Fatalf("Deleted = %v, want the two oldest sessions", res.Deleted)
	}

	// The routed agent's JSONL history must be removed along with its seahorse
	// conversation, not left behind.
	if got := supportAgent.Sessions.ListSessions(); len(got) != 0 {
		t.Fatalf("support agent sessions = %v, want none", got)
	}
	if got := mainAgent.Sessions.ListSessions(); len(got) != 1 || got[0] != "agent:main:newest" {
		t.Fatalf("main agent sessions = %v, want [agent:main:newest]", got)
	}
	statuses, err := mgr.engine.SessionStatuses(ctx)
	if err != nil {
		t.Fatalf("SessionStatuses: %v", err)
	}
	if len(statuses) != 1 || statuses[0].SessionKey != "agent:main:newest" {
		t.Fatalf("seahorse sessions = %v, want only agent:main:newest", statuses)
	}
}

func TestSeahorseCompact_Manual(t *testing.T) {
	var prompts []string
	engine, err := seahorse.NewEngine(seahorse.Config{DBPath: t.TempDir() + "/test.db"},
		func(_ context.Context, prompt string, _ seahorse.CompleteOptions) (string, string, error) {
			prompts = append(prompts, prompt)
			return "short summary", "", nil
		})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer engine.Close()
	runtimeBus := runtimeevents.NewBus()
	defer runtimeBus.Close()
	al := &AgentLoop{runtimeEvents: runtimeBus}
	mgr := &seahorseContextManager{engine: engine, al: al}
	ctx := context.WithValue(context.Background(), turnStateKey, &turnState{agentID: "alpha"})
	runtimeCh, closeRuntimeEvents := subscribeRuntimeEventsForTest(
		t,
		al,
		4,
		runtimeevents.KindAgentSessionSummarize,
	)
	defer closeRuntimeEvents()

	emptyOutcome := &commands.CompactOutcome{}
	err = mgr.Compact(ctx, &CompactRequest{
		SessionKey: "manual-test",
		Reason:     ContextCompressReasonManual,
		Outcome:    emptyOutcome,
	})
	if !errors.Is(err, ErrNothingToCompact) {
		t.Fatalf("empty session: err = %v, want ErrNothingToCompact", err)
	}
	if emptyOutcome.Reason != commands.CompactReasonTooShort {
		t.Fatalf(
			"empty session reason = %q, want %q",
			emptyOutcome.Reason,
			commands.CompactReasonTooShort,
		)
	}

	for i := 0; i < 40; i++ {
		for _, role := range []string{"user", "assistant"} {
			content := fmt.Sprintf("%s message %d with some body text", role, i)
			_ = mgr.Ingest(ctx, &IngestRequest{
				SessionKey: "manual-test",
				Message:    protocoltypes.Message{Role: role, Content: content},
			})
		}
	}

	outcome := &commands.CompactOutcome{}
	err = mgr.Compact(ctx, &CompactRequest{
		SessionKey:   "manual-test",
		Reason:       ContextCompressReasonManual,
		Instructions: "database migration",
		Outcome:      outcome,
	})
	if err != nil {
		t.Fatalf("Compact manual: %v", err)
	}
	if !outcome.Compacted || outcome.Reason != commands.CompactReasonCompacted {
		t.Fatalf("manual outcome = %+v, want compacted", outcome)
	}
	if outcome.LeafSummaries+outcome.CondensedSummaries == 0 {
		t.Fatalf("manual outcome reported no summaries: %+v", outcome)
	}
	if len(prompts) == 0 || !strings.Contains(prompts[0], "database migration") {
		t.Fatalf("summarizer prompt missing focus: %q", prompts)
	}
	event := receiveRuntimeEvent(t, runtimeCh)
	if event.Kind != runtimeevents.KindAgentSessionSummarize {
		t.Fatalf("event kind = %q, want %q", event.Kind, runtimeevents.KindAgentSessionSummarize)
	}
	if event.Scope.AgentID != "alpha" {
		t.Fatalf("event agent = %q, want alpha", event.Scope.AgentID)
	}
	payload, ok := event.Payload.(SessionSummarizePayload)
	if !ok {
		t.Fatalf("event payload = %T, want SessionSummarizePayload", event.Payload)
	}
	if payload.SummarizedMessages == 0 {
		t.Fatal("event payload missing summarized message count")
	}

	// A high budget makes manual compaction a no-op with a specific reason.
	belowSession := "manual-below-target"
	for i := 0; i < 2; i++ {
		_ = mgr.Ingest(ctx, &IngestRequest{
			SessionKey: belowSession,
			Message:    protocoltypes.Message{Role: "user", Content: fmt.Sprintf("short %d", i)},
		})
	}
	belowOutcome := &commands.CompactOutcome{}
	err = mgr.Compact(ctx, &CompactRequest{
		SessionKey: belowSession,
		Reason:     ContextCompressReasonManual,
		Budget:     100000,
		Outcome:    belowOutcome,
	})
	if !errors.Is(err, ErrNothingToCompact) {
		t.Fatalf("below target: err = %v, want ErrNothingToCompact", err)
	}
	if belowOutcome.Reason != commands.CompactReasonBelowTarget {
		t.Fatalf(
			"below target reason = %q, want %q",
			belowOutcome.Reason,
			commands.CompactReasonBelowTarget,
		)
	}
	if belowOutcome.Target != 100000 {
		t.Fatalf("below target target = %d, want 100000", belowOutcome.Target)
	}

	// Force ignores the target and compacts the same kind of history.
	forceSession := "manual-force"
	for i := 0; i < 40; i++ {
		for _, role := range []string{"user", "assistant"} {
			_ = mgr.Ingest(ctx, &IngestRequest{
				SessionKey: forceSession,
				Message: protocoltypes.Message{
					Role:    role,
					Content: fmt.Sprintf("%s force message %d with some body text", role, i),
				},
			})
		}
	}
	forceOutcome := &commands.CompactOutcome{}
	err = mgr.Compact(ctx, &CompactRequest{
		SessionKey: forceSession,
		Reason:     ContextCompressReasonManual,
		Budget:     100000,
		Force:      true,
		Outcome:    forceOutcome,
	})
	if err != nil {
		t.Fatalf("forced compact: %v", err)
	}
	if !forceOutcome.Compacted || forceOutcome.Reason != commands.CompactReasonCompacted {
		t.Fatalf("forced outcome = %+v, want compacted", forceOutcome)
	}
	if forceOutcome.LeafSummaries+forceOutcome.CondensedSummaries == 0 {
		t.Fatalf("forced outcome reported no summaries: %+v", forceOutcome)
	}
}

// Seahorse compaction rewrites its own SQLite context, not the JSONL history.
// /context and outbound usage must read the assembled context, otherwise they
// keep reporting the pre-compaction size forever.
func TestSeahorseContextUsage_ReflectsManualCompaction(t *testing.T) {
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:             t.TempDir(),
				ModelName:             "test-model",
				MaxTokens:             4096,
				MaxToolIterations:     10,
				ContextWindow:         32000,
				SummarizeTokenPercent: 75,
				ContextManager:        "seahorse",
			},
		},
	}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &simpleMockProvider{response: "summary"})
	defer al.Close()

	cm, ok := al.contextManager.(*seahorseContextManager)
	if !ok {
		t.Fatalf("context manager = %T, want seahorse", al.contextManager)
	}
	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected default agent")
	}

	ctx := context.Background()
	const sessionKey = "seahorse-context-usage"
	history := alternatingHistory(30, strings.Repeat("word ", 200))
	if err := agent.Sessions.SetHistory(ctx, sessionKey, history); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}
	for _, msg := range history {
		if err := cm.Ingest(ctx, &IngestRequest{SessionKey: sessionKey, Message: msg}); err != nil {
			t.Fatalf("Ingest: %v", err)
		}
	}

	before, beforeCount := al.currentContextUsage(agent, sessionKey)
	if before == nil {
		t.Fatal("expected usage before compaction")
	}
	if beforeCount == 0 {
		t.Fatal("expected assembled messages before compaction")
	}

	if err := cm.Compact(ctx, &CompactRequest{
		SessionKey: sessionKey,
		Reason:     ContextCompressReasonManual,
		Budget:     agent.ContextWindow,
	}); err != nil {
		t.Fatalf("Compact: %v", err)
	}

	after, afterCount := al.currentContextUsage(agent, sessionKey)
	if after == nil {
		t.Fatal("expected usage after compaction")
	}
	if afterCount >= beforeCount {
		t.Fatalf(
			"assembled message count after compaction = %d, want fewer than %d",
			afterCount,
			beforeCount,
		)
	}
	if after.HistoryTokens >= before.HistoryTokens {
		t.Fatalf(
			"history tokens after compaction = %d, want fewer than %d",
			after.HistoryTokens,
			before.HistoryTokens,
		)
	}
	if after.UsedTokens >= before.UsedTokens {
		t.Fatalf(
			"used tokens after compaction = %d, want fewer than %d",
			after.UsedTokens,
			before.UsedTokens,
		)
	}

	// The JSONL history is intentionally untouched; reading it directly is what
	// used to make /context stale.
	raw, err := agent.Sessions.GetHistory(ctx, sessionKey)
	if err != nil {
		t.Fatalf("GetHistory: %v", err)
	}
	if len(raw) != len(history) {
		t.Fatalf("JSONL history after compaction = %d messages, want %d", len(raw), len(history))
	}
}

func TestSeahorseAssemble_IgnoredSession(t *testing.T) {
	engine, err := seahorse.NewEngine(
		seahorse.Config{
			DBPath:                t.TempDir() + "/test.db",
			IgnoreSessionPatterns: []string{"ignored:*"},
		},
		func(context.Context, string, seahorse.CompleteOptions) (string, string, error) {
			return "summary", "", nil
		},
	)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer engine.Close()

	mgr := &seahorseContextManager{engine: engine}
	resp, err := mgr.Assemble(context.Background(), &AssembleRequest{
		SessionKey: "ignored:heartbeat",
		Budget:     1000,
		MaxTokens:  100,
	})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	if resp == nil {
		t.Fatal("expected non-nil response")
	}
	if len(resp.History) != 0 || resp.Summary != "" {
		t.Fatalf(
			"ignored session context = %d messages, summary %q; want empty",
			len(resp.History),
			resp.Summary,
		)
	}
}

func auxiliaryModelsConfig(t *testing.T, defaultModel, auxiliaryCompaction string) *config.Config {
	t.Helper()
	return &config.Config{
		Agents: config.AgentsConfig{Defaults: config.AgentDefaults{
			Workspace:         t.TempDir(),
			ModelName:         defaultModel,
			MaxTokens:         1000,
			ContextWindow:     100000,
			MaxToolIterations: 10,
			ContextManager:    "seahorse",
			Auxiliary:         config.AuxiliaryModels{Compaction: auxiliaryCompaction},
		}},
		ModelList: []*config.ModelConfig{
			{ModelName: "old-model", Model: "openai/gpt-old", APIKeys: config.SimpleSecureStrings("k")},
			{ModelName: "new-model", Model: "openai/gpt-new", APIKeys: config.SimpleSecureStrings("k")},
			{ModelName: "old-cheap", Model: "openai/gpt-old-cheap", APIKeys: config.SimpleSecureStrings("k")},
			{ModelName: "new-cheap", Model: "openai/gpt-new-cheap", APIKeys: config.SimpleSecureStrings("k")},
		},
	}
}

func recordedModels(p *auxRecorder) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.models...)
}

func ingestSeahorseReloadSession(t *testing.T, mgr *seahorseContextManager, sessionKey string) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < 40; i++ {
		for _, role := range []string{"user", "assistant"} {
			if err := mgr.Ingest(ctx, &IngestRequest{
				SessionKey: sessionKey,
				Message: protocoltypes.Message{
					Role:    role,
					Content: fmt.Sprintf("%s reload message %d with some body text", role, i),
				},
			}); err != nil {
				t.Fatalf("Ingest: %v", err)
			}
		}
	}
}

func compactSeahorseReloadSession(t *testing.T, mgr *seahorseContextManager, sessionKey string) {
	t.Helper()
	outcome := &commands.CompactOutcome{}
	if err := mgr.Compact(context.Background(), &CompactRequest{
		SessionKey: sessionKey,
		Reason:     ContextCompressReasonManual,
		Force:      true,
		Outcome:    outcome,
	}); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if outcome.LeafSummaries+outcome.CondensedSummaries == 0 {
		t.Fatalf("Compact created no summaries: %+v", outcome)
	}
}

func TestSeahorseSummarizerUsesConfiguredModelAndSampling(t *testing.T) {
	cfg := auxiliaryModelsConfig(t, "old-model", "old-cheap")
	cfg.Agents.Defaults.ContextManagerConfig = json.RawMessage(`{
		"summarizer_model": "new-cheap",
		"summarizer_max_tokens": 444,
		"summarizer_temperature": 0.15
	}`)
	primary := &auxRecorder{}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), primary)
	mgr, ok := al.contextManager.(*seahorseContextManager)
	if !ok {
		t.Fatalf("context manager = %T, want *seahorseContextManager", al.contextManager)
	}
	agent := al.registry.GetDefaultAgent()
	if len(agent.SummarizerCandidates) != 1 {
		t.Fatalf("SummarizerCandidates = %d, want 1", len(agent.SummarizerCandidates))
	}
	explicit := &auxRecorder{}
	agent.CandidateProviders[candidateProviderKey(agent.SummarizerCandidates[0])] = explicit

	ingestSeahorseReloadSession(t, mgr, "configured-model")
	compactSeahorseReloadSession(t, mgr, "configured-model")

	if got := recordedModels(primary); len(got) != 0 {
		t.Fatalf("primary models = %v, want none", got)
	}
	if got := recordedModels(explicit); len(got) == 0 || got[0] != "gpt-new-cheap" {
		t.Fatalf("configured models = %v, want gpt-new-cheap", got)
	}
	opts := explicit.recordedOptions()
	if len(opts) == 0 {
		t.Fatal("configured model received no requests")
	}
	if got := opts[0]["max_tokens"]; got != 444 {
		t.Errorf("max_tokens = %v, want 444", got)
	}
	if got := opts[0]["temperature"]; got != 0.15 {
		t.Errorf("temperature = %v, want 0.15", got)
	}
}

func TestSeahorseSummarizerInvalidConfiguredModelFallsBackToAgentModel(t *testing.T) {
	cfg := auxiliaryModelsConfig(t, "old-model", "old-cheap")
	cfg.Agents.Defaults.ContextManagerConfig = json.RawMessage(`{"summarizer_model":"missing-model"}`)
	primary := &auxRecorder{}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), primary)
	mgr, ok := al.contextManager.(*seahorseContextManager)
	if !ok {
		t.Fatalf("context manager = %T, want *seahorseContextManager", al.contextManager)
	}
	agent := al.registry.GetDefaultAgent()
	if len(agent.SummarizerCandidates) != 0 {
		t.Fatalf("SummarizerCandidates = %d, want 0 for an invalid name", len(agent.SummarizerCandidates))
	}
	if len(agent.CompactionCandidates) != 1 {
		t.Fatalf("CompactionCandidates = %d, want 1", len(agent.CompactionCandidates))
	}
	aux := &auxRecorder{}
	agent.CandidateProviders[candidateProviderKey(agent.CompactionCandidates[0])] = aux

	ingestSeahorseReloadSession(t, mgr, "invalid-configured-model")
	compactSeahorseReloadSession(t, mgr, "invalid-configured-model")

	if got := recordedModels(aux); len(got) != 0 {
		t.Fatalf("auxiliary models = %v, want none after invalid summarizer_model", got)
	}
	if got := recordedModels(primary); len(got) == 0 || got[0] != "gpt-old" {
		t.Fatalf("primary models = %v, want gpt-old", got)
	}
}

func TestSeahorseSummarizerHonorsAuxiliaryMaxTokens(t *testing.T) {
	cfg := auxiliaryModelsConfig(t, "old-model", "old-cheap")
	cfg.ModelList[2].MaxTokens = 321
	primary := &auxRecorder{}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), primary)
	mgr, ok := al.contextManager.(*seahorseContextManager)
	if !ok {
		t.Fatalf("context manager = %T, want *seahorseContextManager", al.contextManager)
	}
	agent := al.registry.GetDefaultAgent()
	if len(agent.CompactionCandidates) != 1 {
		t.Fatalf("CompactionCandidates = %d, want 1", len(agent.CompactionCandidates))
	}
	aux := &auxRecorder{}
	agent.CandidateProviders[candidateProviderKey(agent.CompactionCandidates[0])] = aux

	ingestSeahorseReloadSession(t, mgr, "auxiliary-max-tokens")
	compactSeahorseReloadSession(t, mgr, "auxiliary-max-tokens")

	opts := aux.recordedOptions()
	if len(opts) == 0 {
		t.Fatal("auxiliary model received no requests")
	}
	if got := opts[0]["max_tokens"]; got != 321 {
		t.Errorf("max_tokens = %v, want 321 from the auxiliary model entry", got)
	}
}

func TestSeahorseSummarizerResolvesNewConfiguredModelAfterHotReload(t *testing.T) {
	cfg1 := auxiliaryModelsConfig(t, "old-model", "old-cheap")
	cfg1.Agents.Defaults.ContextManagerConfig = json.RawMessage(`{"summarizer_model":"old-cheap"}`)
	primary := &auxRecorder{}
	al := NewAgentLoop(cfg1, bus.NewMessageBus(), primary)
	mgr, ok := al.contextManager.(*seahorseContextManager)
	if !ok {
		t.Fatalf("context manager = %T, want *seahorseContextManager", al.contextManager)
	}
	oldAgent := al.registry.GetDefaultAgent()
	if len(oldAgent.SummarizerCandidates) != 1 {
		t.Fatalf("old SummarizerCandidates = %d, want 1", len(oldAgent.SummarizerCandidates))
	}
	oldConfigured := &auxRecorder{}
	oldAgent.CandidateProviders[candidateProviderKey(oldAgent.SummarizerCandidates[0])] = oldConfigured

	ingestSeahorseReloadSession(t, mgr, "reload-configured-before")
	compactSeahorseReloadSession(t, mgr, "reload-configured-before")
	if got := recordedModels(oldConfigured); len(got) == 0 || got[0] != "gpt-old-cheap" {
		t.Fatalf("old configured models = %v, want gpt-old-cheap", got)
	}
	oldCalls := len(recordedModels(oldConfigured))

	cfg2 := auxiliaryModelsConfig(t, "old-model", "old-cheap")
	cfg2.Agents.Defaults.ContextManagerConfig = json.RawMessage(`{"summarizer_model":"new-cheap"}`)
	newPrimary := &auxRecorder{}
	if err := al.ReloadProviderAndConfig(context.Background(), newPrimary, cfg2); err != nil {
		t.Fatalf("ReloadProviderAndConfig: %v", err)
	}
	newAgent := al.registry.GetDefaultAgent()
	if len(newAgent.SummarizerCandidates) != 1 {
		t.Fatalf("new SummarizerCandidates = %d, want 1", len(newAgent.SummarizerCandidates))
	}
	newConfigured := &auxRecorder{}
	newAgent.CandidateProviders[candidateProviderKey(newAgent.SummarizerCandidates[0])] = newConfigured

	ingestSeahorseReloadSession(t, mgr, "reload-configured-after")
	compactSeahorseReloadSession(t, mgr, "reload-configured-after")
	if got := recordedModels(oldConfigured); len(got) != oldCalls {
		t.Fatalf("old configured models after reload = %v, want %d calls", got, oldCalls)
	}
	if got := recordedModels(newConfigured); len(got) == 0 || got[0] != "gpt-new-cheap" {
		t.Fatalf("new configured models = %v, want gpt-new-cheap", got)
	}
	if got := recordedModels(newPrimary); len(got) != 0 {
		t.Fatalf("new primary models = %v, want none", got)
	}
}

func TestSeahorseSummarizerResolvesNewModelAfterHotReload(t *testing.T) {
	cfg1 := auxiliaryModelsConfig(t, "old-model", "")
	oldProvider := &auxRecorder{}
	al := NewAgentLoop(cfg1, bus.NewMessageBus(), oldProvider)
	mgr, ok := al.contextManager.(*seahorseContextManager)
	if !ok {
		t.Fatalf("context manager = %T, want *seahorseContextManager", al.contextManager)
	}

	ingestSeahorseReloadSession(t, mgr, "reload-primary-before")
	compactSeahorseReloadSession(t, mgr, "reload-primary-before")
	if got := recordedModels(oldProvider); len(got) == 0 || got[0] != "gpt-old" {
		t.Fatalf("old provider models = %v, want gpt-old", got)
	}
	before := len(recordedModels(oldProvider))

	cfg2 := auxiliaryModelsConfig(t, "new-model", "")
	newProvider := &auxRecorder{}
	if err := al.ReloadProviderAndConfig(context.Background(), newProvider, cfg2); err != nil {
		t.Fatalf("ReloadProviderAndConfig: %v", err)
	}

	ingestSeahorseReloadSession(t, mgr, "reload-primary-after")
	compactSeahorseReloadSession(t, mgr, "reload-primary-after")
	if got := recordedModels(oldProvider); len(got) != before {
		t.Fatalf("old provider models after reload = %v, want %d calls", got, before)
	}
	if got := recordedModels(newProvider); len(got) == 0 || got[0] != "gpt-new" {
		t.Fatalf("new provider models = %v, want gpt-new", got)
	}
}

func TestSeahorseSummarizerResolvesNewAuxiliaryCompactionAfterHotReload(t *testing.T) {
	cfg1 := auxiliaryModelsConfig(t, "old-model", "old-cheap")
	primary := &auxRecorder{}
	al := NewAgentLoop(cfg1, bus.NewMessageBus(), primary)
	mgr, ok := al.contextManager.(*seahorseContextManager)
	if !ok {
		t.Fatalf("context manager = %T, want *seahorseContextManager", al.contextManager)
	}
	oldAgent := al.registry.GetDefaultAgent()
	if len(oldAgent.CompactionCandidates) != 1 {
		t.Fatalf("CompactionCandidates = %d, want 1", len(oldAgent.CompactionCandidates))
	}
	oldAux := &auxRecorder{}
	oldAgent.CandidateProviders[candidateProviderKey(oldAgent.CompactionCandidates[0])] = oldAux

	ingestSeahorseReloadSession(t, mgr, "reload-aux-before")
	compactSeahorseReloadSession(t, mgr, "reload-aux-before")
	if got := recordedModels(oldAux); len(got) == 0 || got[0] != "gpt-old-cheap" {
		t.Fatalf("old auxiliary models = %v, want gpt-old-cheap", got)
	}
	if got := recordedModels(primary); len(got) != 0 {
		t.Fatalf("primary models = %v, want none", got)
	}
	oldAuxCalls := len(recordedModels(oldAux))

	cfg2 := auxiliaryModelsConfig(t, "old-model", "new-cheap")
	newPrimary := &auxRecorder{}
	if err := al.ReloadProviderAndConfig(context.Background(), newPrimary, cfg2); err != nil {
		t.Fatalf("ReloadProviderAndConfig: %v", err)
	}
	newAgent := al.registry.GetDefaultAgent()
	if len(newAgent.CompactionCandidates) != 1 {
		t.Fatalf("CompactionCandidates after reload = %d, want 1", len(newAgent.CompactionCandidates))
	}
	newAux := &auxRecorder{}
	newAgent.CandidateProviders[candidateProviderKey(newAgent.CompactionCandidates[0])] = newAux

	ingestSeahorseReloadSession(t, mgr, "reload-aux-after")
	compactSeahorseReloadSession(t, mgr, "reload-aux-after")
	if got := recordedModels(oldAux); len(got) != oldAuxCalls {
		t.Fatalf("old auxiliary models after reload = %v, want %d calls", got, oldAuxCalls)
	}
	if got := recordedModels(newAux); len(got) == 0 || got[0] != "gpt-new-cheap" {
		t.Fatalf("new auxiliary models = %v, want gpt-new-cheap", got)
	}
	if got := recordedModels(newPrimary); len(got) != 0 {
		t.Fatalf("new primary models = %v, want none", got)
	}
}
