package agent

import (
	"testing"
	"time"
)

func TestSubagentRecentStoreBoundsAndExpiry(t *testing.T) {
	store := newSubagentRecentStore()
	for i := 0; i < maxRecentSubTurnsPerSession+2; i++ {
		store.remember("session-1", &recentSubTurn{
			childID:    "subturn-" + string(rune('a'+i)),
			status:     "completed",
			finishedAt: time.Now(),
		})
	}

	entries := store.list("session-1")
	if len(entries) != maxRecentSubTurnsPerSession {
		t.Fatalf("entries = %d, want %d", len(entries), maxRecentSubTurnsPerSession)
	}

	entry, ok := store.take("session-1", entries[0].childID)
	if !ok || entry == nil {
		t.Fatal("take should return the first entry")
	}
	if got := len(store.list("session-1")); got != maxRecentSubTurnsPerSession-1 {
		t.Fatalf("entries after take = %d, want %d", got, maxRecentSubTurnsPerSession-1)
	}

	store.remember("session-expired", &recentSubTurn{
		childID:    "subturn-old",
		status:     "completed",
		finishedAt: time.Now().Add(-recentSubTurnTTL - time.Second),
	})
	if got := store.list("session-expired"); len(got) != 0 {
		t.Fatalf("expired entries = %d, want 0", len(got))
	}
}

func TestSubagentStatusProviderIncludesRecent(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()

	al.recentSubTurns.remember("session-1", &recentSubTurn{
		childID:       "subturn-1",
		agentID:       "main",
		label:         "recent",
		goal:          "inspect the logs",
		status:        "completed",
		duration:      2 * time.Second,
		resultLen:     4,
		startedAt:     time.Now().Add(-3 * time.Second),
		finishedAt:    time.Now().Add(-time.Second),
		resultSummary: "done",
	})

	statuses := newSubagentStatusProvider(al).ListSubagents("session-1")
	if len(statuses) != 1 {
		t.Fatalf("statuses = %d, want 1", len(statuses))
	}
	status := statuses[0]
	if status.ID != "subturn-1" || status.Status != "completed" {
		t.Fatalf("status = %+v", status)
	}
	if status.ResultSummary != "done" || status.Duration != 2*time.Second {
		t.Fatalf("recent metadata = %+v", status)
	}
}
