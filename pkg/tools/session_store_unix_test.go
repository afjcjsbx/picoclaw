//go:build !windows

package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestExecBackgroundSessionPersistsOutputAcrossRestart(t *testing.T) {
	storeDir := t.TempDir()
	sm := newStoreManager(t, storeDir)

	tool, err := newTestExecTool(t.TempDir(), false)
	require.NoError(t, err)
	tool.sessionManager = sm
	ctx := toolshared.WithToolContext(context.Background(), "cli", "test")

	result := tool.Execute(ctx, map[string]any{
		"action": "run", "command": "printf persisted; sleep 30", "background": true,
	})
	require.False(t, result.IsError, result.ForLLM)

	var started toolshared.ExecResponse
	require.NoError(t, json.Unmarshal([]byte(result.ForLLM), &started))
	require.NotEmpty(t, started.SessionID)

	var live *ProcessSession
	require.Eventually(t, func() bool {
		session, getErr := sm.Get(started.SessionID)
		if getErr != nil || !strings.Contains(session.Read(), "persisted") {
			return false
		}
		live = session
		return true
	}, 3*time.Second, 20*time.Millisecond)

	// Load the journal with a fresh manager while the command is still running,
	// exactly as a restarted gateway would. The session must not be reported as
	// completed.
	restarted := newStoreManager(t, storeDir)
	restored, err := restarted.Get(started.SessionID)
	require.NoError(t, err)
	require.True(t, restored.IsInterrupted())
	require.True(t, restored.IsDone())
	require.Contains(t, restored.Read(), "persisted")
	require.Nil(t, sessionExitCode(restored))

	// Stop the original command and remove the test journal.
	require.NoError(t, live.Kill())
	restarted.Remove(started.SessionID)
}
