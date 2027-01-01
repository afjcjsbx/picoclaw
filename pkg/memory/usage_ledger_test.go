package memory

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/usage"
)

// readLedger collects what ScanUsageLedger streams.
func readLedger(dir string, since time.Time) ([]usage.LedgerEntry, time.Time, error) {
	var entries []usage.LedgerEntry
	first, err := ScanUsageLedger(dir, since, func(e usage.LedgerEntry) { entries = append(entries, e) })
	return entries, first, err
}

func TestLedgerRecordsOneEntryPerUsageMessage(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

	msg := timedUsageMessage(at, "model-a", 100, 10)
	msg.Usage.CacheReadTokens = 60
	msg.Usage.ReasoningTokens = 4
	for _, m := range []providers.Message{
		msg,
		{Role: "user", Content: "no usage here"},
		timedUsageMessage(at.Add(time.Hour), "model-b", 200, 20),
	} {
		if err := store.AddFullMessage(ctx, "s", m); err != nil {
			t.Fatalf("AddFullMessage: %v", err)
		}
	}

	entries, first, err := readLedger(store.dir, time.Time{})
	if err != nil {
		t.Fatalf("ScanUsageLedger: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2 (messages without usage are skipped)", len(entries))
	}
	if !first.Equal(at) {
		t.Errorf("first = %v, want %v", first, at)
	}
	e := entries[0]
	if e.Session != "s" || e.Model != "model-a" || !e.Time.Equal(at) {
		t.Errorf("entry = %+v", e)
	}
	if e.InputTokens != 100 || e.OutputTokens != 10 || e.CacheReadTokens != 60 || e.ReasoningTokens != 4 {
		t.Errorf("entry totals = %+v", e.Totals)
	}
}

func TestLedgerSplitsMessageByModel(t *testing.T) {
	store := newTestStore(t)
	msg := timedUsageMessage(time.Now(), "ignored", 0, 0)
	msg.Usage = &providers.UsageInfo{
		PromptTokens: 30, CompletionTokens: 3, TotalTokens: 33,
		ByModel: []providers.ModelUsage{
			{Model: "light", Usage: providers.UsageInfo{PromptTokens: 10, CompletionTokens: 1, TotalTokens: 11}},
			{Model: "heavy", Usage: providers.UsageInfo{PromptTokens: 20, CompletionTokens: 2, TotalTokens: 22}},
		},
	}
	if err := store.AddFullMessage(context.Background(), "s", msg); err != nil {
		t.Fatalf("AddFullMessage: %v", err)
	}

	entries, _, err := readLedger(store.dir, time.Time{})
	if err != nil {
		t.Fatalf("ScanUsageLedger: %v", err)
	}
	if len(entries) != 2 || entries[0].Model != "light" || entries[1].Model != "heavy" {
		t.Fatalf("entries = %+v, want one per model", entries)
	}
}

func TestLedgerFiltersBySinceButKeepsFirst(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	recent := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{old, recent} {
		if err := store.AddFullMessage(ctx, "s", timedUsageMessage(at, "m", 10, 1)); err != nil {
			t.Fatalf("AddFullMessage: %v", err)
		}
	}

	entries, first, err := readLedger(store.dir, recent)
	if err != nil {
		t.Fatalf("ScanUsageLedger: %v", err)
	}
	if len(entries) != 1 || !entries[0].Time.Equal(recent) {
		t.Fatalf("entries = %+v, want only the recent one", entries)
	}
	if !first.Equal(old) {
		t.Errorf("first = %v, want %v", first, old)
	}
}

func TestLedgerSurvivesDeleteAndTruncate(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	if err := store.AddFullMessage(ctx, "s", usageMessage("m", 10, 1)); err != nil {
		t.Fatalf("AddFullMessage: %v", err)
	}
	if err := store.TruncateHistory(ctx, "s", 0); err != nil {
		t.Fatalf("TruncateHistory: %v", err)
	}
	if err := store.DeleteSession(ctx, "s"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}

	entries, _, err := readLedger(store.dir, time.Time{})
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %d, err = %v; want the spend to outlive the session", len(entries), err)
	}
}

