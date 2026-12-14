//go:build acp

package acpe2e

import (
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestEOFExitsCleanly(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()

	_ = client.stdin.Close()
	code := client.waitExit(10 * time.Second)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0\nstderr:\n%s", code, client.stderrSnapshot())
	}
	if bad := client.unparsableLines(); len(bad) > 0 {
		t.Fatalf("stdout had non-protocol lines on shutdown: %q", bad)
	}
}

func TestEOFDuringTurnCancels(t *testing.T) {
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		time.Sleep(10 * time.Second)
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
	deadline := time.Now().Add(10 * time.Second)
	for llm.calls.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("model not called")
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = client.stdin.Close()
	code := client.waitExit(15 * time.Second)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0\nstderr:\n%s", code, client.stderrSnapshot())
	}
	select {
	case result := <-promptCh:
		if result.Err != nil {
			t.Fatalf("prompt during shutdown failed: %v", result.Err)
		}
		if reason := client.stopReason(t, result.Response); reason != stopReasonCancelled && reason != "" {
			t.Logf("stopReason during EOF shutdown = %q", reason)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the pending prompt never resolved during shutdown")
	}
}

func TestSIGTERMExitsCleanly(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	client.newSession()

	client.signal(syscall.SIGTERM)
	code := client.waitExit(15 * time.Second)
	if code != 0 {
		t.Fatalf("SIGTERM exit code = %d, want 0\nstderr:\n%s", code, client.stderrSnapshot())
	}
}

func TestSIGINTExitsCleanly(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()

	client.signal(syscall.SIGINT)
	code := client.waitExit(15 * time.Second)
	if code != 0 {
		t.Fatalf("SIGINT exit code = %d, want 0\nstderr:\n%s", code, client.stderrSnapshot())
	}
}

func TestSignalDuringTurnDoesNotHang(t *testing.T) {
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		time.Sleep(10 * time.Second)
		return llmReply{Content: "never", Finish: "stop"}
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
	deadline := time.Now().Add(10 * time.Second)
	for llm.calls.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("model not called")
		}
		time.Sleep(20 * time.Millisecond)
	}

	client.signal(syscall.SIGTERM)
	code := client.waitExit(15 * time.Second)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0\nstderr:\n%s", code, client.stderrSnapshot())
	}
	select {
	case <-promptCh:
	case <-time.After(5 * time.Second):
		t.Fatal("pending prompt did not resolve on SIGTERM")
	}
}

func TestPermissionPendingThenEOFDoesNotHang(t *testing.T) {
	ws := newPermissionWorkspace(t, execToolResponder(unknownCommand, "done"))
	client := startAgent(t, ws, agentOptions{})
	client.setPolicy(answerWith(noAnswer{}))
	client.initialize()
	sessionID := client.newSession()

	promptCh := client.asyncPrompt(sessionID, "ask permission")
	client.waitPermissionRequests(1, 10*time.Second)

	_ = client.stdin.Close()
	code := client.waitExit(15 * time.Second)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 while a permission was pending\nstderr:\n%s",
			code, client.stderrSnapshot())
	}
	select {
	case result := <-promptCh:
		if result.Err != nil {
			t.Fatalf("prompt failed during shutdown: %v", result.Err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pending prompt did not resolve")
	}
	if bad := client.unparsableLines(); len(bad) > 0 {
		t.Fatalf("stdout had non-protocol lines on shutdown: %q", bad)
	}
	if lines := client.stdoutLines(); len(lines) > 0 && strings.Contains(lines[0], "██") {
		t.Fatalf("banner leaked to stdout: %q", lines[0])
	}
}
