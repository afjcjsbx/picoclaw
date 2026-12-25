package commands

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func sampleExportHistory() []providers.Message {
	return []providers.Message{
		{Role: "user", Content: "Please inspect main.go"},
		{
			Role:    "assistant",
			Content: "I'll read it.",
			ToolCalls: []providers.ToolCall{{
				ID:   "call_1",
				Type: "function",
				Function: &providers.FunctionCall{
					Name:      "read_file",
					Arguments: `{"path":"main.go"}`,
				},
			}},
		},
		{Role: "tool", ToolCallID: "call_1", Content: "package main"},
		{Role: "assistant", Content: "It looks fine."},
	}
}

func executeExport(t *testing.T, rt *Runtime, text string) string {
	t.Helper()
	var reply string
	result := NewExecutor(NewRegistry(BuiltinDefinitions()), rt).Execute(
		context.Background(),
		Request{
			Channel: "cli",
			Text:    text,
			Reply: func(out string) error {
				reply = out
				return nil
			},
		},
	)
	if result.Outcome != OutcomeHandled {
		t.Fatalf("%s: outcome = %v, want handled", text, result.Outcome)
	}
	if result.Err != nil {
		t.Fatalf("%s: execute: %v", text, result.Err)
	}
	return reply
}

func TestExportCommandDefaultsToMarkdownWithToolUsage(t *testing.T) {
	rt := &Runtime{
		SessionKey: "agent:main:cli:direct:test",
		GetHistory: func(context.Context) ([]providers.Message, error) {
			return sampleExportHistory(), nil
		},
	}

	reply := executeExport(t, rt, "/export")
	for _, want := range []string{
		"# Conversation Export",
		"- Session: `agent:main:cli:direct:test`",
		"- Messages: 4",
		"## User",
		"Please inspect main.go",
		"## Assistant",
		"I'll read it.",
		"### Tool call: `read_file`",
		"- Call ID: `call_1`",
		`"path": "main.go"`,
		"### Tool result: `read_file`",
		"package main",
		"It looks fine.",
	} {
		if !strings.Contains(reply, want) {
			t.Fatalf("/export reply missing %q:\n%s", want, reply)
		}
	}
}

func TestExportCommandMarkdownAliases(t *testing.T) {
	rt := &Runtime{
		GetHistory: func(context.Context) ([]providers.Message, error) {
			return sampleExportHistory(), nil
		},
	}
	for _, text := range []string{"/export md", "/export markdown", "/export@picobot md"} {
		reply := executeExport(t, rt, text)
		if !strings.Contains(reply, "# Conversation Export") {
			t.Fatalf("%s reply = %q, want markdown export", text, reply)
		}
	}
}

func TestExportCommandJSONIncludesFullConversationAndToolUsage(t *testing.T) {
	createdAt := time.Date(2026, 12, 25, 10, 30, 0, 0, time.UTC)
	rt := &Runtime{
		SessionKey: "telegram:42",
		GetHistory: func(context.Context) ([]providers.Message, error) {
			history := sampleExportHistory()
			history[1].CreatedAt = &createdAt
			history[1].Usage = &providers.UsageInfo{
				PromptTokens:     100,
				CompletionTokens: 20,
				TotalTokens:      120,
			}
			return history, nil
		},
	}

	reply := executeExport(t, rt, "/export json")
	var doc struct {
		Version      int                 `json:"version"`
		SessionKey   string              `json:"session_key"`
		ExportedAt   string              `json:"exported_at"`
		IncludeTools bool                `json:"include_tools"`
		MessageCount int                 `json:"message_count"`
		Messages     []providers.Message `json:"messages"`
	}
	if err := json.Unmarshal([]byte(reply), &doc); err != nil {
		t.Fatalf("json export is not valid JSON: %v\n%s", err, reply)
	}
	if doc.Version != 1 || doc.SessionKey != "telegram:42" || !doc.IncludeTools || doc.MessageCount != 4 {
		t.Fatalf("unexpected export metadata: %+v", doc)
	}
	if len(doc.Messages) != 4 {
		t.Fatalf("messages = %d, want 4", len(doc.Messages))
	}
	if len(doc.Messages[1].ToolCalls) != 1 ||
		doc.Messages[1].ToolCalls[0].Function == nil ||
		doc.Messages[1].ToolCalls[0].Function.Name != "read_file" ||
		doc.Messages[1].ToolCalls[0].Function.Arguments != `{"path":"main.go"}` {
		t.Fatalf("tool call not preserved: %+v", doc.Messages[1].ToolCalls)
	}
	if doc.Messages[1].Usage == nil || doc.Messages[1].Usage.TotalTokens != 120 {
		t.Fatalf("message usage not preserved: %+v", doc.Messages[1].Usage)
	}
	if doc.Messages[2].Role != "tool" || doc.Messages[2].ToolCallID != "call_1" ||
		doc.Messages[2].Content != "package main" {
		t.Fatalf("tool result message not preserved: %+v", doc.Messages[2])
	}
}

