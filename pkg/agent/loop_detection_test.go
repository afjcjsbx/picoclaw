package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func TestHashToolCallCanonicalizesMapOrder(t *testing.T) {
	first := map[string]any{
		"query":   "picoclaw",
		"options": map[string]any{"limit": float64(10), "lang": "en"},
	}
	second := map[string]any{
		"options": map[string]any{"lang": "en", "limit": float64(10)},
		"query":   "picoclaw",
	}

	if got, want := hashToolCall("search", first), hashToolCall("search", second); got != want {
		t.Fatalf("equivalent tool calls hashed differently: %x != %x", got, want)
	}
}

func TestHashToolCallPreservesMeaningfulArgumentDifferences(t *testing.T) {
	pageOne := hashToolCall("search", map[string]any{"query": "picoclaw", "page": 1})
	pageTwo := hashToolCall("search", map[string]any{"query": "picoclaw", "page": 2})
	if pageOne == pageTwo {
		t.Fatal("different pagination calls must not be treated as identical")
	}
}

func TestTurnStateRecordToolCallThresholds(t *testing.T) {
	ts := &turnState{loopDetectionConfig: config.LoopDetectionConfig{
		Enabled:           true,
		RepeatThreshold:   3,
		CriticalThreshold: 5,
		WindowSize:        5,
	}}
	args := map[string]any{"query": "same"}

	want := []loopStatus{
		loopStatusNone,
		loopStatusNone,
		loopStatusWarning,
		loopStatusNone,
		loopStatusCritical,
	}
	for i, expected := range want {
		status, count := ts.recordToolCall("search", args, "")
		if status != expected {
			t.Fatalf("call %d: status = %v, want %v (count %d)", i+1, status, expected, count)
		}
	}
	if len(ts.loopDetectionHistory) != 5 {
		t.Fatalf("history length = %d, want 5", len(ts.loopDetectionHistory))
	}

	status, count := ts.recordToolCall("search", map[string]any{"query": "different"}, "")
	if status != loopStatusNone || count != 1 {
		t.Fatalf(
			"different call did not reset consecutive count: status=%v count=%d",
			status,
			count,
		)
	}
	if len(ts.loopDetectionHistory) != 5 {
		t.Fatalf("bounded history length = %d, want 5", len(ts.loopDetectionHistory))
	}
}

func TestTurnStateRecordToolCallCountsRepeatsInWindow(t *testing.T) {
	ts := &turnState{loopDetectionConfig: config.LoopDetectionConfig{
		Enabled: true, RepeatThreshold: 3, CriticalThreshold: 5, WindowSize: 10,
	}}
	args := map[string]any{"query": "same"}
	other := map[string]any{"query": "other"}

	// Interleave two calls: each one accumulates independently in the window.
	wantA := []loopStatus{
		loopStatusNone,
		loopStatusNone,
		loopStatusWarning,
		loopStatusNone,
		loopStatusCritical,
	}
	for i, expected := range wantA {
		if i > 0 {
			ts.recordToolCall("read_file", other, "")
		}
		status, count := ts.recordToolCall("search", args, "")
		if status != expected || count != i+1 {
			t.Fatalf(
				"search repeat %d: status=%v count=%d, want %v/%d",
				i+1,
				status,
				count,
				expected,
				i+1,
			)
		}
	}
}

func TestTurnStateRecordToolCallDetectsPeriodicCycles(t *testing.T) {
	for _, period := range []int{2, 3, 4} {
		t.Run(fmt.Sprintf("period-%d", period), func(t *testing.T) {
			ts := &turnState{loopDetectionConfig: config.LoopDetectionConfig{
				Enabled: true, RepeatThreshold: 3, CriticalThreshold: 6, WindowSize: 20,
			}}
			call := func(i int) (loopStatus, int) {
				step := i % period
				return ts.recordToolCall(
					fmt.Sprintf("tool_%d", step),
					map[string]any{"step": float64(step)},
					fmt.Sprintf("result-%d", step),
				)
			}

			for i := 0; i < 2*period; i++ {
				status, count := call(i)
				if i < 2*period-1 && status != loopStatusNone {
					t.Fatalf("call %d: status=%v, want none", i+1, status)
				}
				if i == 2*period-1 && (status != loopStatusWarning || count != 2) {
					t.Fatalf("cycle warning: status=%v count=%d, want warning/2", status, count)
				}
			}

			var status loopStatus
			var count int
			for i := 2 * period; i < 6*period; i++ {
				status, count = call(i)
			}
			if status != loopStatusCritical || count != 6 {
				t.Fatalf("cycle critical: status=%v count=%d, want critical/6", status, count)
			}
		})
	}
}

