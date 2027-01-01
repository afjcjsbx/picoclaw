package tools

import (
	"context"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func newWakeWaitExecTool(t *testing.T, cronEnabled bool) *ExecTool {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sleep")
	}
	cfg := &config.Config{}
	cfg.Tools.Exec.EnableDenyPatterns = true
	cfg.Tools.Exec.AllowRemote = true
	cfg.Tools.Cron.Enabled = cronEnabled
	tool, err := NewExecToolWithConfig(t.TempDir(), false, cfg)
	require.NoError(t, err)
	return tool
}

func wakeWaitContext() context.Context {
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")
	return toolshared.WithToolSessionContext(ctx, "main", "agent:main:telegram:chat-1", nil)
}

func TestExecSleepRejectedWhenWakeSessionAvailable(t *testing.T) {
	tool := newWakeWaitExecTool(t, true)
	for _, command := range []string{"sleep 30", "echo before && sleep 1", "(sleep 1)", "/bin/sleep 1"} {
		result := tool.Execute(wakeWaitContext(), map[string]any{
			"action": "run", "command": command,
		})
		require.True(t, result.IsError, "command %q should be rejected", command)
		require.Contains(t, result.ForLLM, "wake_session=true")
		require.Contains(t, result.ForLLM, "cron")
	}
}

func TestExecSleepAllowedOutsideActiveWakeContext(t *testing.T) {
	t.Run("cron disabled", func(t *testing.T) {
		tool := newWakeWaitExecTool(t, false)
		result := tool.Execute(wakeWaitContext(), map[string]any{
			"action": "run", "command": "sleep 0.01",
		})
		require.False(t, result.IsError, result.ForLLM)
	})

	t.Run("no session context", func(t *testing.T) {
		tool := newWakeWaitExecTool(t, true)
		ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")
		result := tool.Execute(ctx, map[string]any{
			"action": "run", "command": "sleep 0.01",
		})
		require.False(t, result.IsError, result.ForLLM)
	})

	t.Run("cron session", func(t *testing.T) {
		tool := newWakeWaitExecTool(t, true)
		ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")
		ctx = toolshared.WithToolSessionContext(ctx, "main", "agent:cron-job-1-run-1", nil)
		result := tool.Execute(ctx, map[string]any{
			"action": "run", "command": "sleep 0.01",
		})
		require.False(t, result.IsError, result.ForLLM)
	})

	t.Run("sleep inside a loop", func(t *testing.T) {
		tool := newWakeWaitExecTool(t, true)
		result := tool.Execute(wakeWaitContext(), map[string]any{
			"action": "run", "command": "for i in 1 2; do sleep 0.01; done",
		})
		require.False(t, result.IsError, result.ForLLM)
	})

	t.Run("scheduled cron command", func(t *testing.T) {
		tool := newWakeWaitExecTool(t, true)
		result := tool.executeScheduled(wakeWaitContext(), map[string]any{
			"action": "run", "command": "sleep 0.01",
		})
		require.False(t, result.IsError, result.ForLLM)
	})
}
