package agent

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/audio/asr"
	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/memory"
	"github.com/afjcjsbx/picoclaw/pkg/usage"
)

type usageReportingTranscriber struct {
	resp *asr.TranscriptionResponse
}

func (u *usageReportingTranscriber) Name() string { return "usage-whisper" }

func (u *usageReportingTranscriber) Transcribe(
	context.Context, string,
) (*asr.TranscriptionResponse, error) {
	copied := *u.resp
	return &copied, nil
}

func TestPrepareInboundMessageRecordsTranscriptionUsage(t *testing.T) {
	cfg, store, ref := audioNativeTestConfig(t, &config.ModelConfig{
		ModelName: "text-model",
		Provider:  "openai",
		Model:     "gpt-5.4",
	})
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &simpleMockProvider{response: "ok"})
	al.SetMediaStore(store)
	al.SetTranscriber(&usageReportingTranscriber{resp: &asr.TranscriptionResponse{
		Text:  "hello",
		Model: "openrouter-stt",
		Usage: &asr.TranscriptionUsage{
			Seconds:      9.2,
			TotalTokens:  113,
			InputTokens:  83,
			OutputTokens: 30,
			CostUSD:      0.000508,
		},
		GenerationID: "gen-stt-123",
	}})

	msg := testInboundMessage(bus.InboundMessage{
		Channel:  "telegram",
		ChatID:   "chat-1",
		SenderID: "user-1",
		Content:  "[voice]",
		Media:    []string{ref},
	})
	got := al.prepareInboundMessageForAgent(context.Background(), msg)
	if got.Content != "[voice: hello]" {
		t.Fatalf("content = %q, want transcribed annotation", got.Content)
	}

	dir := filepath.Join(cfg.Agents.Defaults.Workspace, "sessions")
	entries, err := memory.ReadSessionUsage(dir)
	if err != nil {
		t.Fatalf("ReadSessionUsage: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("session usage entries = %d, want 1", len(entries))
	}
	summary := entries[0].Usage
	if summary.Requests != 1 || summary.Turns != 0 || summary.InputTokens != 83 ||
		summary.OutputTokens != 30 || summary.TotalTokens != 113 ||
		summary.CostUSD != 0.000508 || summary.AudioSeconds != 9.2 {
		t.Fatalf("session usage = %+v", summary.Totals)
	}
	if len(summary.Models) != 1 || summary.Models[0].Model != "openrouter-stt" {
		t.Fatalf("session models = %+v, want the STT model", summary.Models)
	}

	var ledger []usage.LedgerEntry
	if _, err := memory.ScanUsageLedger(dir, time.Time{}, func(e usage.LedgerEntry) {
		ledger = append(ledger, e)
	}); err != nil {
		t.Fatalf("ScanUsageLedger: %v", err)
	}
	if len(ledger) != 1 || ledger[0].Model != "openrouter-stt" ||
		ledger[0].Session != entries[0].Key || ledger[0].InputTokens != 83 ||
		ledger[0].CostUSD != 0.000508 || ledger[0].AudioSeconds != 9.2 {
		t.Fatalf("ledger = %+v", ledger)
	}
}
