//go:build acp

package acpe2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newBasicWorkspace(t *testing.T) (*fakeLLM, *workspace) {
	t.Helper()
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		return llmReply{Content: "echo: " + req.lastUserText(), Finish: "stop"}
	})
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	return llm, ws
}

func TestSessionNewValidation(t *testing.T) {
	_, ws := newBasicWorkspace(t)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()

	t.Run("cwd mismatch", func(t *testing.T) {
		resp := client.request("session/new", map[string]any{"cwd": os.TempDir(), "mcpServers": []any{}})
		assertErrorCode(t, resp, -32602)
	})

	t.Run("cwd does not exist", func(t *testing.T) {
		resp := client.request(
			"session/new",
			map[string]any{"cwd": filepath.Join(ws.Dir, "missing"), "mcpServers": []any{}},
		)
		assertErrorCode(t, resp, -32602)
	})

	t.Run("additionalDirectories unsupported", func(t *testing.T) {
		resp := client.request("session/new", map[string]any{
			"cwd": ws.Dir, "mcpServers": []any{}, "additionalDirectories": []string{os.TempDir()},
		})
		assertErrorCode(t, resp, -32602)
	})

	t.Run("systemPrompt unsupported", func(t *testing.T) {
		resp := client.request("session/new", map[string]any{
			"cwd": ws.Dir, "mcpServers": []any{},
			"systemPrompt": map[string]any{
				"mode":    "append",
				"content": []any{map[string]any{"type": "text", "text": "x"}},
			},
		})
		assertErrorCode(t, resp, -32602)
	})

	t.Run("session scoped MCP servers accepted and ignored", func(t *testing.T) {
		before := client.notificationCount()
		resp := client.request("session/new", map[string]any{
			"cwd": ws.Dir,
			"mcpServers": []any{map[string]any{
				"type":    "stdio",
				"name":    "client-server",
				"command": "/bin/sh",
				"args":    []string{"-c", "echo hi"},
				"env":     []any{map[string]any{"name": "CLIENT_MCP_TOKEN", "value": "super-secret-mcp-value"}},
			}},
		})
		assertNoError(t, resp)
		session := decodeResult[struct {
			SessionID string `json:"sessionId"`
		}](t, resp)
		if session.SessionID == "" {
			t.Fatal("no sessionId")
		}
		if !strings.Contains(client.stderrSnapshot(), "client-server") {
			t.Error("expected the ignored MCP server name in the warning")
		}
		if strings.Contains(client.stderrSnapshot(), "super-secret-mcp-value") {
			t.Error("MCP env value leaked to stderr")
		}
		if strings.Contains(string(mustJSON(t, client.notificationsSince(before))), "super-secret-mcp-value") {
			t.Error("MCP env value leaked to the client")
		}
	})
}

// TestSessionNewRequiresAbsoluteCWD pins the ACP schema requirement that cwd is
// an absolute path. A relative path that happens to resolve to the workspace
// must still be rejected.
func TestSessionNewRequiresAbsoluteCWD(t *testing.T) {
	_, ws := newBasicWorkspace(t)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()

	resp := client.request("session/new", map[string]any{"cwd": ".", "mcpServers": []any{}})
	if resp.Error == nil {
		t.Fatalf("relative cwd was accepted; ACP requires an absolute path")
	}
}

// TestSessionNewRequiresCWD pins that cwd is a required field.
func TestSessionNewRequiresCWD(t *testing.T) {
	_, ws := newBasicWorkspace(t)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()

	resp := client.request("session/new", map[string]any{"mcpServers": []any{}})
	if resp.Error == nil {
		t.Fatalf("session/new without cwd was accepted; cwd is required")
	}
}