func TestTurnStateRecordToolCallIgnoresCyclesWithProgress(t *testing.T) {
	ts := &turnState{loopDetectionConfig: config.LoopDetectionConfig{
		Enabled: true, RepeatThreshold: 3, CriticalThreshold: 6, WindowSize: 20,
	}}
	for i := 0; i < 24; i++ {
		step := i % 2
		status, count := ts.recordToolCall(
			fmt.Sprintf("tool_%d", step),
			map[string]any{"step": float64(step)},
			fmt.Sprintf("version-%d", i),
		)
		if status != loopStatusNone || count != 1 {
			t.Fatalf("call %d: status=%v count=%d, want none/1", i+1, status, count)
		}
	}
}

func TestTurnStateRecordToolCallExpiresRepeatsOutsideWindow(t *testing.T) {
	ts := &turnState{loopDetectionConfig: config.LoopDetectionConfig{
		Enabled: true, RepeatThreshold: 2, CriticalThreshold: 3, WindowSize: 4,
	}}
	args := map[string]any{"query": "same"}

	if status, count := ts.recordToolCall("search", args, ""); status != loopStatusNone || count != 1 {
		t.Fatalf("first call: status=%v count=%d", status, count)
	}
	for _, name := range []string{"read_file", "write_file", "list_dir"} {
		ts.recordToolCall(name, map[string]any{"path": name}, "")
	}
	// The first search has fallen out of the four-call window.
	if status, count := ts.recordToolCall("search", args, ""); status != loopStatusNone || count != 1 {
		t.Fatalf("repeat after window expired: status=%v count=%d", status, count)
	}
	if status, count := ts.recordToolCall("search", args, ""); status != loopStatusWarning || count != 2 {
		t.Fatalf("repeat within window: status=%v count=%d", status, count)
	}
}

func TestTurnStateRecordToolCallSkipsSpawnStatus(t *testing.T) {
	ts := &turnState{loopDetectionConfig: config.LoopDetectionConfig{
		Enabled: true, RepeatThreshold: 3, CriticalThreshold: 6, WindowSize: 20,
	}}
	args := map[string]any{"query": "same"}
	for i := 0; i < 2; i++ {
		ts.recordToolCall("search", args, "")
	}
	for i := 0; i < 8; i++ {
		status, count := ts.recordToolCall("spawn_status", map[string]any{"task_id": "subagent-1"}, "")
		if status != loopStatusNone || count != 0 {
			t.Fatalf("poll %d: status=%v count=%d", i+1, status, count)
		}
	}
	if status, count := ts.recordToolCall("search", args, ""); status != loopStatusNone || count != 1 {
		t.Fatalf("polling did not break the earlier streak: status=%v count=%d", status, count)
	}
}

type repeatedToolProvider struct {
	mu              sync.Mutex
	callCount       int
	stopOnWarning   bool
	warningObserved bool
}

func (p *repeatedToolProvider) Chat(
	_ context.Context,
	messages []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.callCount++
	for _, msg := range messages {
		if msg.Role == "system" && strings.Contains(msg.Content, "[Loop Warning]") {
			p.warningObserved = true
		}
	}
	if p.stopOnWarning && p.warningObserved {
		return &providers.LLMResponse{Content: "recovered", FinishReason: "stop"}, nil
	}
	return &providers.LLMResponse{
		ToolCalls: []providers.ToolCall{{
			ID:        fmt.Sprintf("call_%d", p.callCount),
			Name:      "missing_test_tool",
			Arguments: map[string]any{"query": "same"},
		}},
		FinishReason: "tool_calls",
	}, nil
}