func TestLedgerSkipsMalformedLinesAndMissingFile(t *testing.T) {
	dir := t.TempDir()
	if entries, first, err := readLedger(dir, time.Time{}); err != nil || len(entries) != 0 || !first.IsZero() {
		t.Fatalf("missing ledger = %v, %v, %v; want empty", entries, first, err)
	}

	body := `{"ts":"2026-11-20T10:00:00Z","session":"s","model":"m","requests":1,"input_tokens":5}` + "\n" +
		`{"ts":"2026-11-20T10:00:` + "\n" +
		"not json\n"
	if err := os.WriteFile(ledgerPath(dir), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, _, err := readLedger(dir, time.Time{})
	if err != nil || len(entries) != 1 || entries[0].InputTokens != 5 {
		t.Fatalf("entries = %+v, err = %v; want the one intact line", entries, err)
	}
}

func TestLedgerFileIsNotASession(t *testing.T) {
	store := newTestStore(t)
	if err := store.AddFullMessage(context.Background(), "s", usageMessage("m", 10, 1)); err != nil {
		t.Fatalf("AddFullMessage: %v", err)
	}

	if keys := store.ListSessions(); len(keys) != 1 || keys[0] != "s" {
		t.Fatalf("ListSessions = %v, want only s", keys)
	}
	entries, err := ReadSessionUsage(store.dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("ReadSessionUsage = %d entries, err = %v; want 1", len(entries), err)
	}
}

func TestRecordUsageRecordsStandaloneCallInCountersAndLedger(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	before := time.Now()

	u := providers.UsageInfo{
		PromptTokens:     83,
		CompletionTokens: 30,
		TotalTokens:      113,
		CostUSD:          0.000508,
		AudioSeconds:     9.2,
	}
	if err := store.RecordUsage(ctx, "s", "openrouter-stt", u); err != nil {
		t.Fatalf("RecordUsage: %v", err)
	}

	got := mustSessionUsage(t, store, "s")
	if got.Requests != 1 || got.Turns != 0 || got.InputTokens != 83 || got.OutputTokens != 30 ||
		got.TotalTokens != 113 || got.CostUSD != 0.000508 || got.AudioSeconds != 9.2 {
		t.Fatalf("session usage = %+v", got.Totals)
	}
	if len(got.Models) != 1 || got.Models[0].Model != "openrouter-stt" ||
		got.Models[0].InputTokens != 83 || got.Models[0].Turns != 0 {
		t.Fatalf("models = %+v", got.Models)
	}

	entries, first, err := readLedger(store.dir, time.Time{})
	if err != nil {
		t.Fatalf("ScanUsageLedger: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("ledger entries = %d, want 1", len(entries))
	}
	e := entries[0]
	if e.Session != "s" || e.Model != "openrouter-stt" || e.InputTokens != 83 || e.OutputTokens != 30 ||
		e.TotalTokens != 113 || e.CostUSD != 0.000508 || e.AudioSeconds != 9.2 ||
		e.Requests != 1 || e.Turns != 0 {
		t.Fatalf("entry = %+v", e)
	}
	if e.Time.Before(before) || first.IsZero() {
		t.Errorf("entry time = %v, first = %v; want recorded now", e.Time, first)
	}

	// A later assistant message keeps the standalone call in the counters.
	if addErr := store.AddFullMessage(ctx, "s", usageMessage("chat-model", 100, 10)); addErr != nil {
		t.Fatalf("AddFullMessage: %v", addErr)
	}
	combined := mustSessionUsage(t, store, "s")
	if combined.Requests != 2 || combined.Turns != 1 || combined.InputTokens != 183 ||
		combined.TotalTokens != 223 || combined.AudioSeconds != 9.2 {
		t.Fatalf("combined usage = %+v", combined.Totals)
	}
	if len(combined.Models) != 2 {
		t.Fatalf("combined models = %+v, want STT and chat rows", combined.Models)
	}

	rows, err := ReadSessionUsage(store.dir)
	if err != nil {
		t.Fatalf("ReadSessionUsage: %v", err)
	}
	if len(rows) != 1 || rows[0].Key != "s" || rows[0].Usage.AudioSeconds != 9.2 {
		t.Fatalf("ReadSessionUsage = %+v", rows)
	}
}

func TestRecordUsageIgnoresEmptyUsageAndRequiresSession(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	if err := store.RecordUsage(ctx, "s", "m", providers.UsageInfo{}); err != nil {
		t.Fatalf("RecordUsage(empty): %v", err)
	}
	if got := mustSessionUsage(t, store, "s"); !got.Empty() {
		t.Fatalf("usage = %+v, want empty", got)
	}
	if entries, _, _ := readLedger(store.dir, time.Time{}); len(entries) != 0 {
		t.Fatalf("ledger entries = %+v, want none", entries)
	}
	if err := store.RecordUsage(ctx, " ", "m", providers.UsageInfo{TotalTokens: 1}); err == nil {
		t.Fatal("RecordUsage with empty session key = nil, want error")
	}
}
