package agent

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
)

// A compaction must not drop the subagent roster: the very next model request
// has to see the bounded <subagents> block even though the stored summary only
// carries the compaction output. This is the end-to-end contract behind
// augmentSummaryWithSubagents.
func TestCompactionAddsSubagentRosterToNextPrompt(t *testing.T) {
	provider := &midTurnProvider{toolRounds: 1}
	al := newMidTurnAgentLoop(t, provider, 12000)
	agent := al.registry.GetDefaultAgent()
	const sessionKey = "roster-compaction"

	var seed []providers.Message
	for i := 0; i < 3; i++ {
		seed = append(
			seed,
			providers.Message{
				Role:    "user",
				Content: fmt.Sprintf("seed-question-%d %s", i, strings.Repeat("q", 300)),
			},
			providers.Message{
				Role:    "assistant",
				Content: fmt.Sprintf("seed-answer-%d %s", i, strings.Repeat("a", 300)),
			},
		)
	}
	if err := agent.Sessions.SetHistory(t.Context(), sessionKey, seed); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}

	al.recentSubTurns.remember(sessionKey, &recentSubTurn{
		childID:       "subturn-7",
		agentID:       "helper",
		label:         "research",
		goal:          "pricing research",
		status:        tools.SubTurnStatusCompleted,
		resultSummary: "pricing done",
		finishedAt:    time.Now(),
	})

	setThresholdAbove(t, agent, sessionKey, 2000)
	runCompactionTurn(t, al, agent, sessionKey)

	summaryCalls, _, loopRequests := provider.snapshot()
	if summaryCalls == 0 {
		t.Fatal("expected a summarization call")
	}
	first := loopRequests[0]
	if requestContains(first, "<subagents>") {
		t.Fatal("roster leaked into a prompt that had no summary yet")
	}
	last := loopRequests[len(loopRequests)-1]
	if !requestContains(last, "<subagents>") {
		t.Fatal("post-compaction prompt is missing the subagent roster")
	}
	if !requestContains(last, "subturn-7 (helper, idle): pricing done") {
		t.Fatalf("post-compaction prompt is missing the recent child:\n%+v", last)
	}

	stored, err := agent.Sessions.GetSummary(t.Context(), sessionKey)
	if err != nil {
		t.Fatalf("GetSummary: %v", err)
	}
	if strings.Contains(stored, "<subagents>") {
		t.Fatalf("stored summary must stay clean; roster is assembled per prompt:\n%s", stored)
	}
}