func (p *repeatedToolProvider) GetDefaultModel() string { return "repeated-tool-model" }

type warningRetryProvider struct {
	callCount              int
	warningBeforeRetrySeen bool
	warningOnRetrySeen     bool
}

func (p *warningRetryProvider) Chat(
	_ context.Context,
	messages []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.callCount++
	warning := false
	for _, msg := range messages {
		if msg.Role == "system" && strings.Contains(msg.Content, "[Loop Warning]") {
			warning = true
		}
	}
	if p.callCount <= 3 {
		return &providers.LLMResponse{
			ToolCalls: []providers.ToolCall{{
				ID:        fmt.Sprintf("call_%d", p.callCount),
				Name:      "missing_test_tool",
				Arguments: map[string]any{"query": "same"},
			}},
			FinishReason: "tool_calls",
		}, nil
	}
	if p.callCount == 4 {
		p.warningBeforeRetrySeen = warning
		return nil, fmt.Errorf("context_length_exceeded")
	}
	p.warningOnRetrySeen = warning
	return &providers.LLMResponse{Content: "recovered", FinishReason: "stop"}, nil
}

func (p *warningRetryProvider) GetDefaultModel() string { return "warning-retry-model" }

func TestRunTurnLoopDetectionWarningGuidesNextCall(t *testing.T) {
	provider := &repeatedToolProvider{stopOnWarning: true}
	al, agent, cleanup := newTurnCoordTestLoop(t, provider)
	defer cleanup()
	agent.LoopDetection = config.LoopDetectionConfig{
		Enabled:           true,
		RepeatThreshold:   3,
		CriticalThreshold: 6,
		WindowSize:        20,
	}

	ts := newTurnState(agent, makeTestProcessOpts("test-loop-warning"), turnEventScope{
		turnID:  "turn-loop-warning",
		context: newTurnContext(nil, nil, nil),
	})
	result, err := al.runTurn(context.Background(), ts, NewPipeline(al))
	if err != nil {
		t.Fatalf("runTurn failed: %v", err)
	}
	if result.finalContent != "recovered" {
		t.Fatalf("final content = %q, want recovered", result.finalContent)
	}
	if !provider.warningObserved {
		t.Fatal("provider did not receive the loop warning")
	}
	if provider.callCount != 4 {
		t.Fatalf("provider calls = %d, want 4", provider.callCount)
	}

	warningHistory, err := agent.Sessions.GetHistory(context.Background(), ts.sessionKey)
	if err != nil {
		t.Fatalf("GetHistory: %v", err)
	}
	for _, msg := range warningHistory {
		if strings.Contains(msg.Content, "[Loop Warning]") {
			t.Fatal("loop warning must not persist in session history")
		}
	}
}

func TestRunTurnLoopDetectionWarningSurvivesContextRetry(t *testing.T) {
	provider := &warningRetryProvider{}
	al, agent, cleanup := newTurnCoordTestLoop(t, provider)
	defer cleanup()
	agent.LoopDetection = config.LoopDetectionConfig{
		Enabled: true, RepeatThreshold: 3, CriticalThreshold: 6, WindowSize: 20,
	}

	ts := newTurnState(
		agent,
		makeTestProcessOpts("test-loop-warning-context-retry"),
		turnEventScope{
			turnID: "turn-loop-warning-context-retry", context: newTurnContext(nil, nil, nil),
		},
	)
	result, err := al.runTurn(context.Background(), ts, NewPipeline(al))
	if err != nil {
		t.Fatalf("runTurn failed: %v", err)
	}
	if result.finalContent != "recovered" || provider.callCount != 5 {
		t.Fatalf("result=%q provider calls=%d", result.finalContent, provider.callCount)
	}
	if !provider.warningBeforeRetrySeen || !provider.warningOnRetrySeen {
		t.Fatalf(
			"warning before retry=%t, after retry=%t",
			provider.warningBeforeRetrySeen,
			provider.warningOnRetrySeen,
		)
	}
	retryHistory, err := agent.Sessions.GetHistory(context.Background(), ts.sessionKey)
	if err != nil {
		t.Fatalf("GetHistory: %v", err)
	}
	for _, msg := range retryHistory {
		if strings.Contains(msg.Content, "[Loop Warning]") {
			t.Fatal("loop warning must not persist in session history")
		}
	}
}

