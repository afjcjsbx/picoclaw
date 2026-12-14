//go:build acp

package acpe2e

import (
	"strings"
	"testing"
	"time"
)

func newStreamingWorkspace(t *testing.T, respond func(llmRequest) llmReply) (*workspace, *fakeLLM) {
	t.Helper()
	llm := newFakeLLM(t, respond)
	ws := newWorkspace(t, []modelSpec{{
		Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase(), Streaming: true,
	}}, agentOptions{})
	return ws, llm
}

func TestStreamingEmitsAppendedChunks(t *testing.T) {
	ws, _ := newStreamingWorkspace(t, func(req llmRequest) llmReply {
		return llmReply{Content: "streamed answer", Finish: "stop"}
	})
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	assertNoError(t, client.prompt(sessionID, "stream please"))

	chunks := client.updatesOfKind(sessionID, "agent_message_chunk")
	if len(chunks) < 2 {
		t.Fatalf("streaming produced %d chunks, want at least 2: %s", len(chunks), mustJSON(t, chunks))
	}
	var text strings.Builder
	for _, chunk := range chunks {
		text.WriteString(updateText(chunk))
	}
	if text.String() != "streamed answer" {
		t.Fatalf("streamed text = %q, want exactly %q", text.String(), "streamed answer")
	}
}

func TestStreamingReasoning(t *testing.T) {
	ws, _ := newStreamingWorkspace(t, func(req llmRequest) llmReply {
		return llmReply{Content: "answer", Reasoning: "thinking hard", Finish: "stop"}
	})
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	assertNoError(t, client.prompt(sessionID, "think out loud"))
	thoughts := client.updatesOfKind(sessionID, "agent_thought_chunk")
	if len(thoughts) == 0 {
		t.Fatal("no agent_thought_chunk while streaming")
	}
	var thought strings.Builder
	for _, update := range thoughts {
		thought.WriteString(updateText(update))
	}
	if !strings.Contains(thought.String(), "thinking hard") {
		t.Fatalf("thought = %q", thought.String())
	}
	// Reasoning must not leak into the visible answer.
	var answer strings.Builder
	for _, chunk := range client.updatesOfKind(sessionID, "agent_message_chunk") {
		answer.WriteString(updateText(chunk))
	}
	if strings.Contains(answer.String(), "thinking hard") {
		t.Fatalf("reasoning leaked into the answer: %q", answer.String())
	}
}

// TestToolTurnInterimTextIsDelivered pins that assistant text that accompanies a
// tool call reaches the ACP client without streaming. Pico suppresses it because
// its tool card repeats the explanation, but ACP tool calls have no such text.
func TestToolTurnInterimTextIsDelivered(t *testing.T) {
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		if req.toolRepliesSeen() {
			return llmReply{Content: "final answer", Finish: "stop"}
		}
		return llmReply{
			Content:   "let me read that file",
			Finish:    "tool_calls",
			ToolCalls: []toolCall{{ID: "call-read", Name: "read_file", Arguments: map[string]any{"path": "note.txt"}}},
		}
	})
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	writeFile(t, ws.Dir+"/note.txt", "content\n")
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	assertNoError(t, client.prompt(sessionID, "read then answer"))
	time.Sleep(300 * time.Millisecond)

	var text strings.Builder
	for _, chunk := range client.updatesOfKind(sessionID, "agent_message_chunk") {
		text.WriteString(updateText(chunk))
	}
	got := text.String()
	if strings.Count(got, "final answer") != 1 {
		t.Fatalf("final answer appeared %d times in the text: %q",
			strings.Count(got, "final answer"), got)
	}
	if strings.Count(got, "let me read that file") != 1 {
		t.Fatalf("interim text appeared %d times: %q", strings.Count(got, "let me read that file"), got)
	}
}

// TestStreamingToolTurnEmitsTextOnce covers the same turn with token streaming:
// the streamer emits the interim text and the final answer once, and OnFinal
// must not repeat the final content.
func TestStreamingToolTurnEmitsTextOnce(t *testing.T) {
	ws, _ := newStreamingWorkspace(t, func(req llmRequest) llmReply {
		if req.toolRepliesSeen() {
			return llmReply{Content: "final answer", Finish: "stop"}
		}
		return llmReply{
			Content:   "let me read that file",
			Finish:    "tool_calls",
			ToolCalls: []toolCall{{ID: "call-read", Name: "read_file", Arguments: map[string]any{"path": "note.txt"}}},
		}
	})
	writeFile(t, ws.Dir+"/note.txt", "content\n")
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	assertNoError(t, client.prompt(sessionID, "read then answer"))
	time.Sleep(300 * time.Millisecond)

	var text strings.Builder
	for _, chunk := range client.updatesOfKind(sessionID, "agent_message_chunk") {
		text.WriteString(updateText(chunk))
	}
	got := text.String()
	if strings.Count(got, "final answer") != 1 {
		t.Fatalf("final answer appeared %d times in the streamed text: %q",
			strings.Count(got, "final answer"), got)
	}
	if strings.Count(got, "let me read that file") != 1 {
		t.Fatalf("interim text appeared %d times: %q", strings.Count(got, "let me read that file"), got)
	}
}
