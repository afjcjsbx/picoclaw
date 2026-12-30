package providers

import (
	"testing"

	cliprovider "github.com/afjcjsbx/picoclaw/pkg/providers/cli"
)

func TestNormalizeToolCalls_FillsMissingIDsDeterministically(t *testing.T) {
	response := []ToolCall{
		{
			Name: "read_file",
			Function: &FunctionCall{
				Name:      "read_file",
				Arguments: "",
			},
		},
		{
			ID:   "call_explicit",
			Name: "grep",
		},
		{
			Name: "read_file",
			Function: &FunctionCall{
				Name:      "read_file",
				Arguments: "null",
			},
		},
	}

	got := cliprovider.NormalizeToolCalls(response)
	if got[0].ID != "call_read_file_621bfce7879b" {
		t.Errorf("got[0].ID = %q, want %q", got[0].ID, "call_read_file_621bfce7879b")
	}
	if got[1].ID != "call_explicit" {
		t.Errorf("got[1].ID = %q, want call_explicit", got[1].ID)
	}
	if got[2].ID == "" || got[2].ID == got[0].ID {
		t.Errorf("got[2].ID = %q, want distinct deterministic id", got[2].ID)
	}
	if response[0].ID != "" {
		t.Errorf("NormalizeToolCalls mutated the provider response: %q", response[0].ID)
	}

	again := cliprovider.NormalizeToolCalls(response)
	for i := range got {
		if got[i].ID != again[i].ID {
			t.Errorf("call[%d].ID not stable across normalization: %q != %q", i, got[i].ID, again[i].ID)
		}
	}
}

func TestNormalizeToolCalls_UniquifiesDuplicateIDs(t *testing.T) {
	got := cliprovider.NormalizeToolCalls([]ToolCall{
		{ID: "call_dup", Name: "a"},
		{ID: "call_dup", Name: "b"},
		{ID: "", Name: "c"},
		{ID: "", Name: "c"},
	})
	if got[0].ID != "call_dup" || got[1].ID != "call_dup_d1" {
		t.Errorf("duplicate ids = %q, %q; want call_dup, call_dup_d1", got[0].ID, got[1].ID)
	}
	if got[2].ID == "" || got[3].ID == got[2].ID {
		t.Errorf("blank ids = %q, %q; want distinct deterministic ids", got[2].ID, got[3].ID)
	}
}

func TestNormalizeToolCall_PreservesExtraContentGoogleThoughtSignature(t *testing.T) {
	tc := cliprovider.NormalizeToolCall(ToolCall{
		ID:        "call_1",
		Name:      "search",
		Arguments: map[string]any{"q": "pico"},
		ExtraContent: &ExtraContent{
			Google: &GoogleExtra{ThoughtSignature: "sig-1"},
		},
	})

	if tc.ThoughtSignature != "sig-1" {
		t.Fatalf("ThoughtSignature = %q, want sig-1", tc.ThoughtSignature)
	}
	if tc.Function == nil {
		t.Fatal("Function is nil")
	}
	if tc.Function.ThoughtSignature != "sig-1" {
		t.Fatalf("Function.ThoughtSignature = %q, want sig-1", tc.Function.ThoughtSignature)
	}
}
