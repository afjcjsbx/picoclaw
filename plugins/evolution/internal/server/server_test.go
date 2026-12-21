package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/plugins/evolution/internal/evolution"
)

func TestServer_RecordsCompletedTurn(t *testing.T) {
	dataDir := t.TempDir()
	srv := New(Options{DataDir: dataDir, Config: evolution.DefaultConfig()})
	inR, inW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- srv.Run(inR, io.Discard) }()

	writeLine(
		t,
		inW,
		`{"jsonrpc":"2.0","id":1,"method":"hook.hello","params":{"config":{"enabled":"true","mode":"observe"}}}`,
	)
	writeLine(
		t,
		inW,
		`{"jsonrpc":"2.0","method":"hook.runtime_event","params":`+completedTurnEvent(
			"turn-1",
			"/tmp/workspace-a",
			"hello",
			"world",
		)+`}`,
	)

	recordPath := waitForFile(t, dataDir, "task-records.jsonl")
	body, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !strings.Contains(string(body), `"ID":"turn-1`) &&
		!strings.Contains(string(body), `"id":"turn-1`) {
		t.Fatalf("record does not contain turn id: %s", body)
	}
	if !strings.Contains(string(body), "hello") {
		t.Fatalf("record does not contain user message: %s", body)
	}

	_ = inW.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}
}

func TestServer_DisabledWritesNothing(t *testing.T) {
	dataDir := t.TempDir()
	srv := New(Options{DataDir: dataDir, Config: evolution.DefaultConfig()})
	inR, inW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- srv.Run(inR, io.Discard) }()

	writeLine(
		t,
		inW,
		`{"jsonrpc":"2.0","id":1,"method":"hook.hello","params":{"config":{"enabled":"false"}}}`,
	)
	writeLine(
		t,
		inW,
		`{"jsonrpc":"2.0","method":"hook.runtime_event","params":`+completedTurnEvent(
			"turn-1",
			"/tmp/workspace-a",
			"hello",
			"world",
		)+`}`,
	)
	time.Sleep(200 * time.Millisecond)

	if matches, _ := filepath.Glob(filepath.Join(dataDir, "state", "*", "task-records.jsonl")); len(
		matches,
	) > 0 {
		t.Fatalf("disabled evolution wrote state: %v", matches)
	}

	_ = inW.Close()
	<-done
}

func TestServer_DrainsQueuedEventsBeforeClose(t *testing.T) {
	dataDir := t.TempDir()
	srv := New(Options{DataDir: dataDir, Config: evolution.DefaultConfig()})
	inR, inW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- srv.Run(inR, io.Discard) }()

	writeLine(
		t,
		inW,
		`{"jsonrpc":"2.0","id":1,"method":"hook.hello","params":{"config":{"enabled":"true","mode":"observe"}}}`,
	)
	for i := 0; i < 20; i++ {
		writeLine(
			t,
			inW,
			`{"jsonrpc":"2.0","method":"hook.runtime_event","params":`+completedTurnEvent(
				fmt.Sprintf("turn-%d", i),
				"/tmp/workspace-a",
				"hello",
				"world",
			)+`}`,
		)
	}
	_ = inW.Close()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}

	recordPath := waitForFile(t, dataDir, "task-records.jsonl")
	body, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if got := strings.Count(string(body), "\n"); got != 20 {
		t.Fatalf("recorded %d turns, want 20", got)
	}
}

