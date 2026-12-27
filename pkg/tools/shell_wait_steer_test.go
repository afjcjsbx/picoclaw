package tools

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func waitWithSteerSignal(t *testing.T, ready func() <-chan struct{}) (toolshared.ExecResponse, time.Duration) {
	t.Helper()
	tool, ctx, id := startBackgroundSession(t, "sleep 30")
	ctx = toolshared.WithSteerSignal(ctx, ready)

	start := time.Now()
	resp := execResp(t, tool.Execute(ctx, map[string]any{
		"action": "wait", "sessionId": id, "timeout": float64(20),
	}))
	elapsed := time.Since(start)

	// The release must not touch the process.
	status := execResp(t, tool.Execute(ctx, map[string]any{"action": "poll", "sessionId": id}))
	require.Equal(t, "running", status.Status)
	return resp, elapsed
}

func TestShellTool_Wait_ReleasedBySteering(t *testing.T) {
	signal := make(chan struct{})
	time.AfterFunc(100*time.Millisecond, func() { close(signal) })

	resp, elapsed := waitWithSteerSignal(t, func() <-chan struct{} { return signal })

	require.Equal(t, "running", resp.Status)
	require.Contains(t, resp.Note, "Wait released early")
	require.Less(t, elapsed, 5*time.Second)
}

func TestShellTool_Wait_ReturnsAtOnceWhenSteeringAlreadyQueued(t *testing.T) {
	closed := make(chan struct{})
	close(closed)

	resp, elapsed := waitWithSteerSignal(t, func() <-chan struct{} { return closed })

	require.Contains(t, resp.Note, "Wait released early")
	require.Less(t, elapsed, 2*time.Second)
}

func TestShellTool_Wait_IgnoresSteeringSignalAfterExit(t *testing.T) {
	tool, ctx, id := startBackgroundSession(t, "echo finished")
	closed := make(chan struct{})
	close(closed)
	ctx = toolshared.WithSteerSignal(context.WithoutCancel(ctx), func() <-chan struct{} { return closed })

	require.Eventually(t, func() bool {
		return execResp(t, tool.Execute(ctx, map[string]any{"action": "poll", "sessionId": id})).Status == "done"
	}, 5*time.Second, 20*time.Millisecond)

	resp := execResp(t, tool.Execute(ctx, map[string]any{"action": "wait", "sessionId": id}))
	require.Equal(t, "done", resp.Status)
	require.Contains(t, resp.Output, "finished")
	require.Empty(t, resp.Note)
}