func TestRunTurnLoopDetectionCriticalStopsCleanly(t *testing.T) {
	provider := &repeatedToolProvider{}
	al, agent, cleanup := newTurnCoordTestLoop(t, provider)
	defer cleanup()
	agent.LoopDetection = config.LoopDetectionConfig{
		Enabled:           true,
		RepeatThreshold:   2,
		CriticalThreshold: 3,
		WindowSize:        5,
	}

	ts := newTurnState(agent, makeTestProcessOpts("test-loop-critical"), turnEventScope{
		turnID:  "turn-loop-critical",
		context: newTurnContext(nil, nil, nil),
	})
	result, err := al.runTurn(context.Background(), ts, NewPipeline(al))
	if err != nil {
		t.Fatalf("runTurn failed: %v", err)
	}
	if result.status != TurnEndStatusCompleted {
		t.Fatalf("status = %v, want completed", result.status)
	}
	if result.finalContent != loopDetectionResponse {
		t.Fatalf("final content = %q, want %q", result.finalContent, loopDetectionResponse)
	}
	if provider.callCount != 3 {
		t.Fatalf("provider calls = %d, want 3", provider.callCount)
	}

	criticalHistory, err := agent.Sessions.GetHistory(context.Background(), ts.sessionKey)
	if err != nil {
		t.Fatalf("GetHistory: %v", err)
	}
	if len(criticalHistory) == 0 || criticalHistory[len(criticalHistory)-1].Content != loopDetectionResponse {
		t.Fatal("critical stop response was not persisted")
	}
}

func TestTurnStateRecordToolFailureThresholds(t *testing.T) {
	ts := &turnState{loopDetectionConfig: config.LoopDetectionConfig{
		Enabled: true, FailureRepeatThreshold: 3, FailureCriticalThreshold: 5,
	}}
	want := []loopStatus{
		loopStatusNone, loopStatusNone, loopStatusWarning, loopStatusNone, loopStatusCritical,
	}
	for i, expected := range want {
		if status, count := ts.recordToolFailure("read_file", true); status != expected {
			t.Fatalf("failure %d: status = %v, want %v (count %d)", i+1, status, expected, count)
		}
	}

	// A success restarts the run, and so does a failure of another tool.
	ts.recordToolFailure("read_file", false)
	if _, count := ts.recordToolFailure("read_file", true); count != 1 {
		t.Fatalf("success did not restart the failure run: count=%d", count)
	}
	if _, count := ts.recordToolFailure("exec", true); count != 1 {
		t.Fatalf("other tool did not restart the failure run: count=%d", count)
	}

	off := &turnState{}
	if status, _ := off.recordToolFailure("exec", true); status != loopStatusNone {
		t.Fatalf("disabled detection reported %v", status)
	}
}

func TestTurnStateRecordToolDenialStopsOnSecondDenial(t *testing.T) {
	ts := &turnState{loopDetectionConfig: config.LoopDetectionConfig{Enabled: true}}

	if status, count := ts.recordToolDenial("exec"); status != loopStatusNone || count != 1 {
		t.Fatalf("first denial: status=%v count=%d, want none/1", status, count)
	}
	// Counting is per tool: denying another one does not advance this streak.
	if status, count := ts.recordToolDenial("read_file"); status != loopStatusNone || count != 1 {
		t.Fatalf("other tool denial: status=%v count=%d, want none/1", status, count)
	}
	if status, count := ts.recordToolDenial("exec"); status != loopStatusCritical || count != 2 {
		t.Fatalf("second denial: status=%v count=%d, want critical/2", status, count)
	}
}

func TestTurnStateRecordToolDenialResetsAfterSameToolSucceeds(t *testing.T) {
	ts := &turnState{loopDetectionConfig: config.LoopDetectionConfig{Enabled: true}}

	ts.recordToolDenial("exec")
	ts.clearToolDenial("exec")
	if status, count := ts.recordToolDenial("exec"); status != loopStatusNone || count != 1 {
		t.Fatalf("denial after success: status=%v count=%d, want none/1", status, count)
	}

	off := &turnState{}
	if status, count := off.recordToolDenial("exec"); status != loopStatusNone || count != 0 {
		t.Fatalf("disabled detection reported %v/%d", status, count)
	}
}

