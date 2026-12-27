package gateway

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/media"
)

func TestEnsureMediaStoreReusesStoreAcrossReload(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.MediaCleanup.Enabled = true
	cfg.Tools.MediaCleanup.MaxAge = 10
	cfg.Tools.MediaCleanup.Interval = 1

	runningServices := &services{}
	ensureMediaStore(runningServices, cfg)

	store, ok := runningServices.MediaStore.(*media.FileMediaStore)
	if !ok || store == nil {
		t.Fatalf("MediaStore = %T, want *media.FileMediaStore", runningServices.MediaStore)
	}
	defer store.Stop()

	dir := t.TempDir()
	path := filepath.Join(dir, "inflight.jpg")
	if err := os.WriteFile(path, []byte("media"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	ref, err := store.Store(path, media.MediaMeta{Source: "test"}, "scope")
	if err != nil {
		t.Fatalf("Store() error = %v", err)
	}

	reloadedCfg := config.DefaultConfig()
	reloadedCfg.Tools.MediaCleanup.Enabled = true
	reloadedCfg.Tools.MediaCleanup.MaxAge = 20
	reloadedCfg.Tools.MediaCleanup.Interval = 2

	ensureMediaStore(runningServices, reloadedCfg)

	reused, ok := runningServices.MediaStore.(*media.FileMediaStore)
	if !ok || reused == nil {
		t.Fatalf("MediaStore after reload = %T, want *media.FileMediaStore", runningServices.MediaStore)
	}
	if reused != store {
		t.Fatalf("media store was replaced on reload: got %p, want %p", reused, store)
	}
	resolved, err := reused.Resolve(ref)
	if err != nil {
		t.Fatalf("ref should remain resolvable after reload: %v", err)
	}
	if resolved != path {
		t.Fatalf("Resolve() = %q, want %q", resolved, path)
	}
}

func TestStopAndCleanupServicesKeepsMediaStoreRunningOnReload(t *testing.T) {
	store := media.NewFileMediaStoreWithCleanup(media.MediaCleanerConfig{
		Enabled:  true,
		MaxAge:   200 * time.Millisecond,
		Interval: 20 * time.Millisecond,
	})
	store.Start()

	dir := t.TempDir()
	path := filepath.Join(dir, "expiring.jpg")
	if err := os.WriteFile(path, []byte("media"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if _, err := store.Store(path, media.MediaMeta{Source: "test"}, "scope"); err != nil {
		t.Fatalf("Store() error = %v", err)
	}

	runningServices := &services{MediaStore: store}
	stopAndCleanupServices(runningServices, time.Second, true)

	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			store.Stop()
			t.Fatal("media cleaner was stopped by reload; expired file was not removed")
		}
		time.Sleep(20 * time.Millisecond)
	}

	stopAndCleanupServices(runningServices, time.Second, false)
}
