package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/agent"
)

func TestSubagentsStatusHandler(t *testing.T) {
	handler := subagentsStatusHandler(nil)

	post := httptest.NewRequest(http.MethodPost, subagentsStatusPath, nil)
	postRecorder := httptest.NewRecorder()
	handler.ServeHTTP(postRecorder, post)
	if postRecorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want %d", postRecorder.Code, http.StatusMethodNotAllowed)
	}

	get := httptest.NewRequest(http.MethodGet, subagentsStatusPath, nil)
	getRecorder := httptest.NewRecorder()
	handler.ServeHTTP(getRecorder, get)
	if getRecorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET status = %d, want %d", getRecorder.Code, http.StatusServiceUnavailable)
	}
}

func TestBuildSubagentStatusResponseWithoutRuntime(t *testing.T) {
	response := buildSubagentStatusResponse(nil, "")
	if response.RuntimeAvailable {
		t.Fatal("RuntimeAvailable = true, want false")
	}
	if response.Active == nil {
		t.Fatal("Active = nil, want empty slice")
	}
	if len(response.Active) != 0 {
		t.Fatalf("Active length = %d, want 0", len(response.Active))
	}
	if response.Recent == nil {
		t.Fatal("Recent = nil, want empty slice")
	}
	if len(response.Recent) != 0 {
		t.Fatalf("Recent length = %d, want 0", len(response.Recent))
	}
}

func TestBuildSubagentStatusResponseScopesActiveAndRecent(t *testing.T) {
	response := buildSubagentStatusResponseFrom(
		nil,
		[]agent.ActiveTurnInfo{
			{
				TurnID:        "subturn-live",
				ChildID:       "subturn-live",
				Label:         "Review",
				Goal:          "check the patch",
				Model:         "provider/model",
				ThinkingLevel: "high",
				TotalTokens:   1200,
				AgentID:       "main",
				Channel:       "pico",
				ChatID:        "pico:session-1",
				Phase:         agent.TurnPhaseTools,
				Iteration:     3,
				Depth:         1,
				StartedAt:     time.Date(2026, time.November, 3, 12, 0, 0, 0, time.UTC),
			},
			{
				TurnID:  "subturn-root",
				Depth:   0,
				ChatID:  "pico:session-1",
				AgentID: "main",
			},
			{
				TurnID:  "subturn-other",
				ChatID:  "pico:session-2",
				Depth:   1,
				AgentID: "main",
			},
		},
		[]agent.RecentSubTurnInfo{
			{
				ChildID:     "subturn-live",
				AgentID:     "main",
				ChatID:      "pico:session-1",
				Status:      "completed",
				FinishedAt:  time.Date(2026, time.November, 3, 12, 1, 0, 0, time.UTC),
				TotalTokens: 1500,
			},
			{
				ChildID:    "subturn-done",
				AgentID:    "main",
				Label:      "Spec",
				Goal:       "verify the spec",
				ChatID:     "pico:session-1",
				Status:     "failed",
				Reason:     "timeout",
				Duration:   2 * time.Second,
				FinishedAt: time.Date(2026, time.November, 3, 12, 2, 0, 0, time.UTC),
			},
			{
				ChildID: "subturn-elsewhere",
				AgentID: "main",
				ChatID:  "pico:session-2",
				Status:  "completed",
			},
		},
		"pico:session-1",
	)
	if !response.RuntimeAvailable {
		t.Fatal("RuntimeAvailable = false, want true")
	}
	if len(response.Active) != 1 {
		t.Fatalf("Active = %+v, want only the session subagent", response.Active)
	}
	active := response.Active[0]
	if active.ChildID != "subturn-live" || active.Label != "Review" ||
		active.Model != "provider/model" || active.ThinkingLevel != "high" ||
		active.TotalTokens != 1200 || active.Status != "running" {
		t.Fatalf("active task = %+v", active)
	}
	if len(response.Recent) != 1 {
		t.Fatalf("Recent = %+v, want only the finished non-live session subagent", response.Recent)
	}
	recent := response.Recent[0]
	if recent.ChildID != "subturn-done" || recent.Label != "Spec" ||
		recent.Status != "failed" || recent.DurationMS != 2000 ||
		recent.Reason != "timeout" || recent.ChatID != "pico:session-1" {
		t.Fatalf("recent task = %+v", recent)
	}
}

func TestTrimSubagentTask(t *testing.T) {
	if got := trimSubagentTask("  hello  "); got != "hello" {
		t.Fatalf("trimSubagentTask() = %q, want %q", got, "hello")
	}

	long := strings.Repeat("a", 4200)
	got := trimSubagentTask(long)
	if runes := []rune(got); len(runes) != 4001 {
		t.Fatalf("trimmed rune length = %d, want 4001", len(runes))
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("trimmed task should end with ellipsis: %q", got)
	}
}

func TestFormatSubagentStart(t *testing.T) {
	if got := formatSubagentStart(time.Time{}); got != "" {
		t.Fatalf("zero time formatted as %q, want empty", got)
	}
	started := time.Date(2026, time.November, 3, 12, 0, 0, 0, time.UTC)
	if got, want := formatSubagentStart(started), "2026-11-03T12:00:00Z"; got != want {
		t.Fatalf("formatSubagentStart() = %q, want %q", got, want)
	}
}
