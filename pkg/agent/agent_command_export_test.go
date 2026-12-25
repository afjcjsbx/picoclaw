package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func exportTestHistory() []providers.Message {
	return []providers.Message{
		{Role: "user", Content: "Read main.go please"},
		{
			Role:    "assistant",
			Content: "Checking the file.",
			ToolCalls: []providers.ToolCall{{
				ID:   "call_export_1",
				Type: "function",
				Function: &providers.FunctionCall{
					Name:      "read_file",
					Arguments: `{"path":"main.go"}`,
				},
			}},
		},
		{Role: "tool", ToolCallID: "call_export_1", Content: "package main"},
		{Role: "assistant", Content: "The file looks good."},
	}
}

func TestHandleCommandExportSendsFileOnMediaChannel(t *testing.T) {
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace: t.TempDir(),
				ModelName: "test-model",
				MaxTokens: 4096,
			},
		},
	}
	msgBus := bus.NewMessageBus()
	al := NewAgentLoop(cfg, msgBus, &plainProvider{})
	store := media.NewFileMediaStore()
	al.SetMediaStore(store)
	telegramChannel := &fakeMediaChannel{fakeChannel: fakeChannel{id: "telegram"}}
	al.SetChannelManager(newStartedTestChannelManager(t, msgBus, store, "telegram", telegramChannel))

	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected a default agent")
	}
	const sessionKey = "agent:main:telegram:direct:tester"
	for _, msg := range exportTestHistory() {
		if err := agent.Sessions.AddFullMessage(context.Background(), sessionKey, msg); err != nil {
			t.Fatalf("AddFullMessage: %v", err)
		}
	}

	opts := processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  sessionKey,
			UserMessage: "/export json",
			InboundContext: &bus.InboundContext{
				Channel:  "telegram",
				ChatID:   "chat1",
				SenderID: "tester",
			},
		},
	}
	reply, handled := al.handleCommand(context.Background(), bus.InboundMessage{
		Content:    "/export json",
		Channel:    "telegram",
		ChatID:     "chat1",
		SenderID:   "tester",
		SessionKey: sessionKey,
	}, agent, &opts)
	if !handled {
		t.Fatal("/export was not handled")
	}
	if reply != "" {
		t.Fatalf("reply = %q, want empty when export is sent as a file", reply)
	}
	if len(telegramChannel.sentMedia) != 1 {
		t.Fatalf("sent media = %d, want 1", len(telegramChannel.sentMedia))
	}
	outbound := telegramChannel.sentMedia[0]
	if outbound.Channel != "telegram" || outbound.ChatID != "chat1" {
		t.Fatalf("unexpected outbound target: %+v", outbound)
	}
	if len(outbound.Parts) != 1 {
		t.Fatalf("parts = %d, want 1", len(outbound.Parts))
	}
	part := outbound.Parts[0]
	if part.Type != "file" {
		t.Fatalf("part type = %q, want file", part.Type)
	}
	if !strings.HasPrefix(part.Filename, "conversation-") || !strings.HasSuffix(part.Filename, ".json") {
		t.Fatalf("filename = %q, want conversation-*.json", part.Filename)
	}
	if part.ContentType != "application/json; charset=utf-8" {
		t.Fatalf("content type = %q", part.ContentType)
	}
	if !strings.Contains(part.Caption, "JSON") {
		t.Fatalf("caption = %q, want JSON label", part.Caption)
	}

	localPath, meta, err := store.ResolveWithMeta(part.Ref)
	if err != nil {
		t.Fatalf("ResolveWithMeta: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Remove(localPath)
	})
	if meta.Filename != part.Filename {
		t.Fatalf("media filename = %q, want %q", meta.Filename, part.Filename)
	}
	data, err := os.ReadFile(localPath)
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", localPath, err)
	}
	for _, want := range []string{
		`"tool_calls"`,
		`"name": "read_file"`,
		`"role": "tool"`,
		"package main",
		"The file looks good.",
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("exported JSON missing %q:\n%s", want, string(data))
		}
	}
}

type failingExportMediaChannel struct {
	fakeChannel
	sentMedia []bus.OutboundMediaMessage
	sendErr   error
}

func (c *failingExportMediaChannel) SendMedia(
	_ context.Context,
	msg bus.OutboundMediaMessage,
) ([]string, error) {
	c.sentMedia = append(c.sentMedia, msg)
	if c.sendErr != nil {
		return nil, c.sendErr
	}
	return nil, nil
}