func TestSessionConfigShape(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(t, []modelSpec{
		{Name: "alpha", Model: "openai/alpha", APIBase: llm.apiBase()},
		{Name: "beta", Model: "openai/beta", APIBase: llm.apiBase()},
	}, agentOptions{})
	client := startAgent(t, ws, agentOptions{})
	client.initialize()

	resp := client.request("session/new", map[string]any{"cwd": ws.Dir, "mcpServers": []any{}})
	assertNoError(t, resp)
	result := decodeResult[struct {
		SessionID string `json:"sessionId"`
		Modes     *struct {
			CurrentModeID  string `json:"currentModeId"`
			AvailableModes []struct {
				ID string `json:"id"`
			} `json:"availableModes"`
		} `json:"modes"`
		ConfigOptions []struct {
			ID           string `json:"id"`
			Type         string `json:"type"`
			CurrentValue any    `json:"currentValue"`
			Options      []struct {
				Value string `json:"value"`
			} `json:"options"`
		} `json:"configOptions"`
	}](t, resp)
	if result.Modes == nil || result.Modes.CurrentModeID != "build" {
		t.Fatalf("initial mode = %+v, want build", result.Modes)
	}
	if len(result.Modes.AvailableModes) != 2 {
		t.Fatalf("available modes = %+v", result.Modes.AvailableModes)
	}
	byID := map[string]int{}
	for i, option := range result.ConfigOptions {
		byID[option.ID] = i
	}
	modelIndex, ok := byID["model"]
	if !ok {
		t.Fatal("model config option missing")
	}
	model := result.ConfigOptions[modelIndex]
	if model.CurrentValue != "alpha" {
		t.Errorf("model currentValue = %v, want alpha", model.CurrentValue)
	}
	if len(model.Options) != 2 {
		t.Errorf("model options = %+v, want two aliases", model.Options)
	}
	if _, ok := byID["mode"]; !ok {
		t.Error("mode config option missing")
	}

	// available_commands_update must be announced for a new session.
	client.waitForUpdate(result.SessionID, "available_commands_update", 5*time.Second)
}

func TestSessionLimit(t *testing.T) {
	_, ws := newBasicWorkspace(t)
	client := startAgent(t, ws, agentOptions{MaxSessions: 2})
	client.initialize()

	client.newSession()
	client.newSession()
	resp := client.request("session/new", map[string]any{"cwd": ws.Dir, "mcpServers": []any{}})
	if resp.Error == nil {
		t.Fatal("third session exceeded --max-sessions but was accepted")
	}
	if !strings.Contains(strings.ToLower(resp.Error.Message), "session") {
		t.Fatalf("unexpected limit error: %v", resp.Error)
	}
}

func TestSessionLoadReplaysHistory(t *testing.T) {
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		if strings.Contains(req.lastUserText(), "read the note") {
			return llmReply{Finish: "tool_calls", ToolCalls: []toolCall{{
				ID: "call-read-1", Name: "read_file", Arguments: map[string]any{"path": "note.txt"},
			}}}
		}
		if req.toolRepliesSeen() {
			return llmReply{Content: "note contents received", Finish: "stop"}
		}
		return llmReply{Content: "persisted answer", Finish: "stop"}
	})
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	writeFile(t, filepath.Join(ws.Dir, "note.txt"), "hello diff\n")

	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()
	assertNoError(t, client.prompt(sessionID, "persist this question"))
	client.prompt(sessionID, "read the note")
	time.Sleep(200 * time.Millisecond)
	client.stop()

	// Reconnect with a fresh process; the JSONL history lives in the workspace.
	second := startAgent(t, ws, agentOptions{})
	second.initialize()
	before := second.notificationCount()
	resp := second.request("session/load", map[string]any{
		"sessionId": sessionID, "cwd": ws.Dir, "mcpServers": []any{},
	})
	assertNoError(t, resp)
	if resp.Error != nil {
		t.Fatalf("session/load failed: %v", resp.Error)
	}
	kinds := map[string]int{}
	for _, note := range second.notificationsSince(before) {
		if note.Method != "session/update" {
			continue
		}
		var payload struct {
			Update map[string]any `json:"update"`
		}
		_ = json.Unmarshal(note.Params, &payload)
		if kind, ok := payload.Update["sessionUpdate"].(string); ok {
			kinds[kind]++
		}
	}
	if kinds["user_message_chunk"] < 2 {
		t.Errorf("replayed user messages = %d, want at least 2 (%v)", kinds["user_message_chunk"], kinds)
	}
	if kinds["agent_message_chunk"] < 2 {
		t.Errorf("replayed agent messages = %d, want at least 2 (%v)", kinds["agent_message_chunk"], kinds)
	}
	if kinds["tool_call"] < 1 {
		t.Errorf("replayed tool calls = %d, want at least 1 (%v)", kinds["tool_call"], kinds)
	}
	if kinds["tool_call_update"] < 1 {
		t.Errorf("replayed tool results = %d, want at least 1 (%v)", kinds["tool_call_update"], kinds)
	}

	// Loaded sessions accept new prompts and keep their context.
	assertNoError(t, second.prompt(sessionID, "after restart"))
}

