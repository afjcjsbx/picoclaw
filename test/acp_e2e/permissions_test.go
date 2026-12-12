//go:build acp

package acpe2e

import (
	"strings"
	"testing"
	"time"
)

const unknownCommand = "picoclaw-acp-unknown-command --version"

func execToolResponder(command, final string) func(llmRequest) llmReply {
	return func(req llmRequest) llmReply {
		if req.toolRepliesSeen() {
			return llmReply{Content: final, Finish: "stop"}
		}
		return llmReply{Finish: "tool_calls", ToolCalls: []toolCall{{
			ID: "call-exec-1", Name: "exec", Arguments: map[string]any{"action": "run", "command": command},
		}}}
	}
}

func newPermissionWorkspace(t *testing.T, respond func(llmRequest) llmReply) *workspace {
	t.Helper()
	llm := newFakeLLM(t, respond)
	return newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
}

func TestPermissionAllowOnce(t *testing.T) {
	ws := newPermissionWorkspace(t, execToolResponder(unknownCommand, "done"))
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	// The default harness policy answers allow-once.
	assertNoError(t, client.prompt(sessionID, "run the unknown command"))
	requests := client.waitPermissionRequests(1, 5*time.Second)
	request := requests[0]

	if request.SessionID != sessionID {
		t.Errorf("permission sessionId = %q, want %q", request.SessionID, sessionID)
	}
	if request.ToolCall.ToolCallID != "call-exec-1" {
		t.Errorf("toolCallId = %q, want call-exec-1", request.ToolCall.ToolCallID)
	}
	if request.ToolCall.Kind != "execute" {
		t.Errorf("kind = %q, want execute", request.ToolCall.Kind)
	}
	if !strings.Contains(request.ToolCall.Title, "picoclaw-acp-unknown-command") {
		t.Errorf("title = %q, want the command", request.ToolCall.Title)
	}
	if got := request.ToolCall.RawInput["command"]; got != unknownCommand {
		t.Errorf("rawInput.command = %v, want %q", got, unknownCommand)
	}
	wantOptions := []string{"allow-once", "allow-always", "reject-once", "reject-always"}
	if len(request.Options) != len(wantOptions) {
		t.Fatalf("options = %+v, want %v", request.Options, wantOptions)
	}
	for i, want := range wantOptions {
		if request.Options[i].OptionID != want {
			t.Errorf("option[%d] = %q, want %q", i, request.Options[i].OptionID, want)
		}
	}

	// Allow-once must actually run the command: the shell reports 127 for the
	// missing binary instead of an approval denial.
	assertToolStatus(t, client, sessionID, "call-exec-1", "failed", "exitCode")
	if strings.Contains(strings.ToLower(toolOutputFor(client, sessionID, "call-exec-1")), "denied") {
		t.Fatalf("allow-once was not honored: %s", toolOutputFor(client, sessionID, "call-exec-1"))
	}
}

func toolOutputFor(client *acpClient, sessionID, toolCallID string) string {
	for _, update := range client.updates(sessionID) {
		if update["sessionUpdate"] != "tool_call_update" || update["toolCallId"] != toolCallID {
			continue
		}
		output, _ := update["rawOutput"].(string)
		return output
	}
	return ""
}

func TestPermissionRejectOnce(t *testing.T) {
	ws := newPermissionWorkspace(t, execToolResponder(unknownCommand, "done"))
	client := startAgent(t, ws, agentOptions{})
	client.setPolicy(answerWith(permissionOutcome("reject-once")))
	client.initialize()
	sessionID := client.newSession()

	assertNoError(t, client.prompt(sessionID, "run the unknown command"))
	assertToolStatus(t, client, sessionID, "call-exec-1", "failed", "rejected")
	output := strings.ToLower(toolOutputFor(client, sessionID, "call-exec-1"))
	if !strings.Contains(output, "denied") && !strings.Contains(output, "reject") {
		t.Fatalf("rejection was not reported: %s", output)
	}
	if strings.Contains(output, "exitCode") {
		t.Fatalf("a rejected command was executed: %s", output)
	}
}