type failingToolProvider struct{ callCount int }

func (p *failingToolProvider) Chat(
	_ context.Context,
	_ []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.callCount++
	return &providers.LLMResponse{
		ToolCalls: []providers.ToolCall{{
			ID:   fmt.Sprintf("call_%d", p.callCount),
			Name: "missing_test_tool",
			// Never the same call twice: only the failure run can stop this.
			Arguments: map[string]any{"query": fmt.Sprintf("try-%d", p.callCount)},
		}},
		FinishReason: "tool_calls",
	}, nil
}

func (p *failingToolProvider) GetDefaultModel() string { return "failing-tool-model" }

func TestRunTurnLoopDetectionStopsRepeatedToolFailures(t *testing.T) {
	provider := &failingToolProvider{}
	al, agent, cleanup := newTurnCoordTestLoop(t, provider)
	defer cleanup()
	agent.LoopDetection = config.LoopDetectionConfig{
		Enabled: true, RepeatThreshold: 3, CriticalThreshold: 6, WindowSize: 20,
		FailureRepeatThreshold: 2, FailureCriticalThreshold: 4,
	}

	ts := newTurnState(agent, makeTestProcessOpts("test-loop-failure"), turnEventScope{
		turnID: "turn-loop-failure", context: newTurnContext(nil, nil, nil),
	})
	result, err := al.runTurn(context.Background(), ts, NewPipeline(al))
	if err != nil {
		t.Fatalf("runTurn failed: %v", err)
	}
	if result.finalContent != loopFailureResponse {
		t.Fatalf("final content = %q, want %q", result.finalContent, loopFailureResponse)
	}
	if provider.callCount != 4 {
		t.Fatalf("provider calls = %d, want 4", provider.callCount)
	}
}

func TestLoopCapRefusal(t *testing.T) {
	ts := &turnState{loopDetectionConfig: config.LoopDetectionConfig{
		Enabled: true, MaxWebSearches: 2, MaxSubagents: 1,
	}}
	for i := 0; i < 2; i++ {
		if got := ts.loopCapRefusal("web_search"); got != "" {
			t.Fatalf("web_search %d refused: %s", i+1, got)
		}
	}
	if got := ts.loopCapRefusal("web_search"); !strings.Contains(got, "Blocked web_search") {
		t.Fatalf("third web_search not refused: %q", got)
	}
	// spawn has its own cap; other tools are never capped.
	if got := ts.loopCapRefusal("spawn"); got != "" {
		t.Fatalf("first spawn refused: %s", got)
	}
	if got := ts.loopCapRefusal("spawn"); got == "" {
		t.Fatal("spawn past the cap was not refused")
	}
	if got := ts.loopCapRefusal("subagent"); got != "" {
		t.Fatalf("removed subagent alias should not be capped: %s", got)
	}
	if got := ts.loopCapRefusal("read_file"); got != "" {
		t.Fatalf("uncapped tool refused: %s", got)
	}

	// 0 disables a cap; disabled detection and nil state never refuse.
	free := &turnState{loopDetectionConfig: config.LoopDetectionConfig{Enabled: true}}
	for i := 0; i < 100; i++ {
		if got := free.loopCapRefusal("web_search"); got != "" {
			t.Fatalf("cap 0 refused: %s", got)
		}
	}
	off := &turnState{loopDetectionConfig: config.LoopDetectionConfig{MaxWebSearches: 1}}
	off.loopCapRefusal("web_search")
	if got := off.loopCapRefusal("web_search"); got != "" {
		t.Fatalf("disabled detection refused: %s", got)
	}
	var nilState *turnState
	if got := nilState.loopCapRefusal("web_search"); got != "" {
		t.Fatalf("nil state refused: %s", got)
	}
}

type searchCapProvider struct {
	callCount int
	refused   bool
}