func TestExportCommandNoToolsFlag(t *testing.T) {
	rt := &Runtime{
		GetHistory: func(context.Context) ([]providers.Message, error) {
			return sampleExportHistory(), nil
		},
	}

	tests := []struct {
		name string
		text string
		json bool
	}{
		{name: "markdown flag after format", text: "/export md --no-tools"},
		{name: "default markdown", text: "/export --no-tools"},
		{name: "json flag after format", text: "/export json --no-tools", json: true},
		{name: "json flag before format", text: "/export --without-tools json", json: true},
		{name: "tool usage alias", text: "/export --no-tool-usage", json: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reply := executeExport(t, rt, tt.text)
			for _, forbidden := range []string{"read_file", "call_1", "package main"} {
				if strings.Contains(reply, forbidden) {
					t.Fatalf("%s reply still contains tool data %q:\n%s", tt.text, forbidden, reply)
				}
			}
			if tt.json {
				if strings.Contains(reply, "tool_calls") || strings.Contains(reply, `"role": "tool"`) {
					t.Fatalf("%s reply still contains tool fields:\n%s", tt.text, reply)
				}
				var doc struct {
					SessionKey   string              `json:"session_key"`
					IncludeTools bool                `json:"include_tools"`
					MessageCount int                 `json:"message_count"`
					Messages     []providers.Message `json:"messages"`
				}
				if err := json.Unmarshal([]byte(reply), &doc); err != nil {
					t.Fatalf("%s reply is not valid JSON: %v", tt.text, err)
				}
				if doc.IncludeTools || doc.MessageCount != 3 || len(doc.Messages) != 3 {
					t.Fatalf("%s export without tools = %+v", tt.text, doc)
				}
				for _, msg := range doc.Messages {
					if msg.Role == "tool" || len(msg.ToolCalls) != 0 || msg.ToolCallID != "" {
						t.Fatalf("%s kept tool data in %+v", tt.text, msg)
					}
				}
				return
			}
			for _, want := range []string{
				"# Conversation Export",
				"- Tool usage: excluded",
				"Please inspect main.go",
				"I'll read it.",
				"It looks fine.",
			} {
				if !strings.Contains(reply, want) {
					t.Fatalf("%s reply missing %q:\n%s", tt.text, want, reply)
				}
			}
		})
	}
}

