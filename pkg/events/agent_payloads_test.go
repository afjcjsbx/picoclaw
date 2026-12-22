package events_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/events"
)

func TestTurnEndPayloadWireContract(t *testing.T) {
	payload := events.TurnEndPayload{
		Status:                events.TurnEndStatusCompleted,
		Workspace:             "/tmp/workspace",
		Iterations:            2,
		Duration:              time.Second,
		FinalContentLen:       4,
		UserMessage:           "hi",
		FinalContent:          "done",
		ActiveSkills:          []string{"weather"},
		AttemptedSkills:       []string{"weather"},
		FinalSuccessfulPath:   []string{"weather"},
		SkillContextSnapshots: []events.SkillContextSnapshot{{Sequence: 1, Trigger: "initial_build"}},
		ToolKinds:             []string{"web"},
		ToolExecutions:        []events.ToolExecutionRecord{{Name: "web", Success: true}},
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	body := string(data)
	for _, key := range []string{
		`"Status"`, `"Workspace"`, `"Iterations"`, `"Duration"`, `"FinalContentLen"`,
		`"UserMessage"`, `"FinalContent"`, `"ActiveSkills"`, `"AttemptedSkills"`,
		`"FinalSuccessfulPath"`, `"SkillContextSnapshots"`, `"ToolKinds"`, `"ToolExecutions"`,
	} {
		if !strings.Contains(body, key) {
			t.Fatalf("payload missing wire key %s: %s", key, body)
		}
	}
}
