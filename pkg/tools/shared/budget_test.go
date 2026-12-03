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
	if _, _, ok := ToolResultBudgetFromContext(context.Background()); ok {
		t.Fatal("empty context unexpectedly carried a budget")
	}
	ctx := WithToolResultBudget(context.Background(), 48*1024, 96*1024)
	inline, turn, ok := ToolResultBudgetFromContext(ctx)
	if !ok || inline != 48*1024 || turn != 96*1024 {
		t.Fatalf("budget = (%d, %d, %v), want (49152, 98304, true)", inline, turn, ok)
	}
}

func TestTurnBudgetRunes(t *testing.T) {
	tests := []struct {
		name          string
		contextWindow int
		want          int
	}{
		{name: "missing window", contextWindow: 0, want: 0},
		{name: "tiny window hits floor", contextWindow: 8_000, want: DefaultTurnBudgetFloorRunes},
		{name: "32k", contextWindow: 32_000, want: 24_000},
		{name: "128k", contextWindow: 128_000, want: 96_000},
		{name: "200k hits ceiling", contextWindow: 200_000, want: DefaultTurnBudgetCeilingRunes},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := TurnBudgetRunes(tt.contextWindow); got != tt.want {
				t.Fatalf("TurnBudgetRunes(%d) = %d, want %d", tt.contextWindow, got, tt.want)
			}
		})
	}
}