func TestExportCommandSendsFileWhenDeliveryIsAvailable(t *testing.T) {
	type sentFile struct {
		filename    string
		contentType string
		data        []byte
		caption     string
	}
	var sent sentFile
	rt := &Runtime{
		SessionKey: "telegram:42",
		GetHistory: func(context.Context) ([]providers.Message, error) {
			return sampleExportHistory(), nil
		},
		SendFile: func(
			_ context.Context,
			filename, contentType string,
			data []byte,
			caption string,
		) error {
			sent = sentFile{
				filename:    filename,
				contentType: contentType,
				data:        append([]byte(nil), data...),
				caption:     caption,
			}
			return nil
		},
	}

	if reply := executeExport(t, rt, "/export"); reply != "" {
		t.Fatalf("file export reply = %q, want empty (file carries the payload)", reply)
	}
	if !strings.HasPrefix(sent.filename, "conversation-") || !strings.HasSuffix(sent.filename, ".md") {
		t.Fatalf("filename = %q, want conversation-*.md", sent.filename)
	}
	if sent.contentType != "text/markdown; charset=utf-8" {
		t.Fatalf("contentType = %q", sent.contentType)
	}
	if !strings.Contains(string(sent.data), "# Conversation Export") {
		t.Fatalf("sent markdown = %q", string(sent.data))
	}
	if !strings.Contains(sent.caption, "Markdown") || !strings.Contains(sent.caption, "including tool usage") {
		t.Fatalf("caption = %q", sent.caption)
	}

	if reply := executeExport(t, rt, "/export json --no-tools"); reply != "" {
		t.Fatalf("json file export reply = %q, want empty", reply)
	}
	if !strings.HasSuffix(sent.filename, ".json") {
		t.Fatalf("filename = %q, want .json", sent.filename)
	}
	if sent.contentType != "application/json; charset=utf-8" {
		t.Fatalf("contentType = %q", sent.contentType)
	}
	var doc map[string]any
	if err := json.Unmarshal(sent.data, &doc); err != nil {
		t.Fatalf("sent JSON is invalid: %v", err)
	}
	if strings.Contains(string(sent.data), "tool_calls") {
		t.Fatalf("sent JSON still contains tool_calls:\n%s", string(sent.data))
	}
	if !strings.Contains(sent.caption, "JSON") || !strings.Contains(sent.caption, "tool usage excluded") {
		t.Fatalf("caption = %q", sent.caption)
	}
}

func TestExportCommandReportsFileDeliveryErrors(t *testing.T) {
	rt := &Runtime{
		GetHistory: func(context.Context) ([]providers.Message, error) {
			return sampleExportHistory(), nil
		},
		SendFile: func(context.Context, string, string, []byte, string) error {
			return errors.New("upload failed")
		},
	}
	reply := executeExport(t, rt, "/export")
	if !strings.Contains(reply, "Failed to send export file: upload failed") {
		t.Fatalf("reply = %q", reply)
	}
}

func TestExportCommandEmptyHistory(t *testing.T) {
	called := false
	rt := &Runtime{
		GetHistory: func(context.Context) ([]providers.Message, error) {
			return nil, nil
		},
		SendFile: func(context.Context, string, string, []byte, string) error {
			called = true
			return nil
		},
	}
	if reply := executeExport(t, rt, "/export"); reply != "No conversation history to export." {
		t.Fatalf("reply = %q", reply)
	}
	if called {
		t.Fatal("SendFile should not be called when history is empty")
	}
}

func TestExportCommandReportsHistoryReadErrors(t *testing.T) {
	rt := &Runtime{
		GetHistory: func(context.Context) ([]providers.Message, error) {
			return nil, errors.New("session unavailable")
		},
	}
	reply := executeExport(t, rt, "/export")
	if !strings.Contains(reply, "Failed to read conversation history: session unavailable") {
		t.Fatalf("reply = %q", reply)
	}
}

func TestExportCommandUnavailableWithoutRuntime(t *testing.T) {
	if reply := executeExport(t, &Runtime{}, "/export"); reply != unavailableMsg {
		t.Fatalf("reply = %q, want %q", reply, unavailableMsg)
	}
}

