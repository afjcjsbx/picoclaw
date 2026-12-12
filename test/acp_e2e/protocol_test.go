//go:build acp

package acpe2e

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestInitializeCapabilities(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})

	resp := client.request("initialize", map[string]any{"protocolVersion": 1})
	assertNoError(t, resp)

	var result struct {
		ProtocolVersion int `json:"protocolVersion"`
		AgentInfo       struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"agentInfo"`
		AuthMethods       []any `json:"authMethods"`
		AgentCapabilities struct {
			LoadSession        bool `json:"loadSession"`
			PromptCapabilities struct {
				Image           bool `json:"image"`
				Audio           bool `json:"audio"`
				EmbeddedContext bool `json:"embeddedContext"`
			} `json:"promptCapabilities"`
			MCPCapabilities struct {
				HTTP bool `json:"http"`
				SSE  bool `json:"sse"`
			} `json:"mcpCapabilities"`
		} `json:"agentCapabilities"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("decode initialize: %v", err)
	}
	if result.ProtocolVersion != 1 {
		t.Errorf("protocolVersion = %d, want 1", result.ProtocolVersion)
	}
	if result.AgentInfo.Name != "picoclaw" {
		t.Errorf("agentInfo.name = %q, want picoclaw", result.AgentInfo.Name)
	}
	if !result.AgentCapabilities.LoadSession {
		t.Error("loadSession = false, want true")
	}
	if !result.AgentCapabilities.PromptCapabilities.EmbeddedContext {
		t.Error("embeddedContext = false, want true")
	}
	if result.AgentCapabilities.PromptCapabilities.Image ||
		result.AgentCapabilities.PromptCapabilities.Audio {
		t.Error("image/audio capabilities must stay false until they are implemented")
	}
	if result.AgentCapabilities.MCPCapabilities.HTTP || result.AgentCapabilities.MCPCapabilities.SSE {
		t.Error("MCP capabilities must not be advertised while session-scoped MCP is ignored")
	}
	if result.AuthMethods == nil {
		t.Error("authMethods must be an empty array, not null")
	}

	// A second initialize must be rejected.
	assertErrorCode(t, client.request("initialize", map[string]any{"protocolVersion": 1}), -32600)

	// stdout must contain a single JSON object per line.
	if bad := client.unparsableLines(); len(bad) > 0 {
		t.Fatalf("non-JSON stdout: %q", bad)
	}
}

func TestInitializeValidation(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})

	assertErrorCode(t, client.request("initialize", map[string]any{}), -32602)
	assertErrorCode(t, client.request("initialize", map[string]any{"protocolVersion": 0}), -32602)
	assertErrorCode(t, client.request("initialize", map[string]any{"protocolVersion": "1"}), -32602)
	// A newer client protocol version is answered with the supported version.
	resp := client.request("initialize", map[string]any{"protocolVersion": 99})
	assertNoError(t, resp)
	var result struct {
		ProtocolVersion int `json:"protocolVersion"`
	}
	_ = json.Unmarshal(resp.Result, &result)
	if result.ProtocolVersion != 1 {
		t.Errorf("protocolVersion = %d, want the supported 1", result.ProtocolVersion)
	}
}

func TestRequestsBeforeInitializeRejected(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})

	assertErrorCode(t, client.request("session/new", map[string]any{"cwd": ws.Dir, "mcpServers": []any{}}), -32000)
	assertErrorCode(t, client.request("session/prompt", map[string]any{
		"sessionId": "x", "prompt": []any{map[string]any{"type": "text", "text": "hi"}},
	}), -32000)
	assertErrorCode(t, client.request("session/load", map[string]any{
		"sessionId": "x", "cwd": ws.Dir, "mcpServers": []any{},
	}), -32000)
}

func TestUnknownMethods(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()

	for _, method := range []string{
		"session/resume", "session/list", "session/delete", "session/close",
		"authenticate", "logout", "fs/read_text_file", "terminal/create",
	} {
		resp := client.request(method, map[string]any{})
		assertErrorCode(t, resp, -32601)
	}

	// Unknown notifications must be ignored without a response or a crash.
	client.notify("unknown/notification", map[string]any{"x": 1})
	time.Sleep(100 * time.Millisecond)
	// The process must still answer a real request.
	client.newSession()
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}

