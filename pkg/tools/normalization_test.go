package tools

import (
	"context"
	"strings"
	"testing"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestToolRegistry_ExecuteWithContext_Base64GuardExemptsOnlySelfPagedReads(t *testing.T) {
	payload := strings.Repeat("A", 2048)
	tests := []struct {
		name      string
		toolName  string
		selfPaged bool
		want      string
	}{
		{"read tool page", "read_file", true, payload},
		{"read_file name without the tool's mark", "read_file", false, toolshared.LargeBase64OmittedMessage},
		{"exec", "exec", false, toolshared.LargeBase64OmittedMessage},
		{"mcp_files_read_file", "mcp_files_read_file", false, toolshared.LargeBase64OmittedMessage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewToolRegistry()
			r.SetMaxInlineResultRunes(1 << 20)
			result := toolshared.SilentResult(payload)
			result.SelfPaged = tt.selfPaged
			r.Register(&mockRegistryTool{
				name:   tt.toolName,
				desc:   "returns a long base64-like run",
				params: map[string]any{},
				result: result,
			})

			got := r.ExecuteWithContext(context.Background(), tt.toolName, nil, "telegram", "chat-1", nil)
			if got.ForLLM != tt.want {
				t.Fatalf("ForLLM = %q, want %q", got.ForLLM, tt.want)
			}
		})
	}
}