func TestPermissionAllowAlwaysIsRemembered(t *testing.T) {
	ws := newPermissionWorkspace(t, func(req llmRequest) llmReply {
		if req.toolRepliesSeen() {
			return llmReply{Content: "done", Finish: "stop"}
		}
		return llmReply{Finish: "tool_calls", ToolCalls: []toolCall{{
			ID: "call-exec-1", Name: "exec", Arguments: map[string]any{"action": "run", "command": unknownCommand},
		}}}
	})
	client := startAgent(t, ws, agentOptions{})
	client.setPolicy(answerWith(permissionOutcome("allow-always")))
	client.initialize()
	sessionID := client.newSession()

	assertNoError(t, client.prompt(sessionID, "first"))
	client.waitPermissionRequests(1, 5*time.Second)

	assertNoError(t, client.prompt(sessionID, "second"))
	time.Sleep(500 * time.Millisecond)
	if got := len(client.permissionRequests()); got != 1 {
		t.Fatalf("allow-always asked again: %d permission requests", got)
	}
}

func TestPermissionRejectAlwaysIsRemembered(t *testing.T) {
	ws := newPermissionWorkspace(t, execToolResponder(unknownCommand, "done"))
	client := startAgent(t, ws, agentOptions{})
	client.setPolicy(answerWith(permissionOutcome("reject-always")))
	client.initialize()
	sessionID := client.newSession()

	assertNoError(t, client.prompt(sessionID, "first"))
	client.waitPermissionRequests(1, 5*time.Second)
	assertNoError(t, client.prompt(sessionID, "second"))
	time.Sleep(500 * time.Millisecond)
	if got := len(client.permissionRequests()); got != 1 {
		t.Fatalf("reject-always asked again: %d permission requests", got)
	}
}

func TestPermissionUnknownOptionDenies(t *testing.T) {
	ws := newPermissionWorkspace(t, execToolResponder(unknownCommand, "done"))
	client := startAgent(t, ws, agentOptions{})
	client.setPolicy(answerWith(permissionOutcome("bogus-option")))
	client.initialize()
	sessionID := client.newSession()

	assertNoError(t, client.prompt(sessionID, "run"))
	output := strings.ToLower(toolOutputFor(client, sessionID, "call-exec-1"))
	if !strings.Contains(output, "denied") {
		t.Fatalf("unknown option did not deny: %s", output)
	}
	if strings.Contains(output, "exitCode") {
		t.Fatalf("unknown option executed the command: %s", output)
	}
}

func TestPermissionMalformedResponseDenies(t *testing.T) {
	ws := newPermissionWorkspace(t, execToolResponder(unknownCommand, "done"))
	client := startAgent(t, ws, agentOptions{})
	client.setPolicy(answerWith(map[string]any{"unexpected": true}))
	client.initialize()
	sessionID := client.newSession()

	assertNoError(t, client.prompt(sessionID, "run"))
	output := strings.ToLower(toolOutputFor(client, sessionID, "call-exec-1"))
	if !strings.Contains(output, "denied") {
		t.Fatalf("malformed permission response did not deny: %s", output)
	}
}

func TestPermissionCancelledOutcomeDenies(t *testing.T) {
	ws := newPermissionWorkspace(t, execToolResponder(unknownCommand, "done"))
	client := startAgent(t, ws, agentOptions{})
	client.setPolicy(answerWith(map[string]any{"outcome": map[string]any{"outcome": permissionOutcomeCancelled}}))
	client.initialize()
	sessionID := client.newSession()

	assertNoError(t, client.prompt(sessionID, "run"))
	output := strings.ToLower(toolOutputFor(client, sessionID, "call-exec-1"))
	if !strings.Contains(output, "denied") {
		t.Fatalf("canceled permission did not deny: %s", output)
	}
}

