package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestExecUnknownSessionReportsUnknownOutcome(t *testing.T) {
	tool, err := newTestExecTool(t.TempDir(), false)
	require.NoError(t, err)
	ctx := toolshared.WithToolContext(context.Background(), "cli", "test")

	const sessionID = "no-such-session"
	actions := []map[string]any{
		{"action": "poll", "sessionId": sessionID},
		{"action": "wait", "sessionId": sessionID, "timeout": float64(1)},
		{"action": "read", "sessionId": sessionID},
		{"action": "write", "sessionId": sessionID, "data": "x"},
		{"action": "kill", "sessionId": sessionID},
		{"action": "send-keys", "sessionId": sessionID, "keys": "enter"},
	}

	for _, args := range actions {
		result := tool.Execute(ctx, args)
		require.True(t, result.IsError, "%v: %s", args["action"], result.ForLLM)
		require.Contains(t, result.ForLLM, "session not found: "+sessionID)
		require.Contains(t, result.ForLLM, `"status":"unknown"`, args["action"])
		require.Contains(t, result.ForLLM, `"reason":"session_lost"`, args["action"])
		require.Contains(t, result.ForLLM, "not evidence that the process finished successfully", args["action"])
		require.True(t, strings.Contains(result.ForUser, "outcome is unknown"), args["action"])
		require.Contains(t, result.ForUser, "not restarted automatically", args["action"])
	}
}
