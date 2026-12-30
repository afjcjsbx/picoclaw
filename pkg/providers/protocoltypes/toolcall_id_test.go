// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package protocoltypes

import "testing"

// Pinned owner output for read_file with no arguments at index 0 (prompt-cache key).
const canonicalReadFile0 = "call_read_file_621bfce7879b"

func TestDeterministicCallIDPinnedCanonicalValue(t *testing.T) {
	if got := DeterministicCallID("read_file", "{}", 0); got != canonicalReadFile0 {
		t.Fatalf("DeterministicCallID() = %q, want %q", got, canonicalReadFile0)
	}
}

func TestDeterministicCallIDNormalizesNoArgumentSpellings(t *testing.T) {
	for _, args := range []string{"", "null", "{}", "  {}  ", "\nnull\n"} {
		if got := DeterministicCallID("read_file", args, 0); got != canonicalReadFile0 {
			t.Errorf("DeterministicCallID(%q) = %q, want %q", args, got, canonicalReadFile0)
		}
	}
}

func TestDeterministicCallIDCanonicalizesJSONObject(t *testing.T) {
	canonical := DeterministicCallID("read_file", `{"path":"/tmp","limit":10}`, 0)
	for _, raw := range []string{
		`{"path": "/tmp", "limit": 10}`,
		"{\n  \"limit\": 10,\n  \"path\": \"/tmp\"\n}",
	} {
		if got := DeterministicCallID("read_file", raw, 0); got != canonical {
			t.Errorf("DeterministicCallID(%q) = %q, want %q", raw, got, canonical)
		}
	}
}

func TestDeterministicCallIDVariesWithIndexAndArguments(t *testing.T) {
	base := DeterministicCallID("read_file", "{}", 0)
	if got := DeterministicCallID("read_file", "{}", 1); got == base {
		t.Errorf("index did not change id: %q", got)
	}
	if got := DeterministicCallID("read_file", `{"path":"/tmp"}`, 0); got == base {
		t.Errorf("arguments did not change id: %q", got)
	}
}

func TestFallbackToolCallIDAgreesAcrossArgumentSpellings(t *testing.T) {
	calls := []ToolCall{
		{Name: "read_file"},
		{Name: "read_file", Arguments: map[string]any{}},
		{Name: "read_file", Function: &FunctionCall{Name: "read_file", Arguments: "null"}},
		{Function: &FunctionCall{Name: "read_file", Arguments: ""}},
	}
	for i, tc := range calls {
		if got := FallbackToolCallID(tc, 0); got != canonicalReadFile0 {
			t.Errorf("call[%d] id = %q, want %q", i, got, canonicalReadFile0)
		}
	}

	fromMap := FallbackToolCallID(ToolCall{
		Name:      "read_file",
		Arguments: map[string]any{"path": "/tmp", "limit": 10},
	}, 0)
	fromRaw := FallbackToolCallID(ToolCall{
		Function: &FunctionCall{Name: "read_file", Arguments: `{ "limit": 10, "path": "/tmp" }`},
	}, 0)
	if fromMap != fromRaw {
		t.Errorf("map id %q != raw id %q", fromMap, fromRaw)
	}
}

func TestEnsureToolCallIDsFillsBlankKeepsExplicitAndIsIdempotent(t *testing.T) {
	calls := []ToolCall{
		{Name: "read_file", Function: &FunctionCall{Name: "read_file", Arguments: ""}},
		{ID: "call_explicit", Name: "grep"},
		{Name: "read_file", Function: &FunctionCall{Name: "read_file", Arguments: "null"}},
	}
	EnsureToolCallIDs(calls)
	if calls[0].ID != canonicalReadFile0 {
		t.Fatalf("call[0].ID = %q, want %q", calls[0].ID, canonicalReadFile0)
	}
	if calls[1].ID != "call_explicit" {
		t.Fatalf("call[1].ID = %q, want call_explicit", calls[1].ID)
	}
	wantSecond := DeterministicCallID("read_file", "{}", 2)
	if calls[2].ID != wantSecond {
		t.Fatalf("call[2].ID = %q, want %q", calls[2].ID, wantSecond)
	}

	first := []string{calls[0].ID, calls[1].ID, calls[2].ID}
	EnsureToolCallIDs(calls)
	for i, want := range first {
		if calls[i].ID != want {
			t.Errorf("second EnsureToolCallIDs changed call[%d].ID to %q, want %q", i, calls[i].ID, want)
		}
	}
}

func TestEnsureToolCallIDsUniquifiesDuplicates(t *testing.T) {
	calls := []ToolCall{
		{ID: "call_x"},
		{ID: " call_x "},
		{ID: "call_x"},
	}
	EnsureToolCallIDs(calls)
	want := []string{"call_x", "call_x_d1", "call_x_d2"}
	for i := range want {
		if calls[i].ID != want[i] {
			t.Errorf("call[%d].ID = %q, want %q", i, calls[i].ID, want[i])
		}
	}
}

func TestEnsureToolCallIDsUniquifiesFallbackCollision(t *testing.T) {
	fallbackAtOne := DeterministicCallID("read_file", "{}", 1)
	calls := []ToolCall{
		{ID: fallbackAtOne},
		{Name: "read_file"},
	}
	EnsureToolCallIDs(calls)
	if calls[0].ID != fallbackAtOne {
		t.Errorf("call[0].ID = %q, want %q", calls[0].ID, fallbackAtOne)
	}
	if calls[1].ID != fallbackAtOne+"_d1" {
		t.Errorf("call[1].ID = %q, want %q", calls[1].ID, fallbackAtOne+"_d1")
	}
}