func TestJSONRPCFraming(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})

	t.Run("blank lines and garbage", func(t *testing.T) {
		client.writeRaw("\n\n")
		client.writeRaw("this is not json\n")
		resp := client.waitResponse("null", 5*time.Second)
		if resp.Error == nil || resp.Error.Code != -32700 {
			t.Fatalf("parse error response = %s", mustJSON(t, resp))
		}
	})

	t.Run("invalid jsonrpc version", func(t *testing.T) {
		client.writeRaw(`{"jsonrpc":"1.0","id":101,"method":"initialize","params":{"protocolVersion":1}}` + "\n")
		resp := client.waitResponse("101", 5*time.Second)
		if resp.Error == nil || resp.Error.Code != -32600 {
			t.Fatalf("invalid version response = %s", mustJSON(t, resp))
		}
	})

	t.Run("batch rejected", func(t *testing.T) {
		client.writeRaw(`[{"jsonrpc":"2.0","id":102,"method":"initialize","params":{"protocolVersion":1}}]` + "\n")
		resp := client.waitResponse("null", 5*time.Second)
		if resp.Error == nil || resp.Error.Code != -32600 {
			t.Fatalf("batch response = %s", mustJSON(t, resp))
		}
	})

	t.Run("string id echoed", func(t *testing.T) {
		client.writeRaw(`{"jsonrpc":"2.0","id":"abc","method":"initialize","params":{"protocolVersion":1}}` + "\n")
		resp := client.waitResponse(`"abc"`, 5*time.Second)
		if resp.Error != nil {
			t.Fatalf("string id request failed: %v", resp.Error)
		}
	})

	t.Run("response without result or error rejected", func(t *testing.T) {
		client.writeRaw(`{"jsonrpc":"2.0","id":103}` + "\n")
		resp := client.waitResponse("103", 5*time.Second)
		if resp.Error == nil || resp.Error.Code != -32600 {
			t.Fatalf("id-only response = %s", mustJSON(t, resp))
		}
	})

	t.Run("fractional id rejected", func(t *testing.T) {
		client.writeRaw(`{"jsonrpc":"2.0","id":1.5,"method":"initialize","params":{"protocolVersion":1}}` + "\n")
		resp := client.waitResponse("1.5", 5*time.Second)
		if resp.Error == nil || resp.Error.Code != -32600 {
			t.Fatalf("fractional id response = %s", mustJSON(t, resp))
		}
	})

	t.Run("CRLF accepted", func(t *testing.T) {
		client.writeRaw(`{"jsonrpc":"2.0","id":104,"method":"initialize","params":{"protocolVersion":1}}` + "\r\n")
		resp := client.waitResponse("104", 5*time.Second)
		if resp.Error != nil && resp.Error.Code != -32600 {
			// -32600 is expected when an earlier subtest already initialized
			// the connection; anything else means framing failed.
			t.Fatalf("unexpected CRLF response = %s", mustJSON(t, resp))
		}
	})

	if bad := client.unparsableLines(); len(bad) > 0 {
		t.Fatalf("non-JSON stdout: %q", bad)
	}
}

func TestStdoutIsProtocolOnly(t *testing.T) {
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		return llmReply{Content: "clean stdout", Finish: "stop"}
	})
	ws := newWorkspace(t, []modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}}, agentOptions{
		LogLevel: "debug",
	})
	client := startAgent(t, ws, agentOptions{LogLevel: "debug"})
	client.initialize()
	sessionID := client.newSession()
	assertNoError(t, client.prompt(sessionID, "hello"))

	lines := client.stdoutLines()
	if len(lines) == 0 {
		t.Fatal("no stdout lines")
	}
	for _, line := range lines {
		var value map[string]any
		if err := json.Unmarshal([]byte(line), &value); err != nil {
			t.Fatalf("stdout line is not JSON: %q (%v)", line, err)
		}
		if _, ok := value["jsonrpc"]; !ok {
			t.Fatalf("stdout line is JSON but not JSON-RPC: %q", line)
		}
	}
	stderr := client.stderrSnapshot()
	if !strings.Contains(stderr, "DBG") && !strings.Contains(stderr, "INF") {
		t.Fatalf("expected diagnostics on stderr, got %q", stderr)
	}
}
