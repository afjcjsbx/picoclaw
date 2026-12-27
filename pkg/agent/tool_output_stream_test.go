// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestToolOutputStreamRelayPublishesChangedSnapshots(t *testing.T) {
	var mu sync.Mutex
	current := "first line"
	updates := make(chan string, 8)

	relay := newToolOutputStreamRelay(
		func(text string) { updates <- text },
		5*time.Millisecond,
	)
	t.Cleanup(relay.close)
	relay.attach(func() string {
		mu.Lock()
		defer mu.Unlock()
		return current
	})

	select {
	case got := <-updates:
		if got != "first line" {
			t.Fatalf("first update = %q, want %q", got, "first line")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no first update")
	}

	// An unchanged snapshot must not be published again.
	select {
	case got := <-updates:
		t.Fatalf("unexpected duplicate update %q", got)
	case <-time.After(40 * time.Millisecond):
	}

	mu.Lock()
	current = "second line"
	mu.Unlock()

	select {
	case got := <-updates:
		if got != "second line" {
			t.Fatalf("second update = %q, want %q", got, "second line")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no update after the snapshot changed")
	}
}

func TestLiveToolOutputViewKeepsShortText(t *testing.T) {
	if got := liveToolOutputView("plain output"); got != "plain output" {
		t.Fatalf("liveToolOutputView() = %q", got)
	}
}

func TestLiveToolOutputViewKeepsTail(t *testing.T) {
	text := strings.Repeat("a", maxLiveToolOutputRunes) + "TAIL"
	got := liveToolOutputView(text)

	if !strings.HasPrefix(got, "…\n") {
		t.Fatalf("liveToolOutputView() = %q, want a truncation marker", got)
	}
	body := strings.TrimPrefix(got, "…\n")
	if !strings.HasSuffix(body, "TAIL") {
		t.Fatalf("liveToolOutputView() = %q, want the newest output", got)
	}
	if runes := utf8.RuneCountInString(body); runes > maxLiveToolOutputRunes {
		t.Fatalf("live view keeps %d runes, want at most %d", runes, maxLiveToolOutputRunes)
	}
}

type streamingOutputTestTool struct{}

func (t *streamingOutputTestTool) Name() string { return "streaming_output_test_tool" }

func (t *streamingOutputTestTool) Description() string {
	return "Test tool that streams output before returning"
}

func (t *streamingOutputTestTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

func (t *streamingOutputTestTool) Execute(
	ctx context.Context,
	_ map[string]any,
) *toolshared.ToolResult {
	streamer := toolshared.ToolOutputStreamerFromContext(ctx)
	if streamer == nil {
		return toolshared.ErrorResult("no output streamer in tool context")
	}
	streamer(func() string { return "live tool output" })
	// Longer than the 250 ms relay interval, so at least one snapshot is sent
	// before the final result.
	time.Sleep(600 * time.Millisecond)
	return &toolshared.ToolResult{ForLLM: "final tool output", Silent: true}
}

func TestPicoToolCallStreamsLiveOutput(t *testing.T) {
	cfg := newConfiguredStreamingTestConfig(t, false, false, nil)
	msgBus := bus.NewMessageBus()
	scripted := &feedbackScriptProvider{responses: []*providers.LLMResponse{
		{
			ToolCalls: []providers.ToolCall{{
				ID:   "call-live",
				Type: "function",
				Name: "streaming_output_test_tool",
			}},
		},
		{Content: "done"},
	}}
	al := NewAgentLoop(cfg, msgBus, scripted)
	al.GetRegistry().GetDefaultAgent().Tools.Register(&streamingOutputTestTool{})

	if got := runConfiguredStreamingTurn(t, al, "pico"); got != "done" {
		t.Fatalf("response = %q, want done", got)
	}

	var contents []string
	for {
		select {
		case outbound := <-msgBus.OutboundChan():
			if outbound.Context.Raw[metadataKeyMessageKind] != messageKindToolResult {
				continue
			}
			if got := outbound.Context.Raw[metadataKeyToolCallID]; got != "call-live" {
				t.Fatalf("tool_call_id = %q, want call-live", got)
			}
			contents = append(contents, outbound.Content)
		default:
			if len(contents) < 2 {
				t.Fatalf("tool results = %v, want a live snapshot and the final result", contents)
			}
			if contents[0] != "live tool output" {
				t.Fatalf("first tool result = %q, want the live snapshot", contents[0])
			}
			if last := contents[len(contents)-1]; last != "final tool output" {
				t.Fatalf("last tool result = %q, want the final result", last)
			}
			return
		}
	}
}
