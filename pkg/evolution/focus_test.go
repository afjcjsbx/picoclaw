package evolution

import (
	"context"
	"testing"
)

func TestWithFocusRoundTrip(t *testing.T) {
	ctx := WithFocus(context.Background(), "  release tag  ")
	if got := FocusFromContext(ctx); got != "release tag" {
		t.Fatalf("focus = %q", got)
	}
	if got := FocusFromContext(context.Background()); got != "" {
		t.Fatalf("empty focus = %q", got)
	}
}

func TestPrioritizeTaskRecordsByFocus(t *testing.T) {
	records := []LearningRecord{
		{ID: "a", Summary: "unrelated task"},
		{ID: "b", Summary: "release tag missing"},
		{ID: "c", Summary: "release notes"},
	}
	got := prioritizeTaskRecordsByFocus(records, "release tag missing")
	if len(got) != 3 {
		t.Fatalf("len = %d", len(got))
	}
	if got[0].ID != "b" {
		t.Fatalf("first = %q, want b", got[0].ID)
	}
}
