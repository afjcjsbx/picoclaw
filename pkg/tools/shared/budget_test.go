package toolshared

import (
	"context"
	"testing"
)

func TestResultBudgetRunes(t *testing.T) {
	tests := []struct {
		name          string
		contextWindow int
		windowKnown   bool
		configured    int
		want          int
	}{
		{name: "disabled", contextWindow: 128_000, windowKnown: true, configured: 0, want: 0},
		{
			name:          "unknown window keeps legacy cap",
			contextWindow: 32_000,
			windowKnown:   false,
			configured:    64 * 1024,
			want:          16 * 1024,
		},
		{
			name:          "explicit user cap wins",
			contextWindow: 128_000,
			windowKnown:   true,
			configured:    16 * 1024,
			want:          16 * 1024,
		},
		{
			name:          "small window scales down",
			contextWindow: 32_000,
			windowKnown:   true,
			configured:    64 * 1024,
			want:          12_000,
		},
		{
			name:          "tiny window hits floor",
			contextWindow: 8_000,
			windowKnown:   true,
			configured:    64 * 1024,
			want:          DefaultResultBudgetFloorRunes,
		},
		{
			name:          "floor never exceeds half the window",
			contextWindow: 2_000,
			windowKnown:   true,
			configured:    64 * 1024,
			want:          2_500,
		},
		{name: "128k", contextWindow: 128_000, windowKnown: true, configured: 64 * 1024, want: 48_000},
		{
			name:          "200k hits ceiling",
			contextWindow: 200_000,
			windowKnown:   true,
			configured:    64 * 1024,
			want:          DefaultResultBudgetCeilingRunes,
		},
		{name: "missing window", contextWindow: 0, windowKnown: true, configured: 64 * 1024, want: 16 * 1024},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ResultBudgetRunes(tt.contextWindow, tt.windowKnown, tt.configured); got != tt.want {
				t.Fatalf("ResultBudgetRunes(%d, %v, %d) = %d, want %d",
					tt.contextWindow, tt.windowKnown, tt.configured, got, tt.want)
			}
		})
	}
}

func TestToolResultBudgetContext(t *testing.T) {
	if _, ok := ToolResultBudgetFromContext(context.Background()); ok {
		t.Fatal("empty context unexpectedly carried a budget")
	}
	ctx := WithToolResultBudget(context.Background(), 48*1024)
	inline, ok := ToolResultBudgetFromContext(ctx)
	if !ok || inline != 48*1024 {
		t.Fatalf("budget = (%d, %v), want (49152, true)", inline, ok)
	}
	// A disabled budget is still a budget: the caller must not fall back.
	if inline, ok := ToolResultBudgetFromContext(WithToolResultBudget(context.Background(), 0)); !ok || inline != 0 {
		t.Fatalf("disabled budget = (%d, %v), want (0, true)", inline, ok)
	}
}

func TestTurnBudgetRunes(t *testing.T) {
	tests := []struct {
		name          string
		contextWindow int
		windowKnown   bool
		want          int
	}{
		{name: "missing window", contextWindow: 0, windowKnown: true, want: 0},
		{name: "tiny window floor stays within half", contextWindow: 8_000, windowKnown: true, want: 10_000},
		{name: "small window hits floor", contextWindow: 16_000, windowKnown: true, want: DefaultTurnBudgetFloorRunes},
		{name: "32k", contextWindow: 32_000, windowKnown: true, want: 24_000},
		{name: "128k", contextWindow: 128_000, windowKnown: true, want: 96_000},
		{name: "200k hits ceiling", contextWindow: 200_000, windowKnown: true, want: DefaultTurnBudgetCeilingRunes},
		// A window inferred from max_tokens is a guess: it must not start
		// spilling results the per-result cap keeps inline.
		{name: "undeclared window disables it", contextWindow: 131_072, windowKnown: false, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := TurnBudgetRunes(tt.contextWindow, tt.windowKnown); got != tt.want {
				t.Fatalf("TurnBudgetRunes(%d, %v) = %d, want %d", tt.contextWindow, tt.windowKnown, got, tt.want)
			}
		})
	}
}
