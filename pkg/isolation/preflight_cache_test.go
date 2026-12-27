package isolation

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestPreflightCacheInvalidatedByConfigure(t *testing.T) {
	t.Setenv(config.EnvHome, filepath.Join(t.TempDir(), "home"))
	t.Cleanup(func() { Configure(config.DefaultConfig()) })

	base := config.DefaultConfig()

	bad := *base
	bad.Isolation.Enabled = true
	bad.Isolation.ExposePaths = []config.ExposePath{
		{Source: "/tmp/a", Target: "/tmp/dup", Mode: "ro"},
		{Source: "/tmp/b", Target: "/tmp/dup", Mode: "ro"},
	}
	Configure(&bad)
	if err := preflightCached(); err == nil {
		t.Fatal("expected duplicate expose_path target to fail preflight")
	}
	// Same generation: the cached error is returned without recompute.
	if err := preflightCached(); err == nil {
		t.Fatal("expected cached preflight error")
	}

	good := *base
	good.Isolation.Enabled = true
	good.Isolation.ExposePaths = nil
	Configure(&good)
	if err := preflightCached(); err != nil {
		t.Fatalf("expected success after Configure invalidated the cache: %v", err)
	}
}

// A failed preflight is reused briefly, then probed again, so an environment
// that recovers (for example a Docker daemon that was still starting) does not
// stay failed until the next Configure call.
func TestPreflightCacheRetriesFailureAfterWindow(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// MkdirAll under a regular file fails, so preflight cannot prepare the root.
	t.Setenv(config.EnvHome, filepath.Join(blocker, "home"))
	t.Cleanup(func() { Configure(config.DefaultConfig()) })

	cfg := config.DefaultConfig()
	cfg.Isolation.Enabled = true
	Configure(cfg)
	if err := preflightCached(); err == nil {
		t.Fatal("expected preflight to fail while the instance root is unusable")
	}

	t.Setenv(config.EnvHome, filepath.Join(t.TempDir(), "home"))
	if err := preflightCached(); err == nil {
		t.Fatal("expected the failure to be reused inside the retry window")
	}

	preflightMu.Lock()
	preflightCache.at = preflightCache.at.Add(-2 * preflightRetryAfter)
	preflightMu.Unlock()
	if err := preflightCached(); err != nil {
		t.Fatalf("expected preflight to be retried and succeed after the window: %v", err)
	}
}
