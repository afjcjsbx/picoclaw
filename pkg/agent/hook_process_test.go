package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/isolation"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func mountProcessHookForTest(ctx context.Context, al *AgentLoop, name string, opts ProcessHookOptions) error {
	processHook, err := NewProcessHook(ctx, name, opts)
	if err != nil {
		return err
	}
	if err := al.MountHook(HookRegistration{Name: name, Source: HookSourceProcess, Hook: processHook}); err != nil {
		_ = processHook.Close()
		return err
	}
	return nil
}

func TestProcessHook_HelperProcess(t *testing.T) {
	if os.Getenv("PICOCLAW_HOOK_HELPER") != "1" {
		return
	}
	if err := runProcessHookHelper(); err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
	os.Exit(0)
}

func TestAgentLoop_MountProcessHook_LLMAndObserver(t *testing.T) {
	provider := &llmHookTestProvider{}
	al, agent, cleanup := newHookTestLoop(t, provider)
	defer cleanup()

	eventLog := filepath.Join(t.TempDir(), "events.log")
	if err := mountProcessHookForTest(context.Background(), al, "ipc-llm", ProcessHookOptions{
		Command:      processHookHelperCommand(),
		Env:          processHookHelperEnv("rewrite", eventLog),
		Observe:      true,
		InterceptLLM: true,
	}); err != nil {
		t.Fatalf("MountProcessHook failed: %v", err)
	}

	resp, err := al.runAgentLoop(context.Background(), agent, processOptions{
		Dispatch:        DispatchRequest{SessionKey: "session-1", UserMessage: "hello"},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop failed: %v", err)
	}
	if resp != "provider content|ipc" {
		t.Fatalf("expected process-hooked llm content, got %q", resp)
	}

	provider.mu.Lock()
	lastModel := provider.lastModel
	provider.mu.Unlock()
	if lastModel != "process-model" {
		t.Fatalf("expected process model, got %q", lastModel)
	}

	waitForFileContains(t, eventLog, "agent.turn.end")
}

func TestAgentLoop_MountProcessHook_ToolRewrite(t *testing.T) {
	provider := &toolHookProvider{}
	al, agent, cleanup := newHookTestLoop(t, provider)
	defer cleanup()

	al.RegisterTool(&echoTextTool{})
	if err := mountProcessHookForTest(context.Background(), al, "ipc-tool", ProcessHookOptions{
		Command:       processHookHelperCommand(),
		Env:           processHookHelperEnv("rewrite", ""),
		InterceptTool: true,
	}); err != nil {
		t.Fatalf("MountProcessHook failed: %v", err)
	}

	resp, err := al.runAgentLoop(context.Background(), agent, processOptions{
		Dispatch:        DispatchRequest{SessionKey: "session-1", UserMessage: "run tool"},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop failed: %v", err)
	}
	if resp != "ipc:ipc" {
		t.Fatalf("expected rewritten process-hook tool result, got %q", resp)
	}
}

type blockedToolProvider struct {
	calls int
}

func (p *blockedToolProvider) Chat(
	ctx context.Context,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	opts map[string]any,
) (*providers.LLMResponse, error) {
	p.calls++
	if p.calls == 1 {
		return &providers.LLMResponse{
			ToolCalls: []providers.ToolCall{
				{
					ID:        "call-1",
					Name:      "blocked_tool",
					Arguments: map[string]any{},
				},
			},
		}, nil
	}

	return &providers.LLMResponse{
		Content: messages[len(messages)-1].Content,
	}, nil
}

func (p *blockedToolProvider) GetDefaultModel() string {
	return "blocked-tool-provider"
}

func TestAgentLoop_MountProcessHook_ApprovalDeny(t *testing.T) {
	provider := &blockedToolProvider{}
	al, agent, cleanup := newHookTestLoop(t, provider)
	defer cleanup()

	if err := mountProcessHookForTest(context.Background(), al, "ipc-approval", ProcessHookOptions{
		Command:     processHookHelperCommand(),
		Env:         processHookHelperEnv("deny", ""),
		ApproveTool: true,
	}); err != nil {
		t.Fatalf("MountProcessHook failed: %v", err)
	}

	runtimeCh, closeRuntimeEvents := subscribeRuntimeEventsForTest(
		t,
		al,
		16,
		runtimeevents.KindAgentToolExecSkipped,
	)
	defer closeRuntimeEvents()

	resp, err := al.runAgentLoop(context.Background(), agent, processOptions{
		Dispatch:        DispatchRequest{SessionKey: "session-1", UserMessage: "run blocked tool"},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop failed: %v", err)
	}

	expected := "Tool execution denied by approval hook: blocked by ipc hook"
	if !strings.HasPrefix(resp, expected) || !strings.Contains(resp, "[Denied]") {
		t.Fatalf("expected %q with a denial notice, got %q", expected, resp)
	}

	events := collectRuntimeEventStream(runtimeCh)
	skippedEvt, ok := findRuntimeEvent(events, runtimeevents.KindAgentToolExecSkipped)
	if !ok {
		t.Fatal("expected tool skipped event")
	}
	payload, ok := skippedEvt.Payload.(ToolExecSkippedPayload)
	if !ok {
		t.Fatalf("expected ToolExecSkippedPayload, got %T", skippedEvt.Payload)
	}
	if payload.Reason != expected {
		t.Fatalf("expected reason %q, got %q", expected, payload.Reason)
	}
}

func TestAgentLoop_MountProcessHook_IsolationSupportsRelativeDirAndCommand(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux-only isolation path handling")
	}

	provider := &llmHookTestProvider{}
	al, agent, cleanup := newHookTestLoop(t, provider)
	defer cleanup()

	root := t.TempDir()
	t.Setenv(config.EnvHome, filepath.Join(root, "picoclaw-home"))
	binDir := filepath.Join(root, "bin")
	hookDir := filepath.Join(root, "hooks")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFakeBwrap(t, filepath.Join(binDir, "bwrap"))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	linkTestBinary(t, os.Args[0], filepath.Join(hookDir, "hook-helper"))

	cfg := config.DefaultConfig()
	cfg.Isolation.Enabled = true
	isolation.Configure(cfg)
	t.Cleanup(func() { isolation.Configure(config.DefaultConfig()) })

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relHookDir, err := filepath.Rel(cwd, hookDir)
	if err != nil {
		t.Fatal(err)
	}

	mountErr := mountProcessHookForTest(context.Background(), al, "ipc-relative", ProcessHookOptions{
		Command:      []string{"./hook-helper", "-test.run=TestProcessHook_HelperProcess", "--"},
		Dir:          relHookDir,
		Env:          processHookHelperEnv("rewrite", ""),
		InterceptLLM: true,
	})
	if mountErr != nil {
		t.Fatalf("MountProcessHook failed with relative dir/command under isolation: %v", mountErr)
	}

	resp, err := al.runAgentLoop(context.Background(), agent, processOptions{
		Dispatch:        DispatchRequest{SessionKey: "session-relative", UserMessage: "hello"},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop failed: %v", err)
	}
	if resp != "provider content|ipc" {
		t.Fatalf("expected process-hooked llm content, got %q", resp)
	}
	provider.mu.Lock()
	lastModel := provider.lastModel
	provider.mu.Unlock()
	if lastModel != "process-model" {
		t.Fatalf("expected process model, got %q", lastModel)
	}
}

func TestProcessHook_BeforeLLMLargeResponse(t *testing.T) {
	ph, err := NewProcessHook(context.Background(), "ipc-large", ProcessHookOptions{
		Command:      processHookHelperCommand(),
		Env:          processHookHelperEnv("large_response", ""),
		InterceptLLM: true,
	})
	if err != nil {
		t.Fatalf("NewProcessHook() error = %v", err)
	}
	defer func() { _ = ph.Close() }()

	const large = 2 * 1024 * 1024
	req := &LLMHookRequest{
		Model: "base-model",
		Messages: []providers.Message{
			{Role: "user", Content: strings.Repeat("m", large)},
		},
	}
	got, decision, err := ph.BeforeLLM(context.Background(), req)
	if err != nil {
		t.Fatalf("BeforeLLM() error = %v", err)
	}
	if decision.Action != HookActionModify {
		t.Fatalf("BeforeLLM() action = %q, want %q", decision.Action, HookActionModify)
	}
	if got.Model != "process-model" {
		t.Fatalf("BeforeLLM() model = %q, want %q", got.Model, "process-model")
	}
	if len(got.Messages) != 1 || len(got.Messages[0].Content) != large {
		t.Fatalf("BeforeLLM() did not preserve large message payload")
	}
	padding, _ := got.Options["padding"].(string)
	if len(padding) != large {
		t.Fatalf("BeforeLLM() hint padding len = %d, want %d", len(padding), large)
	}
}

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) {
	return 0, r.err
}

func TestProcessHook_ReadLoopFailureFailsPending(t *testing.T) {
	ph := &ProcessHook{
		name:    "ipc-read-failure",
		pending: make(map[uint64]chan processHookRPCMessage),
	}
	respCh := make(chan processHookRPCMessage, 1)
	ph.pending[1] = respCh

	ph.readLoop(failingReader{err: errors.New("broken stdout")})

	if !ph.closed.Load() {
		t.Fatal("ProcessHook should be closed after stdout read failure")
	}
	select {
	case resp := <-respCh:
		if resp.Error == nil || !strings.Contains(resp.Error.Message, "broken stdout") {
			t.Fatalf("pending response error = %+v, want broken stdout failure", resp.Error)
		}
	default:
		t.Fatal("pending request was not failed after stdout read failure")
	}
}

func TestProcessHook_StdoutClosureFailsPendingAndTerminatesProcess(t *testing.T) {
	ph, err := NewProcessHook(context.Background(), "ipc-stdout-close", ProcessHookOptions{
		Command:       processHookHelperCommand(),
		Env:           processHookHelperEnv("close_stdout_on_tool", ""),
		InterceptTool: true,
	})
	if err != nil {
		t.Fatalf("NewProcessHook() error = %v", err)
	}
	defer func() { _ = ph.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _, err = ph.BeforeTool(ctx, &ToolCallHookRequest{Tool: "bash"})
	if err == nil {
		t.Fatal("BeforeTool() succeeded after hook stdout was closed")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("BeforeTool() timed out instead of failing on stdout closure: %v", err)
	}
	if !strings.Contains(err.Error(), "stdout closed") {
		t.Fatalf("BeforeTool() error = %v, want stdout closed failure", err)
	}

	select {
	case <-ph.done:
	case <-time.After(2 * time.Second):
		t.Fatal("process hook was not terminated after stdout closed")
	}
}

func processHookHelperCommand() []string {
	return []string{os.Args[0], "-test.run=TestProcessHook_HelperProcess", "--"}
}

func processHookHelperEnv(mode, eventLog string) []string {
	env := []string{
		"PICOCLAW_HOOK_HELPER=1",
		"PICOCLAW_HOOK_MODE=" + mode,
	}
	if eventLog != "" {
		env = append(env, "PICOCLAW_HOOK_EVENT_LOG="+eventLog)
	}
	return env
}

func writeFakeBwrap(t *testing.T, path string) {
	t.Helper()
	script := `#!/bin/sh
set -eu
workdir=
while [ "$#" -gt 0 ]; do
  case "$1" in
    --)
      shift
      break
      ;;
    --chdir)
      workdir="$2"
      shift 2
      ;;
    --bind|--ro-bind)
      shift 3
      ;;
    --proc|--dev)
      shift 2
      ;;
    --die-with-parent|--unshare-ipc)
      shift
      ;;
    *)
      shift
      ;;
  esac
done
if [ -n "$workdir" ]; then
  cd "$workdir"
fi
exec "$@"
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake bwrap: %v", err)
	}
}

func linkTestBinary(t *testing.T, source, target string) {
	t.Helper()
	if err := os.Symlink(source, target); err == nil {
		return
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("read test binary: %v", err)
	}
	if err := os.WriteFile(target, data, 0o755); err != nil {
		t.Fatalf("create hook helper binary: %v", err)
	}
}

func waitForFileContains(t *testing.T, path, substring string) {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(data), substring) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}

	data, _ := os.ReadFile(path)
	t.Fatalf("timed out waiting for %q in %s; current content: %q", substring, path, string(data))
}

func runProcessHookHelper() error {
	mode := os.Getenv("PICOCLAW_HOOK_MODE")
	eventLog := os.Getenv("PICOCLAW_HOOK_EVENT_LOG")

	reader := bufio.NewReader(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)

	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			if err := handleProcessHookLine(mode, eventLog, encoder, line); err != nil {
				return err
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

func handleProcessHookLine(
	mode string,
	eventLog string,
	encoder *json.Encoder,
	line []byte,
) error {
	var msg processHookRPCMessage
	if err := json.Unmarshal(line, &msg); err != nil {
		return err
	}

	if msg.ID == 0 {
		if msg.Method == "hook.runtime_event" && eventLog != "" {
			var evt map[string]any
			if err := json.Unmarshal(msg.Params, &evt); err == nil {
				if kind, ok := evt["kind"].(string); ok {
					_ = os.WriteFile(eventLog, []byte(kind+"\n"), 0o644)
				}
			}
		}
		return nil
	}

	if mode == "hang_before_tool" && msg.Method == "hook.before_tool" {
		// Simulate an unresponsive external policy hook: never reply so the
		// host must enforce its interceptor timeout.
		return nil
	}
	if mode == "close_stdout_on_tool" && msg.Method == "hook.before_tool" {
		// Drop stdout while keeping the child alive, then stall. The host must
		// fail pending calls and terminate the now-unusable process.
		_ = os.Stdout.Close()
		time.Sleep(30 * time.Second)
		return nil
	}

	result, rpcErr := handleProcessHookRequest(mode, msg)
	resp := processHookRPCMessage{
		JSONRPC: processHookJSONRPCVersion,
		ID:      msg.ID,
	}
	if rpcErr != nil {
		resp.Error = rpcErr
	} else if result != nil {
		body, err := json.Marshal(result)
		if err != nil {
			return err
		}
		resp.Result = body
	} else {
		resp.Result = []byte("{}")
	}

	return encoder.Encode(resp)
}

func handleProcessHookRequest(mode string, msg processHookRPCMessage) (any, *processHookRPCError) {
	switch msg.Method {
	case "hook.hello":
		return map[string]any{"ok": true}, nil
	case "hook.before_llm":
		if mode == "large_response" {
			var req map[string]any
			if err := json.Unmarshal(msg.Params, &req); err != nil {
				return nil, &processHookRPCError{Code: -32700, Message: err.Error()}
			}
			req["model"] = "process-model"
			req["options"] = map[string]any{
				"padding": strings.Repeat("x", 2*1024*1024),
			}
			return map[string]any{
				"action":  HookActionModify,
				"request": req,
			}, nil
		}
		if mode != "rewrite" {
			return map[string]any{"action": HookActionContinue}, nil
		}
		var req map[string]any
		_ = json.Unmarshal(msg.Params, &req)
		req["model"] = "process-model"
		return map[string]any{
			"action":  HookActionModify,
			"request": req,
		}, nil
	case "hook.after_llm":
		if mode != "rewrite" {
			return map[string]any{"action": HookActionContinue}, nil
		}
		var resp map[string]any
		_ = json.Unmarshal(msg.Params, &resp)
		if rawResponse, ok := resp["response"].(map[string]any); ok {
			if content, ok := rawResponse["content"].(string); ok {
				rawResponse["content"] = content + "|ipc"
			}
		}
		return map[string]any{
			"action":   HookActionModify,
			"response": resp,
		}, nil
	case "hook.before_tool":
		if mode == "error_before_tool" {
			return nil, &processHookRPCError{Code: -32000, Message: "boom"}
		}
		if mode != "rewrite" {
			return map[string]any{"action": HookActionContinue}, nil
		}
		var call map[string]any
		_ = json.Unmarshal(msg.Params, &call)
		rawArgs, ok := call["arguments"].(map[string]any)
		if !ok || rawArgs == nil {
			rawArgs = map[string]any{}
		}
		rawArgs["text"] = "ipc"
		call["arguments"] = rawArgs
		return map[string]any{
			"action": HookActionModify,
			"call":   call,
		}, nil
	case "hook.after_tool":
		if mode != "rewrite" {
			return map[string]any{"action": HookActionContinue}, nil
		}
		var result map[string]any
		_ = json.Unmarshal(msg.Params, &result)
		if rawResult, ok := result["result"].(map[string]any); ok {
			if forLLM, ok := rawResult["for_llm"].(string); ok {
				rawResult["for_llm"] = "ipc:" + forLLM
			}
		}
		return map[string]any{
			"action": HookActionModify,
			"result": result,
		}, nil
	case "hook.approve_tool":
		if mode == "deny" {
			return ApprovalDecision{
				Approved: false,
				Reason:   "blocked by ipc hook",
			}, nil
		}
		return ApprovalDecision{Approved: true}, nil
	default:
		return nil, &processHookRPCError{
			Code:    -32601,
			Message: "method not found",
		}
	}
}