func TestServer_MigratesLegacyWorkspaceState(t *testing.T) {
	dataDir := t.TempDir()
	workspace := t.TempDir()
	legacyDir := filepath.Join(workspace, "state", "evolution")
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	legacyRecord := filepath.Join(legacyDir, "task-records.jsonl")
	if err := os.WriteFile(legacyRecord, []byte(`{"id":"legacy-task"}`+"\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	srv := New(Options{DataDir: dataDir, Config: evolution.DefaultConfig()})
	stateDir := srv.stateDirForWorkspace(workspace)
	migrated, err := os.ReadFile(filepath.Join(stateDir, "task-records.jsonl"))
	if err != nil {
		t.Fatalf("ReadFile(migrated): %v", err)
	}
	if string(migrated) != string(mustReadFile(t, legacyRecord)) {
		t.Fatalf("migrated state = %q", migrated)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	return data
}

func TestServer_HelloRequiresDataDir(t *testing.T) {
	srv := New(Options{Config: evolution.DefaultConfig()})
	inR, inW := io.Pipe()
	out := &safeBuffer{}
	done := make(chan error, 1)
	go func() { done <- srv.Run(inR, out) }()

	writeLine(t, inW, `{"jsonrpc":"2.0","id":1,"method":"hook.hello","params":{}}`)
	_ = inW.Close()
	<-done

	if !strings.Contains(out.String(), `"error"`) {
		t.Fatalf("expected hello error, got %q", out.String())
	}
}

func TestServer_IgnoresHeartbeatAndNonTurnEnd(t *testing.T) {
	dataDir := t.TempDir()
	srv := New(Options{DataDir: dataDir, Config: evolution.DefaultConfig()})
	inR, inW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- srv.Run(inR, io.Discard) }()

	writeLine(t, inW, `{"jsonrpc":"2.0","id":1,"method":"hook.hello","params":{"config":{}}}`)
	writeLine(
		t,
		inW,
		`{"jsonrpc":"2.0","method":"hook.runtime_event","params":`+completedTurnEvent(
			"turn-1",
			"/tmp/workspace-a",
			"hello",
			"world",
		)+`}`,
	)
	writeLine(
		t,
		inW,
		`{"kind":"agent.turn.start","scope":{"session_key":"heartbeat"},"payload":{}}`,
	)
	writeLine(
		t,
		inW,
		`{"kind":"agent.turn.end","scope":{"session_key":"heartbeat"},"payload":{"Status":"completed","Workspace":"/tmp/workspace-a"}}`,
	)
	time.Sleep(300 * time.Millisecond)

	matches, _ := filepath.Glob(filepath.Join(dataDir, "state", "*", "task-records.jsonl"))
	if len(matches) != 1 {
		t.Fatalf("state files = %v, want exactly one", matches)
	}
	body, _ := os.ReadFile(matches[0])
	if strings.Contains(string(body), "heartbeat") {
		t.Fatalf("heartbeat turn was recorded: %s", body)
	}

	_ = inW.Close()
	<-done
}

func TestServer_DoesNotApproveTools(t *testing.T) {
	srv := New(Options{DataDir: t.TempDir(), Config: evolution.DefaultConfig()})
	out := &safeBuffer{}
	srv.out = out

	srv.handleLine([]byte(
		`{"jsonrpc":"2.0","id":7,"method":"hook.approve_tool","params":{"tool":"exec","arguments":{}}}`,
	))

	got := out.String()
	if strings.Contains(got, `"approved":true`) {
		t.Fatalf("approve_tool was approved: %s", got)
	}
	if !strings.Contains(got, `"error"`) || !strings.Contains(got, "does not approve tools") {
		t.Fatalf("approve_tool response = %s, want an error", got)
	}
}

func TestBoundedEventFields(t *testing.T) {
	long := strings.Repeat("x", maxEventText+100)
	if got := boundedText(long); len(got) != maxEventText {
		t.Fatalf("boundedText length = %d, want %d", len(got), maxEventText)
	}
	names := boundedNames([]string{long, "ok"})
	if len(names) != 2 || len(names[0]) != maxEventText || names[1] != "ok" {
		t.Fatalf("boundedNames = %d entries, first length %d", len(names), len(names[0]))
	}
	many := make([]string, maxSkillNames+5)
	for i := range many {
		many[i] = "skill"
	}
	if got := boundedNames(many); len(got) != maxSkillNames {
		t.Fatalf("boundedNames kept %d entries, want %d", len(got), maxSkillNames)
	}
}

func TestReadBoundedLineDiscardsOversizedMessage(t *testing.T) {
	reader := bufio.NewReaderSize(strings.NewReader("123456789\nshort\n"), 4)
	line, tooLarge, err := readBoundedLine(reader, 7)
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	if !tooLarge || len(line) != 0 {
		t.Fatalf("first line = %q, tooLarge = %v", line, tooLarge)
	}
	line, tooLarge, err = readBoundedLine(reader, 7)
	if err != nil {
		t.Fatalf("second read: %v", err)
	}
	if tooLarge || string(line) != "short\n" {
		t.Fatalf("second line = %q, tooLarge = %v", line, tooLarge)
	}
}

func TestServer_ContinuesAfterOversizedMessage(t *testing.T) {
	dataDir := t.TempDir()
	srv := New(Options{DataDir: dataDir, Config: evolution.DefaultConfig()})
	inR, inW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- srv.Run(inR, io.Discard) }()

	writeLine(
		t,
		inW,
		`{"jsonrpc":"2.0","id":1,"method":"hook.hello","params":{"config":{"enabled":"true","mode":"observe"}}}`,
	)
	writeLine(t, inW, strings.Repeat("x", maxMessageBytes+1))
	writeLine(
		t,
		inW,
		`{"jsonrpc":"2.0","method":"hook.runtime_event","params":`+completedTurnEvent(
			"after-oversize",
			"/tmp/workspace-a",
			"hello",
			"world",
		)+`}`,
	)
	_ = inW.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("server did not stop")
	}

	recordPath := waitForFile(t, dataDir, "task-records.jsonl")
	if body := string(mustReadFile(t, recordPath)); !strings.Contains(body, "after-oversize") {
		t.Fatalf("valid event after oversized line was not recorded: %s", body)
	}
}

