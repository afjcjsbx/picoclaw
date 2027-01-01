package agent

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/usage"
)

func TestMatchingTurnMessageTail_IgnoresInternalRuntimeFields(t *testing.T) {
	history := []providers.Message{
		{Role: "user", Content: "question"},
		{
			Role: "assistant",
			ToolCalls: []providers.ToolCall{
				{
					ID:   "call_1",
					Type: "function",
					Function: &providers.FunctionCall{
						Name:      "read_file",
						Arguments: `{"path":"/tmp/test"}`,
					},
				},
			},
		},
	}

	persisted := []providers.Message{
		userPromptMessage("question", nil),
		{
			Role: "assistant",
			ToolCalls: []providers.ToolCall{
				{
					ID:               "call_1",
					Type:             "function",
					Name:             "read_file",
					Arguments:        map[string]any{"path": "/tmp/test"},
					ThoughtSignature: "internal-signature",
					Function: &providers.FunctionCall{
						Name:             "read_file",
						Arguments:        `{"path":"/tmp/test"}`,
						ThoughtSignature: "internal-signature",
					},
				},
			},
		},
	}

	if got := matchingTurnMessageTail(history, persisted); got != 2 {
		t.Fatalf("matchingTurnMessageTail() = %d, want 2", got)
	}
}

func TestSplitHistoryForActiveTurn_ProtectsPersistedTail(t *testing.T) {
	history := []providers.Message{
		{Role: "user", Content: "old question"},
		{Role: "assistant", Content: "old answer"},
		{Role: "user", Content: "current question"},
		{Role: "tool", Content: "tool output", ToolCallID: "call_1"},
	}

	persisted := []providers.Message{
		userPromptMessage("current question", nil),
		{Role: "tool", Content: "tool output", ToolCallID: "call_1"},
	}

	stable, protected := splitHistoryForActiveTurn(history, persisted)
	if len(stable) != 2 {
		t.Fatalf("stable history len = %d, want 2", len(stable))
	}
	if len(protected) != 2 {
		t.Fatalf("protected tail len = %d, want 2", len(protected))
	}
	if protected[0].Content != "current question" {
		t.Fatalf("protected[0].Content = %q, want current question", protected[0].Content)
	}
}

func TestTurnStateAddUsageAggregatesCalls(t *testing.T) {
	ts := &turnState{}
	ts.AddUsage("model-a", nil)
	ts.AddUsage("model-a", &providers.UsageInfo{})
	if got := ts.GetTurnUsage(); got != nil {
		t.Fatalf("GetTurnUsage() = %+v, want nil for empty usage", got)
	}

	ts.AddUsage("model-a", &providers.UsageInfo{
		PromptTokens:        120,
		CompletionTokens:    30,
		TotalTokens:         150,
		CacheReadTokens:     10,
		CacheCreationTokens: 5,
		CostUSD:             0.001,
		DurationMS:          1200,
	})
	ts.AddUsage("model-a", &providers.UsageInfo{
		PromptTokens:     200,
		CompletionTokens: 50,
		TotalTokens:      250,
		CacheReadTokens:  20,
		CostUSD:          0.002,
		DurationMS:       800,
	})

	want := providers.UsageInfo{
		PromptTokens:        320,
		CompletionTokens:    80,
		TotalTokens:         400,
		CacheReadTokens:     30,
		CacheCreationTokens: 5,
		CostUSD:             0.003,
		Requests:            2,
		ContextTokens:       200,
		DurationMS:          2000,
	}
	if got := ts.GetTurnUsage(); got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("GetTurnUsage() = %+v, want %+v", got, want)
	}
}

