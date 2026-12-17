package commands

import (
	"context"
	"strings"
	"testing"
)

func TestMCPPromptsCommandListsCachedPrompts(t *testing.T) {
	rt := &Runtime{
		ListMCPPrompts: func(serverName string) ([]MCPServerPrompts, error) {
			if serverName != "" && serverName != "docs" {
				t.Fatalf("serverName = %q", serverName)
			}
			return []MCPServerPrompts{{
				Server: "docs",
				Prompts: []MCPPromptInfo{{
					Name:        "review",
					Description: "Review one file",
					Arguments: []MCPPromptArgumentInfo{
						{Name: "file", Description: "Path", Required: true},
						{Name: "style"},
					},
				}},
			}}, nil
		},
	}
	ex := NewExecutor(NewRegistry(BuiltinDefinitions()), rt)
	var reply string
	res := ex.Execute(context.Background(), Request{
		Text: "/mcp-prompts docs",
		Reply: func(text string) error {
			reply = text
			return nil
		},
	})
	if res.Outcome != OutcomeHandled || res.Err != nil {
		t.Fatalf("/mcp-prompts outcome = %v err=%v", res.Outcome, res.Err)
	}
	if !strings.Contains(reply, "`docs`") || !strings.Contains(reply, "`review`") ||
		!strings.Contains(reply, "file (required): Path") ||
		!strings.Contains(reply, "/mcp-prompt <server> <prompt> [key=value ...]") {
		t.Fatalf("/mcp-prompts reply = %q", reply)
	}

	reply = ""
	res = ex.Execute(context.Background(), Request{
		Text: "/mcp-prompt docs review file=main.go",
		Reply: func(text string) error {
			reply = text
			return nil
		},
	})
	if res.Outcome != OutcomePassthrough {
		t.Fatalf("/mcp-prompt outcome = %v, want passthrough", res.Outcome)
	}
}
