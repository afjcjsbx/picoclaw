package goal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStateCodecAndNormalize(t *testing.T) {
	now := time.Unix(1700000000, 0)
	st := NewState("  ship it  ", now, 0, 3)
	if st.Goal != "ship it" || st.Status != StatusActive || st.MaxTurns != DefaultMaxTurns || st.Round != 4 {
		t.Fatalf("state = %+v", st)
	}
	st.Status = StatusPaused
	st.PauseKind = PauseBudget
	st.PauseReason = strings.Repeat("x", MaxReasonChars+10)
	st.BlockerChecks = 2
	data, err := MarshalState(st)
	if err != nil {
		t.Fatalf("MarshalState() error = %v", err)
	}
	got, err := UnmarshalState(data)
	if err != nil {
		t.Fatalf("UnmarshalState() error = %v", err)
	}
	if got.Version != StateVersion || got.Goal != "ship it" || got.MaxTurns != DefaultMaxTurns {
		t.Fatalf("round-trip = %+v", got)
	}
	if len(got.PauseReason) > MaxReasonChars {
		t.Fatalf("pause reason not bounded: %d", len(got.PauseReason))
	}
	if !got.SameGeneration(st) {
		t.Fatalf("same generation = false")
	}
	other := *got
	other.Round++
	if got.SameGeneration(&other) {
		t.Fatalf("different round should not match")
	}
}

func TestFileStoreRoundTrip(t *testing.T) {
	ws := t.TempDir()
	store := NewFileStore(ws, true)
	key := "agent:main:test:chat"
	if store.Has(key) {
		t.Fatal("Has() = true for missing file")
	}
	st := NewState("do the thing", time.Unix(10, 0), 5, 0)
	if err := store.Save(key, st); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	if !store.Has(key) {
		t.Fatal("Has() = false after save")
	}
	path := store.Path(key)
	if filepath.Dir(path) != filepath.Join(ws, "state", "goals") {
		t.Fatalf("path = %q", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %o, want 600", info.Mode().Perm())
	}
	loaded, err := store.Load(key)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if loaded == nil || loaded.Goal != "do the thing" || loaded.MaxTurns != 5 {
		t.Fatalf("loaded = %+v", loaded)
	}
	if err := store.Delete(key); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if store.Has(key) {
		t.Fatal("Has() = true after delete")
	}
	if loaded, err := store.Load(key); err != nil || loaded != nil {
		t.Fatalf("Load() after delete = %+v, %v", loaded, err)
	}
}

func TestFileStoreRejectsCorruptAndOversized(t *testing.T) {
	ws := t.TempDir()
	store := NewFileStore(ws, false)
	key := "s1"
	if err := os.MkdirAll(filepath.Dir(store.Path(key)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.Path(key), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(key); err == nil {
		t.Fatal("Load(corrupt) error = nil")
	}
	if err := os.WriteFile(store.Path(key), []byte(strings.Repeat("x", MaxStateFileBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(key); err == nil {
		t.Fatal("Load(oversized) error = nil")
	}
}