func TestTurnStateTimingAggregatesToolsAndTTFT(t *testing.T) {
	ts := &turnState{}
	ts.AddUsage("model", &providers.UsageInfo{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15})
	ts.recordToolDuration(150 * time.Millisecond)
	ts.recordToolDuration(50 * time.Millisecond)
	ts.recordToolDuration(0)
	ts.recordToolCalls(2)
	ts.recordToolCalls(1)
	ts.recordToolCalls(0)
	ts.recordTTFT(2 * time.Second)
	ts.recordTTFT(4 * time.Second)
	ts.recordTTFT(0)

	got := ts.GetTurnUsage()
	if got == nil {
		t.Fatal("GetTurnUsage() = nil, want aggregate")
	}
	if got.ToolDurationMS != 200 {
		t.Fatalf("ToolDurationMS = %d, want 200", got.ToolDurationMS)
	}
	if got.ToolCalls != 3 {
		t.Fatalf("ToolCalls = %d, want 3", got.ToolCalls)
	}
	if got.AverageTTFTMS != 3000 {
		t.Fatalf("AverageTTFTMS = %d, want 3000", got.AverageTTFTMS)
	}
	if got.ElapsedMS != 0 {
		t.Fatalf("ElapsedMS = %d, want 0 before the turn is sealed", got.ElapsedMS)
	}
}

func TestTurnStateSealTurnUsageFreezesElapsed(t *testing.T) {
	ts := &turnState{startedAt: time.Now().Add(-2 * time.Second)}
	ts.AddUsage("model", &providers.UsageInfo{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15})

	ts.sealTurnUsage()
	first := ts.GetTurnUsage()
	if first == nil || first.ElapsedMS < 1900 {
		t.Fatalf("sealed usage = %+v, want elapsed turn duration", first)
	}

	ts.mu.Lock()
	ts.startedAt = time.Now().Add(-time.Hour)
	ts.mu.Unlock()
	ts.sealTurnUsage()
	if second := ts.GetTurnUsage(); second == nil || second.ElapsedMS != first.ElapsedMS {
		t.Fatalf("second sealed usage = %+v, want unchanged elapsed %d", second, first.ElapsedMS)
	}
}

func TestTurnStateTimingDoesNotCreateUsageWithoutTokensOrCost(t *testing.T) {
	ts := &turnState{startedAt: time.Now()}
	ts.recordToolDuration(time.Second)
	ts.recordTTFT(time.Second)
	ts.sealTurnUsage()

	if got := ts.GetTurnUsage(); got != nil {
		t.Fatalf("GetTurnUsage() = %+v, want nil for timing-only turn", got)
	}
}

func TestTurnStateSnapshotIncludesSubagentMetadata(t *testing.T) {
	ts := &turnState{
		turnID:  "turn-1",
		childID: "subturn-7",
		label:   "review",
		goal:    "check the patch",
		agentID: "main",
		agent: &AgentInstance{
			Model:                   "provider/model",
			ThinkingLevel:           ThinkingHigh,
			ThinkingLevelConfigured: true,
		},
		channel: "pico",
		chatID:  "pico:session-1",
		depth:   1,
	}
	ts.AddUsage("provider/model", &providers.UsageInfo{
		PromptTokens:     120,
		CompletionTokens: 30,
		TotalTokens:      150,
	})

	snapshot := ts.snapshot()
	if snapshot.Model != "provider/model" {
		t.Fatalf("Model = %q, want provider/model", snapshot.Model)
	}
	if snapshot.ThinkingLevel != "high" {
		t.Fatalf("ThinkingLevel = %q, want high", snapshot.ThinkingLevel)
	}
	if snapshot.TotalTokens != 150 {
		t.Fatalf("TotalTokens = %d, want 150", snapshot.TotalTokens)
	}
	if snapshot.ChatID != "pico:session-1" {
		t.Fatalf("ChatID = %q, want pico:session-1", snapshot.ChatID)
	}
}

