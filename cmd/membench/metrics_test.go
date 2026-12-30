package main

import (
	"math"
	"testing"
)

func TestSplitEvidenceIDs(t *testing.T) {
	tests := []struct {
		input string
		want  []string
	}{
		{"D1:3", []string{"D1:3"}},
		{"D8:6; D9:17", []string{"D8:6", "D9:17"}},
		{"D9:1 D4:4 D4:6", []string{"D9:1", "D4:4", "D4:6"}},
		{"D22:1 D22:2 D9:10 D9:11", []string{"D22:1", "D22:2", "D9:10", "D9:11"}},
		{"D21:18 D21:22 D11:15 D11:19", []string{"D21:18", "D21:22", "D11:15", "D11:19"}},
		{"D30:05", []string{"D30:5"}},
		{"D", nil},
		{"D:", nil},
		{"", nil},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := SplitEvidenceIDs(tt.input)
			if len(got) != len(tt.want) {
				t.Fatalf("SplitEvidenceIDs(%q) = %v, want %v", tt.input, got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("[%d] = %q, want %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestNormalizeDiaID(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"D1:3", "D1:3"},
		{"D30:05", "D30:5"},
		{"D10:003", "D10:3"},
		{"D1:0", "D1:0"},
	}
	for _, tt := range tests {
		got := NormalizeDiaID(tt.input)
		if got != tt.want {
			t.Errorf("NormalizeDiaID(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestTokenOverlapF1(t *testing.T) {
	tests := []struct {
		name       string
		prediction string
		reference  string
		want       float64
	}{
		{"exact match", "hello world", "hello world", 1.0},
		{"no overlap", "foo bar", "baz qux", 0.0},
		{"empty both", "", "", 1.0},
		{"empty prediction", "", "hello", 0.0},
		{"empty reference", "hello", "", 0.0},
		{"partial overlap", "the cat sat on the mat", "the cat on the floor", 8.0 / 11.0},
		{"case insensitive", "Hello World", "hello world", 1.0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := TokenOverlapF1(tt.prediction, tt.reference)
			if math.Abs(got-tt.want) > 1e-9 {
				t.Errorf("TokenOverlapF1(%q, %q) = %.4f, want %.4f",
					tt.prediction, tt.reference, got, tt.want)
			}
		})
	}
}

func TestRecallHitRate(t *testing.T) {
	conv := &Conversation{
		ID: "test-sample",
		Turns: []Turn{
			{DiaID: "D1:1", Text: "hello world this is a test message with enough length"},
			{DiaID: "D1:2", Text: "another message for testing recall computation purposes here"},
			{DiaID: "D1:3", Text: "third turn with some more content to test"},
		},
	}

	t.Run("all evidence found", func(t *testing.T) {
		retrieved := "hello world this is a test message with enough length another message for testing recall computation purposes here"
		got := RecallHitRate([]string{"D1:1", "D1:2"}, conv, retrieved)
		if math.Abs(got-1.0) > 1e-9 {
			t.Errorf("RecallHitRate all found = %.4f, want 1.0", got)
		}
	})

	t.Run("partial evidence found", func(t *testing.T) {
		retrieved := "hello world this is a test message with enough length"
		got := RecallHitRate([]string{"D1:1", "D1:2"}, conv, retrieved)
		if math.Abs(got-0.5) > 1e-9 {
			t.Errorf("RecallHitRate partial = %.4f, want 0.5", got)
		}
	})

	t.Run("no evidence required", func(t *testing.T) {
		got := RecallHitRate(nil, conv, "anything")
		if got != 1.0 {
			t.Errorf("RecallHitRate no evidence = %.4f, want 1.0", got)
		}
	})

	t.Run("missing turn excluded from denominator", func(t *testing.T) {
		retrieved := "hello world this is a test message with enough length"
		got := RecallHitRate([]string{"D1:1", "D99:1"}, conv, retrieved)
		if math.Abs(got-1.0) > 1e-9 {
			t.Errorf("RecallHitRate missing turn = %.4f, want 1.0 (unresolvable excluded)", got)
		}
	})

	t.Run("normalizes turn dia ids", func(t *testing.T) {
		conv := &Conversation{
			ID:    "normalized",
			Turns: []Turn{{DiaID: "D30:05", Text: "evidence text"}},
		}
		got := RecallHitRate([]string{"D30:5"}, conv, "evidence text")
		if math.Abs(got-1.0) > 1e-9 {
			t.Errorf("RecallHitRate normalized dia id = %.4f, want 1.0", got)
		}
	})
}
