package agent

import (
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestEvolutionCadenceDue(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	base := config.EvolutionConfig{
		ReviewEveryTurns:     10,
		ReviewEveryToolCalls: 10,
		MinIdleMinutes:       15,
		IntervalHours:        24,
	}

	cases := []struct {
		name  string
		cfg   config.EvolutionConfig
		state evolutionCadenceState
		want  bool
	}{
		{
			name:  "below both thresholds",
			cfg:   base,
			state: evolutionCadenceState{TurnsSinceReview: 9, ToolCallsSinceReview: 9},
			want:  false,
		},
		{
			name:  "turn threshold reached",
			cfg:   base,
			state: evolutionCadenceState{TurnsSinceReview: 10},
			want:  true,
		},
		{
			name:  "tool threshold reached",
			cfg:   base,
			state: evolutionCadenceState{ToolCallsSinceReview: 10},
			want:  true,
		},
		{
			name:  "interval not elapsed",
			cfg:   base,
			state: evolutionCadenceState{TurnsSinceReview: 10, LastColdPathAt: now.Add(-time.Hour)},
			want:  false,
		},
		{
			name:  "interval elapsed",
			cfg:   base,
			state: evolutionCadenceState{TurnsSinceReview: 10, LastColdPathAt: now.Add(-25 * time.Hour)},
			want:  true,
		},
		{
			name:  "both thresholds disabled means every turn",
			cfg:   config.EvolutionConfig{},
			state: evolutionCadenceState{},
			want:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := evolutionCadenceDue(tc.cfg, &tc.state, now); got != tc.want {
				t.Fatalf("evolutionCadenceDue = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestEvolutionCadenceTriggersAfterTurns(t *testing.T) {
	workspace := t.TempDir()
	triggers := make(chan string, 8)
	cfg := config.EvolutionConfig{
		ReviewEveryTurns:     3,
		ReviewEveryToolCalls: 0,
		MinIdleMinutes:       0,
		IntervalHours:        0,
	}
	cadence := newEvolutionCadence(cfg, func(workspace string) {
		triggers <- workspace
	}, nil)
	defer cadence.Close()

	for i := 0; i < 2; i++ {
		cadence.RecordTurn(workspace, 0)
	}
	select {
	case got := <-triggers:
		t.Fatalf("unexpected early trigger for %q", got)
	case <-time.After(50 * time.Millisecond):
	}

	cadence.RecordTurn(workspace, 0)
	select {
	case got := <-triggers:
		if got != workspace {
			t.Fatalf("trigger workspace = %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cadence trigger")
	}
}

func TestEvolutionCadenceRespectsInterval(t *testing.T) {
	workspace := t.TempDir()
	now := time.Unix(1_700_000_000, 0).UTC()
	triggers := make(chan string, 8)
	cfg := config.EvolutionConfig{
		ReviewEveryTurns:     1,
		ReviewEveryToolCalls: 0,
		MinIdleMinutes:       0,
		IntervalHours:        24,
	}
	cadence := newEvolutionCadence(cfg, func(workspace string) {
		triggers <- workspace
	}, func() time.Time { return now })
	defer cadence.Close()

	cadence.RecordTurn(workspace, 0)
	select {
	case <-triggers:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first trigger")
	}

	cadence.RecordTurn(workspace, 0)
	select {
	case <-triggers:
		t.Fatal("triggered again inside the minimum interval")
	case <-time.After(50 * time.Millisecond):
	}

	now = now.Add(25 * time.Hour)
	cadence.RecordTurn(workspace, 0)
	select {
	case <-triggers:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for trigger after interval")
	}
}

func TestEvolutionCadenceWaitsForIdle(t *testing.T) {
	workspace := t.TempDir()
	now := time.Unix(1_700_000_000, 0).UTC()
	triggers := make(chan string, 8)
	cfg := config.EvolutionConfig{
		ReviewEveryTurns:     1,
		ReviewEveryToolCalls: 0,
		MinIdleMinutes:       10,
		IntervalHours:        0,
	}
	cadence := newEvolutionCadence(cfg, func(workspace string) {
		triggers <- workspace
	}, func() time.Time { return now })
	defer cadence.Close()

	cadence.RecordTurn(workspace, 0)
	cadence.fire(workspace)
	select {
	case <-triggers:
		t.Fatal("triggered before the idle window elapsed")
	case <-time.After(50 * time.Millisecond):
	}

	now = now.Add(11 * time.Minute)
	cadence.fire(workspace)
	select {
	case <-triggers:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for trigger after idle")
	}
}

func TestEvolutionCadenceStatePersists(t *testing.T) {
	workspace := t.TempDir()
	cfg := config.EvolutionConfig{StateDir: t.TempDir()}
	first := newEvolutionCadence(cfg, nil, nil)
	first.saveState(workspace, &evolutionCadenceState{
		TurnsSinceReview:     4,
		ToolCallsSinceReview: 9,
		LastColdPathAt:       time.Unix(1_700_000_000, 0).UTC(),
	})
	first.Close()

	second := newEvolutionCadence(cfg, nil, nil)
	defer second.Close()
	state := second.loadState(workspace)
	if state.TurnsSinceReview != 4 || state.ToolCallsSinceReview != 9 {
		t.Fatalf("state = %+v", state)
	}
	if state.LastColdPathAt.Unix() != 1_700_000_000 {
		t.Fatalf("LastColdPathAt = %v", state.LastColdPathAt)
	}
}
