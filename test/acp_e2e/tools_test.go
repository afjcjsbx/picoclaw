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

// toolResponder maps a prompt marker to a single deterministic tool call and
// answers the follow-up request with final text.
func toolResponder(call toolCall, final string) func(llmRequest) llmReply {
	return func(req llmRequest) llmReply {
		if req.toolRepliesSeen() {
			return llmReply{Content: final, Finish: "stop"}
		}
		return llmReply{Finish: "tool_calls", ToolCalls: []toolCall{call}}
	}
}

func runToolPrompt(t *testing.T, ws *workspace, prompt string) (*acpClient, string) {
	t.Helper()
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()
	assertNoError(t, client.prompt(sessionID, prompt))
	return client, sessionID
}

func TestToolCallLifecycle(t *testing.T) {
	llm := newFakeLLM(t, toolResponder(toolCall{
		ID: "call-read-1", Name: "read_file", Arguments: map[string]any{"path": "note.txt"},
	}, "file received"))
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	writeFile(t, filepath.Join(ws.Dir, "note.txt"), "ACP file contents\n")

	client, sessionID := runToolPrompt(t, ws, "read the note")
	updates := client.updates(sessionID)

	var created map[string]any
	for _, update := range updates {
		if update["sessionUpdate"] == "tool_call" {
			created = update
			break
		}
	}
	if created == nil {
		t.Fatalf("no tool_call update; updates: %s", mustJSON(t, updates))
	}
	if created["toolCallId"] != "call-read-1" {
		t.Errorf("toolCallId = %v, want call-read-1", created["toolCallId"])
	}
	if created["name"] != "read_file" {
		t.Errorf("name = %v, want read_file", created["name"])
	}
	if created["kind"] != "read" {
		t.Errorf("kind = %v, want read", created["kind"])
	}
	if created["status"] != "pending" {
		t.Errorf("status = %v, want pending", created["status"])
	}
	if title, _ := created["title"].(string); !strings.Contains(title, "note.txt") {
		t.Errorf("title = %q, want the path", title)
	}
	rawInput, _ := created["rawInput"].(map[string]any)
	if rawInput["path"] != "note.txt" {
		t.Errorf("rawInput = %#v", rawInput)
	}

	var completed map[string]any
	for _, update := range updates {
		if update["sessionUpdate"] == "tool_call_update" && update["toolCallId"] == "call-read-1" {
			completed = update
			break
		}
	}
	if completed == nil {
		t.Fatalf("no tool_call_update for the tool call")
	}
	if completed["status"] != "completed" {
		t.Errorf("status = %v, want completed", completed["status"])
	}
	content := mustJSON(t, completed["content"])
	if !strings.Contains(string(content), "ACP file contents") {
		t.Errorf("tool result content missing the file: %s", content)
	}
	if output, _ := completed["rawOutput"].(string); !strings.Contains(output, "ACP file contents") {
		t.Errorf("rawOutput missing the file: %q", output)
	}
}

func TestToolFailureStatus(t *testing.T) {
	llm := newFakeLLM(t, toolResponder(toolCall{
		ID: "call-read-missing", Name: "read_file", Arguments: map[string]any{"path": "missing.txt"},
	}, "done"))
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client, sessionID := runToolPrompt(t, ws, "read the missing file")

	var failed map[string]any
	for _, update := range client.updates(sessionID) {
		if update["sessionUpdate"] == "tool_call_update" && update["status"] == "failed" {
			failed = update
			break
		}
	}
	if failed == nil {
		t.Fatalf("failed tool call was not reported as failed: %s", mustJSON(t, client.updates(sessionID)))
	}
	output, _ := failed["rawOutput"].(string)
	lowered := strings.ToLower(output)
	if !strings.Contains(lowered, "error") && !strings.Contains(lowered, "not found") &&
		!strings.Contains(lowered, "no such file") {
		t.Errorf("failure output does not explain the error: %q", output)
	}
}

type diffCase struct {
	name     string
	initial  string
	call     toolCall
	wantPath string
	wantOld  string
	wantNew  string
}

