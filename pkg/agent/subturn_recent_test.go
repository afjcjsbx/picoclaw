package agent

import (
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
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

func TestListRecentSubTurnsReturnsNewestFirstWithMetadata(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()

	now := time.Now()
	al.recentSubTurns.remember("session-1", &recentSubTurn{
		childID:       "subturn-old",
		agentID:       "main",
		label:         "Older",
		chatID:        "pico:session-1",
		model:         "provider/old-model",
		thinkingLevel: "low",
		totalTokens:   120,
		status:        tools.SubTurnStatusCompleted,
		startedAt:     now.Add(-3 * time.Second),
		finishedAt:    now.Add(-2 * time.Second),
		duration:      2 * time.Second,
	})
	al.recentSubTurns.remember("session-2", &recentSubTurn{
		childID:       "subturn-new",
		agentID:       "helper",
		label:         "Newer",
		chatID:        "pico:session-2",
		model:         "provider/new-model",
		thinkingLevel: "high",
		totalTokens:   340,
		status:        tools.SubTurnStatusFailed,
		startedAt:     now.Add(-2 * time.Second),
		finishedAt:    now.Add(-time.Second),
		duration:      time.Second,
	})

	infos := al.ListRecentSubTurns()
	if len(infos) != 2 {
		t.Fatalf("ListRecentSubTurns() = %d entries, want 2", len(infos))
	}
	if infos[0].ChildID != "subturn-new" || infos[1].ChildID != "subturn-old" {
		t.Fatalf("order = %q, %q; want newest first", infos[0].ChildID, infos[1].ChildID)
	}
	newest := infos[0]
	if newest.Model != "provider/new-model" || newest.ThinkingLevel != "high" ||
		newest.TotalTokens != 340 || newest.ChatID != "pico:session-2" ||
		newest.Status != tools.SubTurnStatusFailed {
		t.Fatalf("newest metadata = %+v", newest)
	}
}

func TestRememberRecentSubTurnCapturesSnapshotMetadata(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()

	started := time.Now().Add(-time.Second)
	parent := &turnState{sessionKey: "pico:session-1"}
	child := &turnState{
		childID:   "subturn-42",
		agentID:   "helper",
		label:     "Review",
		goal:      "inspect the diff",
		channel:   "pico",
		chatID:    "pico:session-1",
		depth:     1,
		startedAt: started,
		agent: &AgentInstance{
			Model:                   "provider/reviewer",
			ThinkingLevel:           ThinkingHigh,
			ThinkingLevelConfigured: true,
		},
	}
	child.AddUsage("provider/reviewer", &providers.UsageInfo{
		PromptTokens:     200,
		CompletionTokens: 40,
		TotalTokens:      240,
	})

	al.rememberRecentSubTurn(parent, child, &tools.SubTurnOutcome{
		Status:    tools.SubTurnStatusCompleted,
		Duration:  2 * time.Second,
		ResultLen: 4,
	}, toolshared.NewToolResult("done"))

	infos := al.ListRecentSubTurns()
	if len(infos) != 1 {
		t.Fatalf("ListRecentSubTurns() = %d entries, want 1", len(infos))
	}
	got := infos[0]
	if got.ChildID != "subturn-42" || got.Model != "provider/reviewer" ||
		got.ThinkingLevel != "high" || got.TotalTokens != 240 ||
		got.ChatID != "pico:session-1" || got.Channel != "pico" {
		t.Fatalf("recent sub-turn = %+v", got)
	}
}