func (p *searchCapProvider) Chat(
	_ context.Context,
	messages []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.callCount++
	for _, msg := range messages {
		if msg.Role == "tool" && strings.Contains(msg.Content, "Blocked web_search") {
			p.refused = true
		}
	}
	if p.refused {
		return &providers.LLMResponse{Content: "answered", FinishReason: "stop"}, nil
	}
	return &providers.LLMResponse{
		ToolCalls: []providers.ToolCall{{
			ID:        fmt.Sprintf("call_%d", p.callCount),
			Name:      "web_search",
			Arguments: map[string]any{"query": fmt.Sprintf("q-%d", p.callCount)},
		}},
		FinishReason: "tool_calls",
	}, nil
}

func (p *searchCapProvider) GetDefaultModel() string { return "search-cap-model" }

func TestRunTurnRefusesWebSearchPastCap(t *testing.T) {
	provider := &searchCapProvider{}
	al, agent, cleanup := newTurnCoordTestLoop(t, provider)
	defer cleanup()
	agent.LoopDetection = config.LoopDetectionConfig{Enabled: true, MaxWebSearches: 2}

	ts := newTurnState(agent, makeTestProcessOpts("test-loop-cap"), turnEventScope{
		turnID: "turn-loop-cap", context: newTurnContext(nil, nil, nil),
	})
	result, err := al.runTurn(context.Background(), ts, NewPipeline(al))
	if err != nil {
		t.Fatalf("runTurn failed: %v", err)
	}
	if result.finalContent != "answered" {
		t.Fatalf("final content = %q, want answered", result.finalContent)
	}
	// Two searches run, the third is refused, the fourth call answers.
	if provider.callCount != 4 {
		t.Fatalf("provider calls = %d, want 4", provider.callCount)
	}
}

func TestTurnStateRecordToolCallComparesResults(t *testing.T) {
	ts := &turnState{loopDetectionConfig: config.LoopDetectionConfig{
		Enabled: true, RepeatThreshold: 3, CriticalThreshold: 6, WindowSize: 20,
	}}
	args := map[string]any{"path": "main.go"}

	// Same call, new result each time (a file re-read after edits): progress.
	for i := 0; i < 8; i++ {
		status, count := ts.recordToolCall("read_file", args, fmt.Sprintf("version %d", i))
		if status != loopStatusNone || count != 1 {
			t.Fatalf("read %d: status=%v count=%d", i+1, status, count)
		}
	}

	// Same call, same result: a loop.
	var status loopStatus
	for i := 0; i < 3; i++ {
		status, _ = ts.recordToolCall("read_file", args, "unchanged")
	}
	if status != loopStatusWarning {
		t.Fatalf("status = %v, want warning once the result repeats", status)
	}
}

func TestTurnStateRecordToolCallExemptsPollers(t *testing.T) {
	ts := &turnState{loopDetectionConfig: config.LoopDetectionConfig{
		Enabled: true, RepeatThreshold: 3, CriticalThreshold: 6, WindowSize: 20,
		ExemptTools: []string{"wait_job"},
	}}
	for _, name := range []string{"spawn_status", "a2a_poll", "wait_job"} {
		for i := 0; i < 8; i++ {
			if status, count := ts.recordToolCall(
				name,
				map[string]any{"id": "1"},
				"running",
			); status != loopStatusNone ||
				count != 0 {
				t.Fatalf("%s poll %d: status=%v count=%d", name, i+1, status, count)
			}
		}
	}
}

func TestTurnStateRecordToolCallExemptsVariableResultPollers(t *testing.T) {
	ts := &turnState{loopDetectionConfig: config.LoopDetectionConfig{
		Enabled: true, RepeatThreshold: 2, CriticalThreshold: 3, WindowSize: 20,
		ExemptTools: []string{"wait_job"},
	}}
	for _, name := range []string{"spawn_status", "a2a_poll", "wait_job"} {
		for i := 0; i < 8; i++ {
			result := "running"
			if i%2 == 0 {
				result = "queued"
			}
			if status, count := ts.recordToolCall(
				name,
				map[string]any{"id": "1"},
				result,
			); status != loopStatusNone ||
				count != 0 {
				t.Fatalf("%s variable poll %d: status=%v count=%d", name, i+1, status, count)
			}
		}
	}
}
