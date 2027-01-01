package asr

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

type usageReportingFakeTranscriber struct {
	resp *TranscriptionResponse
}

func (f *usageReportingFakeTranscriber) Name() string { return "usage-stt" }

func (f *usageReportingFakeTranscriber) Transcribe(
	context.Context, string,
) (*TranscriptionResponse, error) {
	copied := *f.resp
	return &copied, nil
}

func TestAgentProcessUtteranceRecordsTranscriptionUsage(t *testing.T) {
	t.Parallel()

	mb := bus.NewMessageBus()
	defer mb.Close()

	tr := &usageReportingFakeTranscriber{resp: &TranscriptionResponse{
		Text:  "hello from voice",
		Model: "openrouter-stt",
		Usage: &TranscriptionUsage{
			Seconds:      4.5,
			TotalTokens:  40,
			InputTokens:  30,
			OutputTokens: 10,
			CostUSD:      0.0002,
		},
	}}
	agent := NewAgent(mb, tr)
	var (
		gotChannel, gotChatID, gotSender, gotModel string
		gotUsage                                   providers.UsageInfo
		recorded                                   bool
	)
	agent.SetUsageRecorder(func(
		_ context.Context, channel, chatID, senderID, model string, usage providers.UsageInfo,
	) {
		gotChannel, gotChatID, gotSender, gotModel = channel, chatID, senderID, model
		gotUsage = usage
		recorded = true
	})

	filePath := filepath.Join(t.TempDir(), "voice.ogg")
	if err := os.WriteFile(filePath, []byte("data"), 0o600); err != nil {
		t.Fatalf("write temp file: %v", err)
	}
	acc := &speechAccumulator{
		file:      filePath,
		chatID:    "chat-1",
		speakerID: "speaker-1",
		sessionID: "sess-1",
		channel:   "discord",
	}

	agent.processUtterance(context.Background(), acc)

	if !recorded {
		t.Fatal("usage recorder was not called")
	}
	if gotChannel != "discord" || gotChatID != "chat-1" || gotSender != "speaker-1" || gotModel != "openrouter-stt" {
		t.Errorf("recorded = channel %q chat %q sender %q model %q", gotChannel, gotChatID, gotSender, gotModel)
	}
	if gotUsage.PromptTokens != 30 || gotUsage.CompletionTokens != 10 || gotUsage.TotalTokens != 40 ||
		gotUsage.CostUSD != 0.0002 || gotUsage.AudioSeconds != 4.5 || gotUsage.Requests != 1 {
		t.Errorf("recorded usage = %+v", gotUsage)
	}
}
