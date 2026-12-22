package goal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStateApply(t *testing.T) {
	judge := func(verdict string) JudgeResult { return JudgeResult{Verdict: verdict, Reason: "why"} }
	fresh := func() *State { return NewState("ship it", time.Unix(10, 0), 3, 0) }

	st := fresh()
	if notice, next := st.Apply(judge(VerdictDone), 20, false, false); st.Status != StatusDone ||
		next || !strings.Contains(notice, "achieved") || st.TurnsUsed != 1 {
		t.Fatalf("done: %+v notice=%q next=%v", st, notice, next)
	}

	st = fresh()
	if notice, next := st.Apply(judge(VerdictContinue), 20, false, false); !st.IsActive() || !next || notice != "" {
		t.Fatalf("continue: %+v notice=%q next=%v", st, notice, next)
	}
	if notice, _ := st.Apply(judge(VerdictContinue), 21, false, true); !strings.Contains(notice, "(2/3)") {
		t.Fatalf("notify notice = %q", notice)
	}
	if _, next := st.Apply(judge(VerdictContinue), 22, false, false); next ||
		st.PauseKind != PauseBudget || st.UpdatedAt != 22 {
		t.Fatalf("budget: %+v next=%v", st, next)
	}

	st = fresh()
	st.Apply(judge(VerdictNeedsUser), 20, false, false)
	if !st.AwaitingBlockerCheck() || st.PauseReason != "why" {
		t.Fatalf("needs_user: %+v", st)
	}
	for range MaxBlockerChecks {
		if _, next := st.Apply(judge(VerdictContinue), 30, true, false); next {
			t.Fatal("blocker check without done must not continue")
		}
	}
	if st.AwaitingBlockerCheck() {
		t.Fatalf("blocker checks not capped: %+v", st)
	}
	st = fresh()
	st.Apply(judge(VerdictNeedsUser), 20, false, false)
	if notice, next := st.Apply(judge(VerdictDone), 30, true, false); !next || !st.IsActive() ||
		st.TurnsUsed != 1 || !strings.Contains(notice, "Blocker cleared") {
		t.Fatalf("blocker cleared: %+v notice=%q next=%v", st, notice, next)
	}

	st = NewState("ship it", time.Unix(10, 0), 100, 0)
	bad := JudgeResult{Verdict: VerdictContinue, ParseFailed: true}
	for range MaxParseFailures {
		st.Apply(bad, 20, false, false)
	}
	if st.PauseKind != PauseJudgeError {
		t.Fatalf("parse failures: %+v", st)
	}
	st.Resume(0)
	if !st.IsActive() || st.TurnsUsed != 0 || st.ParseFailures != 0 || st.Round != 2 {
		t.Fatalf("resume: %+v", st)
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
	path := store.path(key)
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
	if err := os.MkdirAll(filepath.Dir(store.path(key)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.path(key), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(key); err == nil {
		t.Fatal("Load(corrupt) error = nil")
	}
	if err := os.WriteFile(store.path(key), []byte(strings.Repeat("x", MaxStateFileBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(key); err == nil {
		t.Fatal("Load(oversized) error = nil")
	}
}
