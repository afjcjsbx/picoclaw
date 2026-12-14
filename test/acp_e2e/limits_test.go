//go:build acp

package acpe2e

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestOversizedMessageDoesNotKillTheProcess pins the robustness expectation for
// a single oversized line: reject it and keep serving the connection. The
// current implementation exits the whole process, which drops every live
// session.
func TestOversizedMessageDoesNotKillTheProcess(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	// 1.2 MiB payload against the default 1 MiB limit.
	padding := strings.Repeat("x", 1200*1024)
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 500, "method": "session/prompt",
		"params": map[string]any{
			"sessionId": sessionID,
			"prompt":    []any{map[string]any{"type": "text", "text": padding}},
		},
	})
	client.writeRaw(string(payload) + "\n")
	time.Sleep(1500 * time.Millisecond)

	if _, err := client.tryRequestTimeout("setup", map[string]any{}, 3*time.Second); err != nil {
		t.Fatalf("oversized message killed the ACP process instead of being rejected: %v\nstderr:\n%s",
			err, tailOf(client.stderrSnapshot(), 20))
	}
}

func TestMessageUnderLimitIsAccepted(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{MaxMessageBytes: 4096})
	client.initialize()
	sessionID := client.newSession()

	text := strings.Repeat("a", 2000)
	assertNoError(t, client.prompt(sessionID, text))
}

func TestCustomMessageLimitRejectsOversize(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{MaxMessageBytes: 1024})
	client.initialize()
	sessionID := client.newSession()

	text := strings.Repeat("b", 5000)
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 501, "method": "session/prompt",
		"params": map[string]any{
			"sessionId": sessionID,
			"prompt":    []any{map[string]any{"type": "text", "text": text}},
		},
	})
	client.writeRaw(string(payload) + "\n")
	time.Sleep(1000 * time.Millisecond)

	if _, err := client.tryRequestTimeout("setup", map[string]any{}, 3*time.Second); err != nil {
		t.Fatalf("a line above --max-message-bytes killed the process: %v\nstderr:\n%s",
			err, tailOf(client.stderrSnapshot(), 20))
	}
}

func tailOf(text string, lines int) string {
	parts := strings.Split(text, "\n")
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	return strings.Join(parts, "\n")
}