func TestFileWriteAndEditDiffs(t *testing.T) {
	cases := []diffCase{
		{
			name: "write creates",
			call: toolCall{
				ID:        "call-write",
				Name:      "write_file",
				Arguments: map[string]any{"path": "new.txt", "content": "created\n"},
			},
			wantPath: "new.txt",
			wantOld:  "",
			wantNew:  "created\n",
		},
		{
			name:    "write overwrites",
			initial: "old\n",
			call: toolCall{
				ID:        "call-write",
				Name:      "write_file",
				Arguments: map[string]any{"path": "file.txt", "content": "new\n", "overwrite": true},
			},
			wantPath: "file.txt",
			wantOld:  "old\n",
			wantNew:  "new\n",
		},
		{
			name:    "edit replaces",
			initial: "alpha\nbeta\n",
			call: toolCall{ID: "call-edit", Name: "edit_file", Arguments: map[string]any{
				"path": "file.txt", "old_text": "beta", "new_text": "gamma",
			}},
			wantPath: "file.txt",
			wantOld:  "alpha\nbeta\n",
			wantNew:  "alpha\ngamma\n",
		},
		{
			name:    "append appends",
			initial: "one\n",
			call: toolCall{ID: "call-append", Name: "append_file", Arguments: map[string]any{
				"path": "file.txt", "content": "two\n",
			}},
			wantPath: "file.txt",
			wantOld:  "one\n",
			wantNew:  "one\ntwo\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			llm := newFakeLLM(t, toolResponder(tc.call, "done"))
			ws := newWorkspace(
				t,
				[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
				agentOptions{},
			)
			if tc.initial != "" {
				writeFile(t, filepath.Join(ws.Dir, "file.txt"), tc.initial)
			}
			client, sessionID := runToolPrompt(t, ws, "modify the file")

			diff := waitForDiff(t, client, sessionID)
			if diff["path"] != tc.wantPath {
				t.Errorf("diff path = %v, want %s", diff["path"], tc.wantPath)
			}
			oldText, _ := diff["oldText"].(string)
			if oldText != tc.wantOld {
				t.Errorf("oldText = %q, want %q", oldText, tc.wantOld)
			}
			if diff["newText"] != tc.wantNew {
				t.Errorf("newText = %q, want %q", diff["newText"], tc.wantNew)
			}
		})
	}
}

func TestWriteDiffRedactsSecrets(t *testing.T) {
	llm := newFakeLLM(t, toolResponder(toolCall{
		ID: "call-write", Name: "write_file", Arguments: map[string]any{
			"path": "config.env", "content": "API_KEY=sk-live-abcdef1234567890\n",
		},
	}, "done"))
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client, sessionID := runToolPrompt(t, ws, "write secrets")

	diff := waitForDiff(t, client, sessionID)
	newText, _ := diff["newText"].(string)
	if strings.Contains(newText, "sk-live-abcdef1234567890") {
		t.Fatalf("diff leaked a secret: %q", newText)
	}
}

func TestDiffSkippedForLargeAndBinaryFiles(t *testing.T) {
	large := strings.Repeat("0123456789abcdef", 5000) // 80 KiB, above the 64 KiB snapshot limit
	cases := []struct {
		name    string
		initial string
	}{
		{name: "oversized file", initial: large},
		{name: "binary file", initial: "before\x00binary"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			llm := newFakeLLM(t, toolResponder(toolCall{
				ID: "call-write", Name: "write_file", Arguments: map[string]any{
					"path": "file.bin", "content": "after\n", "overwrite": true,
				},
			}, "done"))
			ws := newWorkspace(
				t,
				[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
				agentOptions{},
			)
			writeFile(t, filepath.Join(ws.Dir, "file.bin"), tc.initial)
			client, sessionID := runToolPrompt(t, ws, "overwrite the file")

			for _, update := range client.updates(sessionID) {
				if update["sessionUpdate"] != "tool_call_update" {
					continue
				}
				if strings.Contains(string(mustJSON(t, update["content"])), `"type":"diff"`) {
					t.Fatalf("diff emitted for %s: %s", tc.name, mustJSON(t, update["content"]))
				}
			}
		})
	}
}

