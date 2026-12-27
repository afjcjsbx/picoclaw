package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/media"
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

// The CLI must configure a media store like the gateway does, otherwise
// load_image fails with "media store not configured" and inline media cannot
// be resolved for the model.
func TestConfigureMediaStoreCreatesUsableStore(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.MediaCleanup.Enabled = true

	store := configureMediaStore(cfg)
	defer store.Stop()

	require.NotNil(t, store)

	imagePath := filepath.Join(t.TempDir(), "image.png")
	require.NoError(t, os.WriteFile(imagePath, []byte("image"), 0o600))

	ref, err := store.Store(imagePath, media.MediaMeta{
		Filename:      "image.png",
		ContentType:   "image/png",
		Source:        "test",
		CleanupPolicy: media.CleanupPolicyForgetOnly,
	}, "cli:test")
	require.NoError(t, err)

	resolved, err := store.Resolve(ref)
	require.NoError(t, err)
	require.Equal(t, imagePath, resolved)
}

func TestInteractiveReadlineConfigHistoryPersistence(t *testing.T) {
	persistent := interactiveReadlineConfig("You: ", true)
	require.NotEmpty(t, persistent.HistoryFile)
	require.Equal(t, 100, persistent.HistoryLimit)

	ephemeral := interactiveReadlineConfig("You: ", false)
	require.Empty(t, ephemeral.HistoryFile)
	require.Equal(t, -1, ephemeral.HistoryLimit)
}