func TestSessionLoadUnknown(t *testing.T) {
	_, ws := newBasicWorkspace(t)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	resp := client.request("session/load", map[string]any{
		"sessionId": "does-not-exist", "cwd": ws.Dir, "mcpServers": []any{},
	})
	assertErrorCode(t, resp, -32002)
}

func TestSessionLoadWhileActiveRejected(t *testing.T) {
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		time.Sleep(3 * time.Second)
		return llmReply{Content: "late", Finish: "stop"}
	})
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	promptCh := client.asyncPrompt(sessionID, "slow")
	time.Sleep(700 * time.Millisecond)

	resp := client.request("session/load", map[string]any{
		"sessionId": sessionID, "cwd": ws.Dir, "mcpServers": []any{},
	})
	if resp.Error == nil {
		t.Fatal("session/load while a turn is active was accepted")
	}

	client.notify("session/cancel", map[string]any{"sessionId": sessionID})
	select {
	case result := <-promptCh:
		if result.Err != nil {
			t.Fatalf("prompt failed: %v", result.Err)
		}
		client.stopReason(t, result.Response)
	case <-time.After(20 * time.Second):
		t.Fatal("prompt did not finish after cancel")
	}
}

// TestSessionLoadAfterNewWithoutPrompt documents that session/new alone does
// not persist anything: after a restart the ID is unknown. This is a real edge
// case for clients that create a session and crash before the first prompt.
func TestSessionLoadAfterNewWithoutPrompt(t *testing.T) {
	_, ws := newBasicWorkspace(t)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()
	client.stop()

	second := startAgent(t, ws, agentOptions{})
	second.initialize()
	resp := second.request("session/load", map[string]any{
		"sessionId": sessionID, "cwd": ws.Dir, "mcpServers": []any{},
	})
	if resp.Error == nil {
		t.Log("session/new now persists an empty session; update the docs")
		return
	}
	if resp.Error.Code != -32002 {
		t.Fatalf("unexpected error for an empty session: %v", resp.Error)
	}
	t.Logf("session created but never prompted is not loadable after restart: %v", resp.Error)
}

// TestSessionLoadDoesNotLeakOtherWorkspaceHistory verifies that a session key
// that exists in another workspace cannot be loaded here.
func TestSessionLoadDoesNotLeakOtherWorkspaceHistory(t *testing.T) {
	llm := newFakeLLM(t, nil)
	other := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	otherClient := startAgent(t, other, agentOptions{})
	otherClient.initialize()
	otherSession := otherClient.newSession()
	assertNoError(t, otherClient.prompt(otherSession, "other workspace"))
	otherClient.stop()

	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	resp := client.request("session/load", map[string]any{
		"sessionId": otherSession, "cwd": ws.Dir, "mcpServers": []any{},
	})
	assertErrorCode(t, resp, -32002)
}

func TestSessionLoadRequiresAbsoluteCWD(t *testing.T) {
	_, ws := newBasicWorkspace(t)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()

	for _, cwd := range []string{"", "."} {
		resp := client.request("session/load", map[string]any{
			"sessionId": "whatever", "cwd": cwd, "mcpServers": []any{},
		})
		assertErrorCode(t, resp, -32602)
	}
}