func TestWriteOutsideWorkspaceHasNoDiff(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "escaped.txt")
	llm := newFakeLLM(t, toolResponder(toolCall{
		ID: "call-write", Name: "write_file", Arguments: map[string]any{"path": outside, "content": "escaped"},
	}, "done"))
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client, sessionID := runToolPrompt(t, ws, "escape the workspace")

	if fileExists(t, outside) {
		t.Fatal("restrict_to_workspace wrote outside the workspace")
	}
	for _, update := range client.updates(sessionID) {
		if strings.Contains(string(mustJSON(t, update)), `"type":"diff"`) {
			t.Fatalf("diff emitted for an out-of-workspace path: %s", mustJSON(t, update))
		}
	}
}

func TestPlanModeAllowsReadsAndDeniesMutations(t *testing.T) {
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		if req.toolRepliesSeen() {
			return llmReply{Content: "planned", Finish: "stop"}
		}
		text := req.lastUserText()
		switch {
		case strings.Contains(text, "write"):
			return llmReply{
				Finish: "tool_calls",
				ToolCalls: []toolCall{{
					ID:        "call-write",
					Name:      "write_file",
					Arguments: map[string]any{"path": "blocked.txt", "content": "no"},
				}},
			}
		case strings.Contains(text, "exec"):
			return llmReply{
				Finish: "tool_calls",
				ToolCalls: []toolCall{{
					ID:        "call-exec",
					Name:      "exec",
					Arguments: map[string]any{"action": "run", "command": "touch blocked-exec"},
				}},
			}
		default:
			return llmReply{
				Finish: "tool_calls",
				ToolCalls: []toolCall{{
					ID:        "call-read",
					Name:      "read_file",
					Arguments: map[string]any{"path": "readable.txt"},
				}},
			}
		}
	})
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	writeFile(t, filepath.Join(ws.Dir, "readable.txt"), "read me\n")
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()
	assertNoError(t, client.request("session/set_mode", map[string]any{"sessionId": sessionID, "modeId": "plan"}))

	t.Run("write denied", func(t *testing.T) {
		assertNoError(t, client.prompt(sessionID, "write a file"))
		if fileExists(t, filepath.Join(ws.Dir, "blocked.txt")) {
			t.Fatal("plan mode wrote blocked.txt")
		}
		assertToolStatus(t, client, sessionID, "call-write", "failed", "plan mode")
	})

	t.Run("exec denied", func(t *testing.T) {
		assertNoError(t, client.prompt(sessionID, "exec a command"))
		if fileExists(t, filepath.Join(ws.Dir, "blocked-exec")) {
			t.Fatal("plan mode executed a command")
		}
		assertToolStatus(t, client, sessionID, "call-exec", "failed", "plan mode")
	})

	t.Run("read allowed", func(t *testing.T) {
		assertNoError(t, client.prompt(sessionID, "read the file"))
		assertToolStatus(t, client, sessionID, "call-read", "completed", "read me")
	})

	if len(client.permissionRequests()) != 0 {
		t.Fatalf("plan mode asked the client for permission: %+v", client.permissionRequests())
	}
}

func assertToolStatus(t *testing.T, client *acpClient, sessionID, toolCallID, status, contains string) {
	t.Helper()
	for _, update := range client.updates(sessionID) {
		if update["sessionUpdate"] != "tool_call_update" || update["toolCallId"] != toolCallID {
			continue
		}
		if update["status"] != status {
			continue
		}
		if contains != "" &&
			!strings.Contains(strings.ToLower(string(mustJSON(t, update))), strings.ToLower(contains)) {
			t.Fatalf("tool update for %s does not contain %q: %s", toolCallID, contains, mustJSON(t, update))
		}
		return
	}
	t.Fatalf("no %s update for %s: %s", status, toolCallID, mustJSON(t, client.updates(sessionID)))
}

