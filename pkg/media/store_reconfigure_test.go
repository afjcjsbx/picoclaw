package media

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func (s *FileMediaStore) isCleanerRunning() bool {
	s.cleanerMu.Lock()
	defer s.cleanerMu.Unlock()
	return s.cleanerRunning
}

func TestReconfigurePreservesRefs(t *testing.T) {
	dir := t.TempDir()
	store := NewFileMediaStoreWithCleanup(MediaCleanerConfig{
		Enabled:  true,
		MaxAge:   10 * time.Minute,
		Interval: time.Hour,
	})
	store.Start()
	defer store.Stop()

	path := createTempFile(t, dir, "inflight.jpg")
	ref, err := store.Store(path, MediaMeta{Source: "test"}, "scope")
	if err != nil {
		t.Fatalf("Store failed: %v", err)
	}

	store.Reconfigure(MediaCleanerConfig{
		Enabled:  true,
		MaxAge:   5 * time.Minute,
		Interval: 2 * time.Hour,
	})

	resolved, err := store.Resolve(ref)
	if err != nil {
		t.Fatalf("ref should survive Reconfigure: %v", err)
	}
	if resolved != path {
		t.Fatalf("Resolve returned %q, want %q", resolved, path)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file should remain on disk after Reconfigure: %v", err)
	}
}

func TestReconfigureUsesUpdatedMaxAge(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	store := NewFileMediaStoreWithCleanup(MediaCleanerConfig{
		Enabled:  true,
		MaxAge:   time.Hour,
		Interval: time.Hour,
	})
	store.nowFunc = func() time.Time { return now }
	store.Start()
	defer store.Stop()

	path := createTempFile(t, dir, "aging.jpg")
	ref, err := store.Store(path, MediaMeta{Source: "test"}, "scope")
	if err != nil {
		t.Fatalf("Store failed: %v", err)
	}

	now = now.Add(30 * time.Minute)

	store.Reconfigure(MediaCleanerConfig{
		Enabled:  true,
		MaxAge:   10 * time.Minute,
		Interval: time.Hour,
	})

	if removed := store.CleanExpired(); removed != 1 {
		t.Fatalf("expected 1 removed with updated MaxAge, got %d", removed)
	}
	if _, err := store.Resolve(ref); err == nil {
		t.Fatal("expired ref should be unresolvable")
	}
}

func TestReconfigureTogglesCleaner(t *testing.T) {
	store := NewFileMediaStoreWithCleanup(MediaCleanerConfig{
		Enabled:  true,
		MaxAge:   time.Minute,
		Interval: time.Hour,
	})
	store.Start()
	defer store.Stop()

	if !store.isCleanerRunning() {
		t.Fatal("cleaner should be running after Start")
	}

	store.Reconfigure(MediaCleanerConfig{
		Enabled:  false,
		MaxAge:   10 * time.Millisecond,
		Interval: 10 * time.Millisecond,
	})
	if store.isCleanerRunning() {
		t.Fatal("cleaner should stop when reconfigured as disabled")
	}

	dir := t.TempDir()
	path := createTempFile(t, dir, "expire.jpg")
	ref, err := store.Store(path, MediaMeta{Source: "test"}, "scope")
	if err != nil {
		t.Fatalf("Store failed: %v", err)
	}

	time.Sleep(40 * time.Millisecond)
	if _, err := store.Resolve(ref); err != nil {
		t.Fatalf("disabled cleaner must not expire refs: %v", err)
	}

	store.Reconfigure(MediaCleanerConfig{
		Enabled:  true,
		MaxAge:   10 * time.Millisecond,
		Interval: 10 * time.Millisecond,
	})
	if !store.isCleanerRunning() {
		t.Fatal("cleaner should be running after Reconfigure enables it")
	}

	time.Sleep(30 * time.Millisecond)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("re-enabled cleaner did not remove expired file")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := store.Resolve(ref); err == nil {
		t.Fatal("expired ref should be unresolvable after cleanup")
	}
}

func TestStopThenStartRestartsAndStopIsIdempotent(t *testing.T) {
	store := NewFileMediaStoreWithCleanup(MediaCleanerConfig{
		Enabled:  true,
		MaxAge:   time.Minute,
		Interval: time.Hour,
	})

	store.Start()
	if !store.isCleanerRunning() {
		t.Fatal("cleaner should be running after Start")
	}

	store.Stop()
	if store.isCleanerRunning() {
		t.Fatal("cleaner should not be running after Stop")
	}
	store.Stop()

	store.Start()
	if !store.isCleanerRunning() {
		t.Fatal("cleaner should restart after Start following Stop")
	}
	store.Stop()
}

func TestConcurrentReconfigureSafety(t *testing.T) {
	dir := t.TempDir()
	store := NewFileMediaStoreWithCleanup(MediaCleanerConfig{
		Enabled:  true,
		MaxAge:   time.Minute,
		Interval: time.Hour,
	})
	store.Start()
	defer store.Stop()

	var wg sync.WaitGroup
	wg.Add(3)

	go func() {
		defer wg.Done()
		for i := range 50 {
			store.Reconfigure(MediaCleanerConfig{
				Enabled:  i%2 == 0,
				MaxAge:   time.Duration(i+1) * time.Millisecond,
				Interval: time.Hour,
			})
		}
	}()

	go func() {
		defer wg.Done()
		for i := range 50 {
			path := filepath.Join(dir, fmt.Sprintf("concurrent-%d.tmp", i))
			if err := os.WriteFile(path, []byte("test content"), 0o644); err != nil {
				t.Errorf("WriteFile() error = %v", err)
				return
			}
			if ref, err := store.Store(path, MediaMeta{Source: "test"}, "scope"); err == nil {
				_, _ = store.Resolve(ref)
			}
		}
	}()

	go func() {
		defer wg.Done()
		for range 50 {
			store.CleanExpired()
		}
	}()

	wg.Wait()
}