func TestServer_LoadsScheduledWorkspacesFromMarkers(t *testing.T) {
	dataDir := t.TempDir()
	stateDir := filepath.Join(dataDir, "state", "deadbeefdeadbeef")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	workspace := "/tmp/persisted-workspace"
	if err := os.WriteFile(filepath.Join(stateDir, workspaceMarkerName), []byte(workspace+"\n"), 0o644); err != nil {
		t.Fatalf("WriteFile marker: %v", err)
	}

	srv := New(Options{DataDir: dataDir, Config: evolution.DefaultConfig()})
	defer srv.Close()
	if err := srv.Configure(map[string]string{
		"mode":              "draft",
		"cold_path_trigger": "scheduled",
		"cold_path_times":   "23:59",
	}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	workspaces := srv.snapshotWorkspaces()
	if len(workspaces) != 1 || workspaces[0] != workspace {
		t.Fatalf("workspaces = %v, want [%s]", workspaces, workspace)
	}
}

func TestServer_ReconfigureReschedulesColdPath(t *testing.T) {
	srv := New(Options{DataDir: t.TempDir(), Config: evolution.DefaultConfig()})
	defer srv.Close()

	if err := srv.Configure(map[string]string{
		"mode":              "draft",
		"cold_path_trigger": "scheduled",
		"cold_path_times":   "09:00",
	}); err != nil {
		t.Fatalf("Configure(scheduled): %v", err)
	}
	srv.mu.Lock()
	scheduled := srv.schedulerCancel != nil
	srv.mu.Unlock()
	if !scheduled {
		t.Fatal("scheduled cold path did not start a scheduler")
	}

	if err := srv.Configure(map[string]string{
		"mode":              "draft",
		"cold_path_trigger": "manual",
	}); err != nil {
		t.Fatalf("Configure(manual): %v", err)
	}
	srv.mu.Lock()
	scheduled = srv.schedulerCancel != nil
	srv.mu.Unlock()
	if scheduled {
		t.Fatal("switching to manual did not stop the scheduler")
	}

	if err := srv.Configure(map[string]string{
		"mode":              "draft",
		"cold_path_trigger": "scheduled",
		"cold_path_times":   "25:00",
	}); err == nil {
		t.Fatal("Configure accepted an invalid cold_path_times entry")
	}
}

func TestRuntimeEventDecodesPayloadFieldNames(t *testing.T) {
	var evt runtimeEvent
	raw := completedTurnEvent("turn-1", "/tmp/ws", "hi", "done")
	if err := json.Unmarshal([]byte(raw), &evt); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if evt.Payload.Workspace != "/tmp/ws" || evt.Payload.Status != "completed" {
		t.Fatalf("payload = %+v", evt.Payload)
	}
	if len(evt.Payload.ToolExecutions) != 1 || evt.Payload.ToolExecutions[0].Name != "weather" {
		t.Fatalf("tool executions = %+v", evt.Payload.ToolExecutions)
	}
}

func TestServer_TriggerColdPathValidation(t *testing.T) {
	srv := New(Options{DataDir: t.TempDir(), Config: evolution.DefaultConfig()})
	defer srv.Close()
	if err := srv.Configure(map[string]string{"mode": "observe"}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	out := &safeBuffer{}
	srv.out = out

	srv.handleLine([]byte(
		`{"jsonrpc":"2.0","id":1,"method":"hook.trigger_cold_path","params":{"workspace":"/tmp/ws"}}`,
	))
	if !strings.Contains(out.String(), `"evolution is in observe mode`) {
		t.Fatalf("observe trigger response = %s, want mode error", out.String())
	}

	out2 := &safeBuffer{}
	srv.out = out2
	srv.handleLine([]byte(
		`{"jsonrpc":"2.0","id":2,"method":"hook.trigger_cold_path","params":{"workspace":""}}`,
	))
	if !strings.Contains(out2.String(), `"workspace is required"`) {
		t.Fatalf("empty workspace response = %s", out2.String())
	}
}

func TestServer_TriggerColdPathRunsInDraftMode(t *testing.T) {
	dataDir := t.TempDir()
	workspace := t.TempDir()
	srv := New(Options{DataDir: dataDir, Config: evolution.DefaultConfig()})
	defer srv.Close()
	if err := srv.Configure(map[string]string{"mode": "draft", "min_task_count": "100"}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	out := &safeBuffer{}
	srv.out = out

	srv.handleLine([]byte(
		`{"jsonrpc":"2.0","id":3,"method":"hook.trigger_cold_path","params":{"workspace":` +
			fmt.Sprintf("%q", workspace) + `,"focus":"release tag"}}`,
	))
	if !strings.Contains(out.String(), `"ok":true`) || strings.Contains(out.String(), `"error"`) {
		t.Fatalf("trigger response = %s, want ok", out.String())
	}
}

func completedTurnEvent(turnID, workspace, userMessage, finalContent string) string {
	return fmt.Sprintf(
		`{"kind":"agent.turn.end","scope":{"agent_id":"agent","session_key":"session","turn_id":%q},"payload":{"Status":"completed","Workspace":%q,"UserMessage":%q,"FinalContent":%q,"ActiveSkills":["weather"],"AttemptedSkills":["weather"],"FinalSuccessfulPath":["weather"],"ToolKinds":["weather"],"SkillContextSnapshots":[{"sequence":1,"trigger":"initial_build","skill_names":["weather"]}],"ToolExecutions":[{"name":"weather","success":true,"skill_names":["weather"]}]}}`,
		turnID,
		workspace,
		userMessage,
		finalContent,
	)
}

func writeLine(t *testing.T, w io.Writer, line string) {
	t.Helper()
	if _, err := fmt.Fprintln(w, line); err != nil {
		t.Fatalf("write line: %v", err)
	}
}

func waitForFile(t *testing.T, root, name string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		matches, _ := filepath.Glob(filepath.Join(root, "state", "*", name))
		if len(matches) > 0 {
			return matches[0]
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s under %s", name, root)
	return ""
}

type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
