package tools

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func runAsyncBackground(
	t *testing.T,
	args map[string]any,
) (*ExecTool, context.Context, toolshared.ExecResponse, chan *toolshared.ToolResult) {
	t.Helper()
	tool, err := newTestExecTool("", false)
	require.NoError(t, err)
	sm := NewSessionManager()
	t.Cleanup(sm.Stop)
	tool.sessionManager = sm

	ctx := toolshared.WithToolContext(context.Background(), "cli", "test")
	done := make(chan *toolshared.ToolResult, 1)
	args["action"] = "run"
	args["background"] = true
	result := tool.ExecuteAsync(ctx, args, func(_ context.Context, r *toolshared.ToolResult) { done <- r })
	require.False(t, result.IsError, result.ForLLM)

	var started toolshared.ExecResponse
	require.NoError(t, json.Unmarshal([]byte(result.ForLLM), &started))
	return tool, ctx, started, done
}

func TestShellTool_BackgroundNotifiesByDefault(t *testing.T) {
	_, _, started, done := runAsyncBackground(t, map[string]any{"command": "sh -c 'sleep 0.1; echo auto-done'"})
	require.Equal(t, notifyEnabledNote, started.Note)

	select {
	case result := <-done:
		require.Contains(t, result.ForLLM, "auto-done")
	case <-time.After(3 * time.Second):
		t.Fatal("completion notification did not arrive")
	}
}

func TestShellTool_BackgroundNotifyFalseStaysSilent(t *testing.T) {
	_, _, started, done := runAsyncBackground(t, map[string]any{
		"command": "sh -c 'sleep 0.1; echo quiet'",
		"notify":  false,
	})
	require.Contains(t, started.Note, "No completion notification")

	select {
	case <-done:
		t.Fatal("notify=false must not send a completion message")
	case <-time.After(500 * time.Millisecond):
	}
}

// A wait that returns the final output already gave the model the result, so
// the notice would only repeat it and cost another turn.
func TestShellTool_NoNoticeAfterWaitReturnsResult(t *testing.T) {
	tool, ctx, started, done := runAsyncBackground(t, map[string]any{"command": "sh -c 'sleep 0.2; echo waited'"})

	resp := execResp(t, tool.Execute(ctx, map[string]any{
		"action": "wait", "sessionId": started.SessionID, "timeout": float64(10),
	}))
	require.Equal(t, "done", resp.Status)
	require.Contains(t, resp.Output, "waited")

	select {
	case <-done:
		t.Fatal("a completion notice repeated the result the wait returned")
	case <-time.After(500 * time.Millisecond):
	}
}

// A wait that gives up before the exit leaves the result to the notice.
func TestShellTool_NoticeStillSentAfterShortWait(t *testing.T) {
	tool, ctx, started, done := runAsyncBackground(t, map[string]any{"command": "sh -c 'sleep 1.5; echo late'"})

	resp := execResp(t, tool.Execute(ctx, map[string]any{
		"action": "wait", "sessionId": started.SessionID, "timeout": float64(1),
	}))
	require.Equal(t, "running", resp.Status)

	select {
	case result := <-done:
		require.Contains(t, result.ForLLM, "late")
	case <-time.After(5 * time.Second):
		t.Fatal("completion notification did not arrive")
	}
}

func TestShellTool_NotifyTrueStillRejectedOnForeground(t *testing.T) {
	tool, err := newTestExecTool("", false)
	require.NoError(t, err)
	ctx := toolshared.WithToolContext(context.Background(), "cli", "test")

	result := tool.Execute(ctx, map[string]any{"action": "run", "command": "echo hi", "notify": true})
	require.True(t, result.IsError)
	require.Contains(t, result.ForLLM, "notify is only supported")

	plain := tool.Execute(ctx, map[string]any{"action": "run", "command": "echo hi"})
	require.False(t, plain.IsError, plain.ForLLM)
}