func TestHandleCommandExportFailureKeepsEarlierExport(t *testing.T) {
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace: t.TempDir(),
				ModelName: "test-model",
				MaxTokens: 4096,
			},
		},
	}
	msgBus := bus.NewMessageBus()
	al := NewAgentLoop(cfg, msgBus, &plainProvider{})
	store := media.NewFileMediaStore()
	al.SetMediaStore(store)
	mediaChannel := &failingExportMediaChannel{fakeChannel: fakeChannel{id: "telegram"}}
	al.SetChannelManager(newStartedTestChannelManager(t, msgBus, store, "telegram", mediaChannel))

	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected a default agent")
	}
	const sessionKey = "agent:main:telegram:direct:tester"
	for _, msg := range exportTestHistory() {
		if err := agent.Sessions.AddFullMessage(context.Background(), sessionKey, msg); err != nil {
			t.Fatalf("AddFullMessage: %v", err)
		}
	}

	opts := processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  sessionKey,
			UserMessage: "/export",
			InboundContext: &bus.InboundContext{
				Channel:  "telegram",
				ChatID:   "chat1",
				SenderID: "tester",
			},
		},
	}
	runExport := func() (string, bool) {
		return al.handleCommand(context.Background(), bus.InboundMessage{
			Content:    "/export",
			Channel:    "telegram",
			ChatID:     "chat1",
			SenderID:   "tester",
			SessionKey: sessionKey,
		}, agent, &opts)
	}

	if reply, handled := runExport(); !handled || reply != "" {
		t.Fatalf("first export: reply = %q, handled = %v, want empty handled reply", reply, handled)
	}
	if len(mediaChannel.sentMedia) != 1 || len(mediaChannel.sentMedia[0].Parts) != 1 {
		t.Fatalf("first export media = %+v, want one part", mediaChannel.sentMedia)
	}
	firstRef := mediaChannel.sentMedia[0].Parts[0].Ref
	firstPath, err := store.Resolve(firstRef)
	if err != nil {
		t.Fatalf("resolve first export: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Remove(firstPath)
	})

	mediaChannel.sendErr = fmt.Errorf("upload failed: %w", channels.ErrSendFailed)
	if reply, handled := runExport(); !handled || !strings.Contains(reply, "Failed to send export file") {
		t.Fatalf("second export: reply = %q, handled = %v, want delivery error reply", reply, handled)
	}
	if len(mediaChannel.sentMedia) != 2 || len(mediaChannel.sentMedia[1].Parts) != 1 {
		t.Fatalf("second export media = %+v, want one attempted part", mediaChannel.sentMedia)
	}
	secondRef := mediaChannel.sentMedia[1].Parts[0].Ref
	if _, err := store.Resolve(secondRef); err == nil {
		t.Fatal("failed export ref should be released")
	}
	if _, err := store.Resolve(firstRef); err != nil {
		t.Fatalf("first export ref was released by a later failure: %v", err)
	}
	if _, err := os.Stat(firstPath); err != nil {
		t.Fatalf("first export file was deleted by a later failure: %v", err)
	}
}

func TestWriteUniqueMediaFileUsesPrivatePermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "media")
	path, err := writeUniqueMediaFile(dir, "conversation.md", []byte("export"))
	if err != nil {
		t.Fatalf("writeUniqueMediaFile: %v", err)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("dir mode = %#o, want 0700", got)
	}
	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat file: %v", err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("file mode = %#o, want 0600", got)
	}
}

func TestHandleCommandExportInlineOnCLI(t *testing.T) {
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace: t.TempDir(),
				ModelName: "test-model",
				MaxTokens: 4096,
			},
		},
	}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &plainProvider{})
	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected a default agent")
	}
	const sessionKey = "agent:main:cli:direct:tester"
	for _, msg := range exportTestHistory() {
		if err := agent.Sessions.AddFullMessage(context.Background(), sessionKey, msg); err != nil {
			t.Fatalf("AddFullMessage: %v", err)
		}
	}

	opts := processOptions{
		Dispatch: DispatchRequest{
			SessionKey:  sessionKey,
			UserMessage: "/export --no-tools",
			InboundContext: &bus.InboundContext{
				Channel:  "cli",
				ChatID:   "direct",
				SenderID: "tester",
			},
		},
	}
	reply, handled := al.handleCommand(context.Background(), bus.InboundMessage{
		Content:    "/export --no-tools",
		Channel:    "cli",
		ChatID:     "direct",
		SenderID:   "tester",
		SessionKey: sessionKey,
	}, agent, &opts)
	if !handled {
		t.Fatal("/export was not handled")
	}
	for _, want := range []string{
		"# Conversation Export",
		"- Tool usage: excluded",
		"Read main.go please",
		"The file looks good.",
	} {
		if !strings.Contains(reply, want) {
			t.Fatalf("inline export missing %q:\n%s", want, reply)
		}
	}
	for _, forbidden := range []string{"read_file", "call_export_1", "package main"} {
		if strings.Contains(reply, forbidden) {
			t.Fatalf("inline export should omit tool data %q:\n%s", forbidden, reply)
		}
	}
}
