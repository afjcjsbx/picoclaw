package agent

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/afjcjsbx/picoclaw/pkg/tools"
)

// The CLI must enable the same durable exec session store as the gateway.
// Otherwise background commands started by a subagent are only tracked in
// memory and become untracked orphans when the one-shot process exits.
func TestConfigureExecSessionPersistenceCreatesStore(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PICOCLAW_HOME", home)

	configureExecSessionPersistence()

	storePath := tools.ExecSessionStorePath(home)
	info, err := os.Stat(storePath)
	require.NoError(t, err, "exec session store should exist")
	require.True(t, info.IsDir(), "exec session store should be a directory")
	require.Zero(t, info.Mode().Perm()&0o077, "exec session store must not be group/world accessible")
}

func TestInteractiveReadlineConfigHistoryPersistence(t *testing.T) {
	persistent := interactiveReadlineConfig("You: ", true)
	require.NotEmpty(t, persistent.HistoryFile)
	require.Equal(t, 100, persistent.HistoryLimit)

	ephemeral := interactiveReadlineConfig("You: ", false)
	require.Empty(t, ephemeral.HistoryFile)
	require.Equal(t, -1, ephemeral.HistoryLimit)
}