func TestExportCommandRejectsInvalidArguments(t *testing.T) {
	rt := &Runtime{
		GetHistory: func(context.Context) ([]providers.Message, error) {
			return sampleExportHistory(), nil
		},
	}
	tests := []struct {
		text string
		want string
	}{
		{text: "/export yaml", want: "unknown export format"},
		{text: "/export json md", want: "only one export format"},
		{text: "/export --wat", want: "unknown option"},
	}
	for _, tt := range tests {
		reply := executeExport(t, rt, tt.text)
		if !strings.Contains(reply, tt.want) || !strings.Contains(reply, exportUsage) {
			t.Fatalf("%s reply = %q, want %q and usage", tt.text, reply, tt.want)
		}
	}
}

func TestExportHelpIsRegistered(t *testing.T) {
	if reply := executeHelp(t, "/help export"); !strings.Contains(reply, "Usage: "+exportUsage) {
		t.Fatalf("/help export reply = %q", reply)
	}
	if reply := executeHelp(t, "/help"); !strings.Contains(reply, exportUsage) {
		t.Fatalf("/help reply missing export usage:\n%s", reply)
	}
}

func TestBuildExportFixedTimeAndFormatting(t *testing.T) {
	at := time.Date(2026, 12, 25, 15, 4, 5, 0, time.UTC)
	result, err := BuildExport(sampleExportHistory(), ExportOptions{
		SessionKey: "cli:default",
		ExportedAt: at,
	})
	if err != nil {
		t.Fatalf("BuildExport: %v", err)
	}
	if result.Filename != "conversation-20261225-150405.md" {
		t.Fatalf("filename = %q", result.Filename)
	}
	if result.ContentType != "text/markdown; charset=utf-8" {
		t.Fatalf("content type = %q", result.ContentType)
	}
	if !strings.Contains(string(result.Content), "- Exported: 2026-12-25T15:04:05Z") {
		t.Fatalf("markdown missing exported timestamp:\n%s", string(result.Content))
	}
	if !strings.Contains(string(result.Content), "### Tool call: `read_file`") {
		t.Fatalf("default markdown export should include tool calls:\n%s", string(result.Content))
	}

	result, err = BuildExport(sampleExportHistory(), ExportOptions{
		Format:     ExportFormatJSON,
		ExportedAt: at,
	})
	if err != nil {
		t.Fatalf("BuildExport(json): %v", err)
	}
	if result.Filename != "conversation-20261225-150405.json" {
		t.Fatalf("filename = %q", result.Filename)
	}
	if !strings.Contains(string(result.Content), `"exported_at": "2026-12-25T15:04:05Z"`) {
		t.Fatalf("json missing exported timestamp:\n%s", string(result.Content))
	}
	if !strings.Contains(string(result.Content), `"tool_calls"`) {
		t.Fatalf("default JSON export should include tool calls:\n%s", string(result.Content))
	}

	excluded, err := BuildExport(sampleExportHistory(), ExportOptions{
		ExcludeTools: true,
		ExportedAt:   at,
	})
	if err != nil {
		t.Fatalf("BuildExport(exclude tools): %v", err)
	}
	for _, forbidden := range []string{"read_file", "tool_calls", "package main"} {
		if strings.Contains(string(excluded.Content), forbidden) {
			t.Fatalf("excluded export still contains %q:\n%s", forbidden, string(excluded.Content))
		}
	}
}

func TestFormatMarkdownHandlesBackticksInToolOutput(t *testing.T) {
	messages := []providers.Message{
		{
			Role: "assistant",
			ToolCalls: []providers.ToolCall{{
				ID:       "call_1",
				Function: &providers.FunctionCall{Name: "exec", Arguments: `{"cmd":"echo markdown"}`},
			}},
		},
		{Role: "tool", ToolCallID: "call_1", Content: "```go\nfmt.Println(\"hi\")\n```"},
	}
	md := FormatConversationMarkdown(messages, ExportOptions{})
	if !strings.Contains(md, "````text\n```go\nfmt.Println(\"hi\")\n```\n````") {
		t.Fatalf("tool output fence not widened:\n%s", md)
	}
}