func waitForDiff(t *testing.T, client *acpClient, sessionID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, update := range client.updates(sessionID) {
			if update["sessionUpdate"] != "tool_call_update" {
				continue
			}
			raw := string(mustJSON(t, update["content"]))
			if !strings.Contains(raw, `"type":"diff"`) {
				continue
			}
			var contents []map[string]any
			if err := json.Unmarshal(mustJSON(t, update["content"]), &contents); err != nil {
				continue
			}
			for _, content := range contents {
				if content["type"] == "diff" {
					return content
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no diff content: %s", mustJSON(t, client.updates(sessionID)))
	return nil
}

func TestToolResultPayloadIsBounded(t *testing.T) {
	llm := newFakeLLM(t, toolResponder(toolCall{
		ID: "call-exec-big", Name: "exec", Arguments: map[string]any{
			"action":  "run",
			"command": "seq 1 3000 | sed 's/^/line /'",
		},
	}, "done"))
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client, sessionID := runToolPrompt(t, ws, "produce a lot of output")

	var update map[string]any
	for _, candidate := range client.updates(sessionID) {
		if candidate["sessionUpdate"] == "tool_call_update" && candidate["toolCallId"] == "call-exec-big" {
			update = candidate
			break
		}
	}
	if update == nil {
		t.Fatalf("no tool_call_update: %s", mustJSON(t, client.updates(sessionID)))
	}
	output, _ := update["rawOutput"].(string)
	if len(output) > 64*1024+100 {
		t.Fatalf("tool output is not bounded: %d bytes", len(output))
	}
	if !strings.Contains(output, "[exec]") {
		t.Fatalf("expected an exec result, got %d bytes: %q", len(output), output[:min(len(output), 200)])
	}
	// stdout must stay valid JSON even when the tool output is truncated.
	if bad := client.unparsableLines(); len(bad) > 0 {
		t.Fatalf("truncation produced non-JSON stdout: %q", bad)
	}
}

func TestToolKindMapping(t *testing.T) {
	cases := []struct {
		call toolCall
		kind string
	}{
		{toolCall{ID: "c1", Name: "read_file", Arguments: map[string]any{"path": "a.txt"}}, "read"},
		{toolCall{ID: "c2", Name: "write_file", Arguments: map[string]any{"path": "a.txt", "content": "x"}}, "edit"},
		{toolCall{ID: "c3", Name: "exec", Arguments: map[string]any{"action": "run", "command": "ls"}}, "execute"},
		{toolCall{ID: "c4", Name: "search_files", Arguments: map[string]any{"pattern": "x"}}, "search"},
	}
	for _, tc := range cases {
		t.Run(tc.call.Name, func(t *testing.T) {
			llm := newFakeLLM(t, func(req llmRequest) llmReply {
				if req.toolRepliesSeen() {
					return llmReply{Content: "done", Finish: "stop"}
				}
				return llmReply{Finish: "tool_calls", ToolCalls: []toolCall{tc.call}}
			})
			ws := newWorkspace(
				t,
				[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
				agentOptions{},
			)
			writeFile(t, filepath.Join(ws.Dir, "a.txt"), "x")
			client, sessionID := runToolPrompt(t, ws, "run the tool")
			var kind string
			for _, update := range client.updates(sessionID) {
				if update["sessionUpdate"] == "tool_call" && update["toolCallId"] == tc.call.ID {
					kind, _ = update["kind"].(string)
				}
			}
			if kind != tc.kind {
				t.Fatalf("kind = %q, want %q", kind, tc.kind)
			}
		})
	}
}

func TestToolResultJSONStaysValidForUnicode(t *testing.T) {
	llm := newFakeLLM(t, toolResponder(toolCall{
		ID: "call-unicode", Name: "exec", Arguments: map[string]any{
			"action": "run",
			// 70,000 bytes of a 3-byte rune force a mid-rune truncation.
			"command": "yes '€' | head -c 70000",
		},
	}, "done"))
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client, _ := runToolPrompt(t, ws, "unicode output")

	if bad := client.unparsableLines(); len(bad) > 0 {
		t.Fatalf("unicode truncation produced non-JSON stdout: %q", bad)
	}
}

func TestMissingFileSnapshotDoesNotBreakCreatedDiff(t *testing.T) {
	// The file is created by the tool; the snapshot is empty and the diff must
	// still be emitted even though the before/after reads can race.
	llm := newFakeLLM(t, toolResponder(toolCall{
		ID: "call-create", Name: "write_file", Arguments: map[string]any{"path": "created.txt", "content": "body\n"},
	}, "done"))
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client, sessionID := runToolPrompt(t, ws, "create the file")
	if _, err := os.Stat(filepath.Join(ws.Dir, "created.txt")); err != nil {
		t.Fatalf("file was not created: %v", err)
	}
	diff := waitForDiff(t, client, sessionID)
	oldText, _ := diff["oldText"].(string)
	if oldText != "" || diff["newText"] != "body\n" {
		t.Fatalf("created diff = %#v", diff)
	}
}