func TestTurnStateAddUsageSplitsMultiModelTurns(t *testing.T) {
	ts := &turnState{}
	ts.AddUsage("light", &providers.UsageInfo{PromptTokens: 100, CompletionTokens: 10, TotalTokens: 110})
	ts.AddUsage("light", &providers.UsageInfo{PromptTokens: 120, CompletionTokens: 10, TotalTokens: 130})
	ts.AddUsage(
		"primary",
		&providers.UsageInfo{PromptTokens: 300, CompletionTokens: 40, TotalTokens: 340, CostUSD: 0.01},
	)

	got := ts.GetTurnUsage()
	if got == nil {
		t.Fatal("GetTurnUsage() = nil, want aggregate")
	}
	if got.Requests != 3 || got.PromptTokens != 520 || got.ContextTokens != 300 {
		t.Fatalf("aggregate = %+v", got)
	}
	want := []providers.ModelUsage{
		{
			Model: "light",
			Usage: providers.UsageInfo{PromptTokens: 220, CompletionTokens: 20, TotalTokens: 240, Requests: 2},
		},
		{
			Model: "primary",
			Usage: providers.UsageInfo{
				PromptTokens:     300,
				CompletionTokens: 40,
				TotalTokens:      340,
				CostUSD:          0.01,
				Requests:         1,
			},
		},
	}
	if !reflect.DeepEqual(got.ByModel, want) {
		t.Fatalf("ByModel = %+v, want %+v", got.ByModel, want)
	}

	got.ByModel[0].Usage.Requests = 99
	if again := ts.GetTurnUsage(); again.ByModel[0].Usage.Requests != 2 {
		t.Fatal("GetTurnUsage() must return a copy of the per-model split")
	}
}

func TestTurnStateAddUsageLabelsMissingModelUnknown(t *testing.T) {
	ts := &turnState{}
	ts.AddUsage("", &providers.UsageInfo{PromptTokens: 5, CompletionTokens: 1, TotalTokens: 6})
	ts.AddUsage("  ", &providers.UsageInfo{PromptTokens: 5, CompletionTokens: 1, TotalTokens: 6})
	ts.AddUsage("primary", &providers.UsageInfo{PromptTokens: 7, CompletionTokens: 1, TotalTokens: 8})

	got := ts.GetTurnUsage()
	if got == nil || len(got.ByModel) != 2 {
		t.Fatalf("GetTurnUsage().ByModel = %+v, want unknown and primary", got)
	}
	if split := got.ByModel[0]; split.Model != usage.UnknownModel || split.Usage.Requests != 2 {
		t.Fatalf("ByModel[0] = %+v, want both unnamed calls under %q", split, usage.UnknownModel)
	}
}

func TestTurnStateAddUsageSingleModelOmitsSplit(t *testing.T) {
	ts := &turnState{}
	ts.AddUsage("only", &providers.UsageInfo{PromptTokens: 5, CompletionTokens: 1, TotalTokens: 6})
	ts.AddUsage("only", &providers.UsageInfo{PromptTokens: 5, CompletionTokens: 1, TotalTokens: 6})
	if got := ts.GetTurnUsage(); got == nil || got.ByModel != nil {
		t.Fatalf("GetTurnUsage().ByModel = %+v, want nil for a single-model turn", got)
	}
}

func TestTrimHistoryToFitContextWindow_WithProtectedTurnTailKeepsActiveTurn(t *testing.T) {
	current := strings.Repeat("current turn ", 80)
	history := []providers.Message{
		{Role: "user", Content: strings.Repeat("old turn ", 60)},
		{Role: "assistant", Content: strings.Repeat("old reply ", 60)},
		{Role: "user", Content: current},
	}

	stable, protected := splitHistoryForActiveTurn(history, []providers.Message{
		userPromptMessage(current, nil),
	})
	trimmedStable, messages, fit := trimHistoryToFitContextWindowForProvider(nil,
		stable,
		func(trimmedHistory []providers.Message) []providers.Message {
			return append(append([]providers.Message(nil), trimmedHistory...), protected...)
		},
		120,
		nil,
		0,
	)

	if fit {
		t.Fatal("expected protected active turn alone to remain over budget")
	}
	if len(trimmedStable) != 0 {
		t.Fatalf("trimmed stable history len = %d, want 0", len(trimmedStable))
	}
	if len(messages) != 1 {
		t.Fatalf("messages len = %d, want 1 protected active-turn message", len(messages))
	}
	if messages[0].Content != current {
		t.Fatalf("messages[0].Content = %q, want protected current turn", messages[0].Content)
	}
}
