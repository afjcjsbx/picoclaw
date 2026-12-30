// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package common

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/providers/protocoltypes"
)

func TestParseGeminiSSEBodyUsesDeterministicFallbackCallID(t *testing.T) {
	body := `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"search","args":{"q":"first"}}}]}}]}` + "\n\n"
	parse := func() *LLMResponse {
		resp, err := ParseGeminiSSEBody(
			context.Background(),
			strings.NewReader(body),
			func(data string) (*GeminiGenerateContentResponse, error) {
				var chunk GeminiGenerateContentResponse
				if err := json.Unmarshal([]byte(data), &chunk); err != nil {
					return nil, err
				}
				return &chunk, nil
			},
			nil,
		)
		if err != nil {
			t.Fatalf("ParseGeminiSSEBody() error = %v", err)
		}
		return resp
	}

	first := parse()
	if len(first.ToolCalls) != 1 {
		t.Fatalf("ToolCalls len = %d, want 1", len(first.ToolCalls))
	}
	want := protocoltypes.DeterministicCallID("search", `{"q":"first"}`, 0)
	if first.ToolCalls[0].ID != want {
		t.Fatalf("fallback id = %q, want %q", first.ToolCalls[0].ID, want)
	}

	second := parse()
	if second.ToolCalls[0].ID != first.ToolCalls[0].ID {
		t.Fatalf("fallback id is not deterministic across parses: %q != %q",
			second.ToolCalls[0].ID, first.ToolCalls[0].ID)
	}
}

func TestResolveToolResponseNameInfersNameFromFallbackCallID(t *testing.T) {
	id := protocoltypes.DeterministicCallID("read_file", "{}", 0)
	if got := ResolveToolResponseName(id, nil); got != "read_file" {
		t.Fatalf("ResolveToolResponseName(%q) = %q, want read_file", id, got)
	}
}