func TestCancelWhilePermissionPending(t *testing.T) {
	ws := newPermissionWorkspace(t, execToolResponder(unknownCommand, "done"))
	client := startAgent(t, ws, agentOptions{})
	client.setPolicy(answerWith(noAnswer{}))
	client.initialize()
	sessionID := client.newSession()

	promptCh := client.asyncPrompt(sessionID, "run the unknown command")
	client.waitPermissionRequests(1, 10*time.Second)

	client.notify("session/cancel", map[string]any{"sessionId": sessionID})

	select {
	case result := <-promptCh:
		if result.Err != nil {
			t.Fatalf("prompt failed: %v", result.Err)
		}
		if reason := client.stopReason(t, result.Response); reason != stopReasonCancelled {
			t.Fatalf("stopReason = %q, want canceled", reason)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("prompt did not return after canceling a pending permission")
	}

	// A late permission response must be ignored without breaking the runtime.
	client.respondPermission(0, "allow-once")
	time.Sleep(300 * time.Millisecond)

	// The runtime must remain usable and the permission must not be remembered.
	client.setPolicy(nil)
	assertNoError(t, client.prompt(sessionID, "after cancel"))
}

func TestPermissionRequestRedactsSecrets(t *testing.T) {
	command := "picoclaw-acp-unknown --api-key sk-live-abcdef1234567890"
	ws := newPermissionWorkspace(t, execToolResponder(command, "done"))
	client := startAgent(t, ws, agentOptions{})
	client.setPolicy(answerWith(permissionOutcome("reject-once")))
	client.initialize()
	sessionID := client.newSession()

	assertNoError(t, client.prompt(sessionID, "run with a secret"))
	requests := client.waitPermissionRequests(1, 10*time.Second)
	request := requests[0]
	if strings.Contains(request.ToolCall.Title, "sk-live-abcdef1234567890") {
		t.Fatalf("permission title leaked the secret: %q", request.ToolCall.Title)
	}
	if got, _ := request.ToolCall.RawInput["command"].(string); strings.Contains(got, "sk-live-abcdef1234567890") {
		t.Fatalf("permission rawInput leaked the secret: %q", got)
	}
}

// TestBuildModeSafeCommandDoesNotAsk pins that the approval broker is only
// involved when the exec policy classifies the command as unknown.
func TestBuildModeSafeCommandDoesNotAsk(t *testing.T) {
	ws := newPermissionWorkspace(t, execToolResponder("ls", "done"))
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	assertNoError(t, client.prompt(sessionID, "list files"))
	time.Sleep(300 * time.Millisecond)
	if got := len(client.permissionRequests()); got != 0 {
		t.Fatalf("a known-safe command asked for permission: %+v", client.permissionRequests())
	}
	if !strings.Contains(toolOutputFor(client, sessionID, "call-exec-1"), "exitCode") {
		t.Fatalf("ls did not run: %s", toolOutputFor(client, sessionID, "call-exec-1"))
	}
}

// TestKnownRiskCommandRequiresApproval pins that a known but risky command
// (an interpreter that can run arbitrary code) reaches the ACP permission
// round-trip instead of running silently.
func TestKnownRiskCommandRequiresApproval(t *testing.T) {
	ws := newPermissionWorkspace(t, execToolResponder(`python3 -c "print(1)"`, "done"))
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	assertNoError(t, client.prompt(sessionID, "run python"))
	requests := client.waitPermissionRequests(1, 10*time.Second)
	if !strings.Contains(requests[0].ToolCall.Title, "python3") {
		t.Fatalf("permission title = %q, want the command", requests[0].ToolCall.Title)
	}
	output := toolOutputFor(client, sessionID, "call-exec-1")
	if strings.Contains(strings.ToLower(output), "denied") {
		t.Fatalf("allow-once was not honored: %s", output)
	}
	if !strings.Contains(output, `"exitCode":0`) {
		t.Fatalf("python command did not run: %s", output)
	}
}
