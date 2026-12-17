//go:build !no_mcp

package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func newMCPPromptTestLoop(t *testing.T) (*AgentLoop, *AgentInstance, *sdkmcp.Server) {
	t.Helper()
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "prompt-server", Version: "1"}, nil)
	server.AddPrompt(&sdkmcp.Prompt{
		Name:        "review",
		Description: "Review one file",
		Arguments: []*sdkmcp.PromptArgument{
			{Name: "file", Description: "File path", Required: true},
			{Name: "style", Description: "Optional style"},
		},
	}, func(_ context.Context, req *sdkmcp.GetPromptRequest) (*sdkmcp.GetPromptResult, error) {
		text := "Review " + req.Params.Arguments["file"]
		if style := req.Params.Arguments["style"]; style != "" {
			text += " in " + style + " style"
		}
		return &sdkmcp.GetPromptResult{
			Messages: []*sdkmcp.PromptMessage{{
				Role:    "user",
				Content: &sdkmcp.TextContent{Text: text},
			}},
		}, nil
	})
	server.AddResource(&sdkmcp.Resource{
		URI:         "memory://README",
		Name:        "readme",
		Description: "README resource",
		MIMEType:    "text/plain",
	}, func(_ context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
		return &sdkmcp.ReadResourceResult{
			Contents: []*sdkmcp.ResourceContents{{
				URI:      req.Params.URI,
				MIMEType: "text/plain",
				Text:     "resource body",
			}},
		}, nil
	})

	handler := sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server { return server }, nil)
	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)

	workspace := t.TempDir()
	al, _ := newCustomCommandTestLoop(t, workspace)
	cfg := al.GetConfig()
	cfg.Tools.MCP = config.MCPConfig{
		ToolConfig: config.ToolConfig{Enabled: true},
		Servers: map[string]config.MCPServerConfig{
			"docs": {Enabled: true, Type: "http", URL: httpServer.URL},
		},
	}
	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		t.Fatal("missing default agent")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := al.ensureMCPInitialized(ctx); err != nil {
		t.Fatalf("ensureMCPInitialized() error = %v", err)
	}
	return al, agent, server
}

func TestMCPPromptSlashCommands(t *testing.T) {
	al, agent, _ := newMCPPromptTestLoop(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	reply, handled := al.handleCommand(ctx, bus.InboundMessage{
		Channel:  config.ChannelTelegram,
		ChatID:   "chat-1",
		SenderID: "user-1",
		Content:  "/mcp-prompts",
	}, agent, &processOptions{})
	if !handled || !strings.Contains(reply, "MCP prompts:") ||
		!strings.Contains(reply, "`docs`") || !strings.Contains(reply, "`review`") ||
		!strings.Contains(reply, "file (required)") {
		t.Fatalf("/mcp-prompts = %q, handled=%v", reply, handled)
	}

	opts := &processOptions{}
	reply, handled = al.handleCommand(ctx, bus.InboundMessage{
		Channel:  config.ChannelTelegram,
		ChatID:   "chat-1",
		SenderID: "user-1",
		Content:  `/mcp-prompt docs review file=main.go style="very thorough"`,
	}, agent, opts)
	if handled || reply != "" {
		t.Fatalf("/mcp-prompt = %q, handled=%v; want turn passthrough", reply, handled)
	}
	if !strings.Contains(opts.Dispatch.UserMessage, "Review main.go in very thorough style") {
		t.Fatalf("expanded prompt = %q", opts.Dispatch.UserMessage)
	}

	reply, handled = al.handleCommand(ctx, bus.InboundMessage{
		Channel:  config.ChannelTelegram,
		ChatID:   "chat-1",
		SenderID: "user-1",
		Content:  "/mcp-prompt docs review",
	}, agent, &processOptions{})
	if !handled || !strings.Contains(reply, "missing required prompt argument") {
		t.Fatalf("missing arg reply = %q, handled=%v", reply, handled)
	}

	reply, handled = al.handleCommand(ctx, bus.InboundMessage{
		Channel:  config.ChannelTelegram,
		ChatID:   "chat-1",
		SenderID: "user-1",
		Content:  "/mcp-prompt docs review file=main.go badarg",
	}, agent, &processOptions{})
	if !handled || !strings.Contains(reply, "expected key=value") {
		t.Fatalf("bad arg reply = %q, handled=%v", reply, handled)
	}
}

func TestMCPResourceToolsRegisteredAndReadable(t *testing.T) {
	_, agent, _ := newMCPPromptTestLoop(t)
	listTool, ok := agent.Tools.Get("list_resources")
	if !ok || listTool == nil {
		t.Fatal("list_resources tool was not registered")
	}
	readTool, ok := agent.Tools.Get("read_resource")
	if !ok || readTool == nil {
		t.Fatal("read_resource tool was not registered")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := agent.Tools.Execute(ctx, "list_resources", map[string]any{"server": "docs"})
	if result.IsError || !strings.Contains(result.ForLLM, "memory://README") {
		t.Fatalf("list_resources result = %#v", result)
	}
	result = agent.Tools.Execute(ctx, "read_resource", map[string]any{
		"server": "docs",
		"uri":    "memory://README",
	})
	if result.IsError || !strings.Contains(result.ForLLM, "resource body") {
		t.Fatalf("read_resource result = %#v", result)
	}
}
