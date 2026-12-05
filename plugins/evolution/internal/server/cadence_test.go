package server

import (
	"sync"
	"testing"
	"time"

	"github.com/sipeed/picoclaw/plugins/evolution/internal/evolution"
)

type fakeColdPathRunner struct {
	mu       sync.Mutex
	triggers chan string
	closed   bool
}

func newFakeColdPathRunner() *fakeColdPathRunner {
	return &fakeColdPathRunner{triggers: make(chan string, 16)}
}

func (f *fakeColdPathRunner) Trigger(workspace string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return false
	}
	select {
	case f.triggers <- workspace:
	default:
	}
	return true
}

func (f *fakeColdPathRunner) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

func installFakeRunner(t *testing.T, srv *Server) *fakeColdPathRunner {
	t.Helper()
	fake := newFakeColdPathRunner()
	srv.mu.Lock()
	old := srv.runner
	srv.runner = fake
	srv.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	t.Cleanup(func() { _ = fake.Close() })
	return fake
}

func waitForCadenceTrigger(t *testing.T, runner *fakeColdPathRunner, workspace string) {
	t.Helper()
	select {
	case got := <-runner.triggers:
		if got != workspace {
			t.Fatalf("trigger workspace = %q, want %q", got, workspace)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cold-path trigger")
	}
}

func TestCadenceDue(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	base := evolution.Config{
		ReviewEveryTurns:     10,
		ReviewEveryToolCalls: 10,
		MinIdleMinutes:       15,
		IntervalHours:        24,
	}

	cases := []struct {
		name  string
		cfg   evolution.Config
		state cadenceState
		want  bool
	}{
		{
			name:  "below both thresholds",
			cfg:   base,
			state: cadenceState{TurnsSinceReview: 9, ToolCallsSinceReview: 9},
			want:  false,
		},
		{
			name:  "turn threshold reached",
			cfg:   base,
			state: cadenceState{TurnsSinceReview: 10},
			want:  true,
		},
		{
			name:  "tool threshold reached",
			cfg:   base,
			state: cadenceState{ToolCallsSinceReview: 10},
			want:  true,
		},
		{
			name:  "interval not elapsed",
			cfg:   base,
			state: cadenceState{TurnsSinceReview: 10, LastColdPathAt: now.Add(-time.Hour)},
			want:  false,
		},
		{
			name:  "interval elapsed",
			cfg:   base,
			state: cadenceState{TurnsSinceReview: 10, LastColdPathAt: now.Add(-25 * time.Hour)},
			want:  true,
		},
		{
			name:  "both thresholds disabled means every turn",
			cfg:   evolution.Config{IntervalHours: 0},
			state: cadenceState{},
			want:  true,
		},
		{
			name:  "only turns enabled",
			cfg:   evolution.Config{ReviewEveryTurns: 2},
			state: cadenceState{TurnsSinceReview: 1},
			want:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cadenceDue(tc.cfg, &tc.state, now); got != tc.want {
				t.Fatalf("cadenceDue = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRecordCadenceTurnTriggersAfterThreshold(t *testing.T) {
	srv := New(Options{DataDir: t.TempDir(), Config: evolution.DefaultConfig()})
	defer srv.Close()

	if err := srv.Configure(map[string]string{
		"mode":                    "draft",
		"cold_path_trigger":       "after_turn",
		"review_every_turns":      "3",
		"review_every_tool_calls": "0",
		"min_idle_minutes":        "0",
		"interval_hours":          "0",
	}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	runner := installFakeRunner(t, srv)

	for i := 0; i < 2; i++ {
		srv.recordCadenceTurn("/tmp/ws", 0)
	}
	select {
	case got := <-runner.triggers:
		t.Fatalf("unexpected early trigger for %q", got)
	case <-time.After(50 * time.Millisecond):
	}

	srv.recordCadenceTurn("/tmp/ws", 0)
	waitForCadenceTrigger(t, runner, "/tmp/ws")

	state := srv.loadCadenceState("/tmp/ws")
	if state.TurnsSinceReview != 0 || state.ToolCallsSinceReview != 0 {
		t.Fatalf("counters were not reset: %+v", state)
	}
	if state.LastColdPathAt.IsZero() {
		t.Fatal("LastColdPathAt was not set")
	}
}

func TestRecordCadenceTurnCountsToolCalls(t *testing.T) {
	srv := New(Options{DataDir: t.TempDir(), Config: evolution.DefaultConfig()})
	defer srv.Close()

	if err := srv.Configure(map[string]string{
		"mode":                    "draft",
		"cold_path_trigger":       "after_turn",
		"review_every_turns":      "0",
		"review_every_tool_calls": "5",
		"min_idle_minutes":        "0",
		"interval_hours":          "0",
	}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	runner := installFakeRunner(t, srv)

	srv.recordCadenceTurn("/tmp/ws", 2)
	srv.recordCadenceTurn("/tmp/ws", 2)
	select {
	case <-runner.triggers:
		t.Fatal("unexpected early trigger")
	case <-time.After(50 * time.Millisecond):
	}
	srv.recordCadenceTurn("/tmp/ws", 1)
	waitForCadenceTrigger(t, runner, "/tmp/ws")
}

func TestRecordCadenceTurnRespectsInterval(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	srv := New(Options{
		DataDir: t.TempDir(),
		Config:  evolution.DefaultConfig(),
		Now:     func() time.Time { return now },
	})
	defer srv.Close()

	if err := srv.Configure(map[string]string{
		"mode":                    "draft",
		"cold_path_trigger":       "after_turn",
		"review_every_turns":      "1",
		"review_every_tool_calls": "0",
		"min_idle_minutes":        "0",
		"interval_hours":          "24",
	}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	runner := installFakeRunner(t, srv)

	srv.recordCadenceTurn("/tmp/ws", 0)
	waitForCadenceTrigger(t, runner, "/tmp/ws")

	srv.recordCadenceTurn("/tmp/ws", 0)
	select {
	case <-runner.triggers:
		t.Fatal("triggered again inside the minimum interval")
	case <-time.After(50 * time.Millisecond):
	}

	now = now.Add(25 * time.Hour)
	srv.recordCadenceTurn("/tmp/ws", 0)
	waitForCadenceTrigger(t, runner, "/tmp/ws")
}

func TestFireCadenceWaitsForIdleWindow(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	srv := New(Options{
		DataDir: t.TempDir(),
		Config:  evolution.DefaultConfig(),
		Now:     func() time.Time { return now },
	})
	defer srv.Close()

	if err := srv.Configure(map[string]string{
		"mode":                    "draft",
		"cold_path_trigger":       "after_turn",
		"review_every_turns":      "1",
		"review_every_tool_calls": "0",
		"min_idle_minutes":        "10",
		"interval_hours":          "0",
	}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	runner := installFakeRunner(t, srv)

	srv.recordCadenceTurn("/tmp/ws", 0)
	srv.fireCadence("/tmp/ws")
	select {
	case <-runner.triggers:
		t.Fatal("triggered before the idle window elapsed")
	case <-time.After(50 * time.Millisecond):
	}

	now = now.Add(11 * time.Minute)
	srv.fireCadence("/tmp/ws")
	waitForCadenceTrigger(t, runner, "/tmp/ws")
}

func TestCadenceStatePersists(t *testing.T) {
	dataDir := t.TempDir()
	first := New(Options{DataDir: dataDir, Config: evolution.DefaultConfig()})
	first.saveCadenceState("/tmp/ws", &cadenceState{
		TurnsSinceReview:     4,
		ToolCallsSinceReview: 9,
		LastColdPathAt:       time.Unix(1_700_000_000, 0).UTC(),
	})
	first.Close()

	second := New(Options{DataDir: dataDir, Config: evolution.DefaultConfig()})
	defer second.Close()
	state := second.loadCadenceState("/tmp/ws")
	if state.TurnsSinceReview != 4 || state.ToolCallsSinceReview != 9 {
		t.Fatalf("state = %+v", state)
	}
	if state.LastColdPathAt.Unix() != 1_700_000_000 {
		t.Fatalf("LastColdPathAt = %v", state.LastColdPathAt)
	}
}
