package usage

import (
	"reflect"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func TestSummaryAddMessageSingleModel(t *testing.T) {
	var s Summary
	added := s.AddMessage("model-a", providers.UsageInfo{
		PromptTokens:     100,
		CompletionTokens: 20,
		TotalTokens:      120,
		CacheReadTokens:  40,
		CostUSD:          0.001,
		Requests:         2,
	})
	if !added {
		t.Fatal("AddMessage() = false, want true for a message with usage")
	}

	want := Totals{
		Requests:        2,
		Turns:           1,
		InputTokens:     100,
		OutputTokens:    20,
		TotalTokens:     120,
		CacheReadTokens: 40,
		CostUSD:         0.001,
	}
	if s.Totals != want {
		t.Fatalf("Totals = %+v, want %+v", s.Totals, want)
	}
	wantModels := []ModelTotals{{Model: "model-a", Totals: Totals{
		Requests:        2,
		Turns:           1,
		InputTokens:     100,
		OutputTokens:    20,
		TotalTokens:     120,
		CacheReadTokens: 40,
		CostUSD:         0.001,
	}}}
	if !reflect.DeepEqual(s.Models, wantModels) {
		t.Fatalf("Models = %+v, want %+v", s.Models, wantModels)
	}
}

func TestSummaryAddMessageSplitsMultiModelTurns(t *testing.T) {
	var s Summary
	s.AddMessage("fallback-name", providers.UsageInfo{
		ByModel: []providers.ModelUsage{
			{
				Model: "light",
				Usage: providers.UsageInfo{PromptTokens: 220, CompletionTokens: 20, TotalTokens: 240, Requests: 2},
			},
			{
				Model: "primary",
				Usage: providers.UsageInfo{
					PromptTokens:     300,
					CompletionTokens: 40,
					TotalTokens:      340,
					CostUSD:          0.01,
					Requests:         1,
				},
			},
		},
	})

	if s.Turns != 1 {
		t.Fatalf("Turns = %d, want 1 per message", s.Turns)
	}
	if s.Requests != 3 || s.InputTokens != 520 || s.OutputTokens != 60 || s.TotalTokens != 580 {
		t.Fatalf("Totals = %+v", s.Totals)
	}
	s.SortModels()
	if len(s.Models) != 2 || s.Models[0].Model != "primary" || s.Models[1].Model != "light" {
		t.Fatalf("Models = %+v, want primary first by total tokens", s.Models)
	}
	for _, m := range s.Models {
		if m.Turns != 1 {
			t.Fatalf("model %q Turns = %d, want 1", m.Model, m.Turns)
		}
	}
	if s.Models[1].Requests != 2 {
		t.Fatalf("light Requests = %d, want 2", s.Models[1].Requests)
	}
}

func TestSummaryAddMessageIgnoresEmptyUsage(t *testing.T) {
	var s Summary
	if s.AddMessage("model", providers.UsageInfo{}) {
		t.Fatal("AddMessage() = true for empty usage")
	}
	if !s.Empty() || len(s.Models) != 0 {
		t.Fatalf("summary = %+v, want empty", s)
	}
}

func TestSummaryMergeCombinesModelRows(t *testing.T) {
	var a, b Summary
	a.AddMessage("shared", providers.UsageInfo{PromptTokens: 10, CompletionTokens: 1, TotalTokens: 11})
	b.AddMessage("shared", providers.UsageInfo{PromptTokens: 20, CompletionTokens: 2, TotalTokens: 22})
	b.AddMessage("other", providers.UsageInfo{PromptTokens: 5, CompletionTokens: 1, TotalTokens: 6})

	a.Merge(b)
	if a.Turns != 3 || a.InputTokens != 35 || a.TotalTokens != 39 {
		t.Fatalf("merged totals = %+v", a.Totals)
	}
	if len(a.Models) != 2 {
		t.Fatalf("Models = %+v, want two rows", a.Models)
	}
	if a.Models[0].Model != "shared" || a.Models[0].InputTokens != 30 || a.Models[0].Turns != 2 {
		t.Fatalf("shared row = %+v", a.Models[0])
	}
}

func TestFromMessagesIgnoresMessagesWithoutUsage(t *testing.T) {
	summary := FromMessages([]providers.Message{
		{Role: "user", Content: "hi"},
		{
			Role:      "assistant",
			Content:   "hello",
			ModelName: "m",
			Usage:     &providers.UsageInfo{PromptTokens: 7, CompletionTokens: 3, TotalTokens: 10},
		},
	})
	if summary.Turns != 1 || summary.TotalTokens != 10 {
		t.Fatalf("FromMessages() = %+v", summary.Totals)
	}
}

func TestTotalsFreshInputTokensNeverNegative(t *testing.T) {
	totals := Totals{InputTokens: 10, CacheReadTokens: 20}
	if got := totals.FreshInputTokens(); got != 0 {
		t.Fatalf("FreshInputTokens() = %d, want 0", got)
	}
}

func TestTotalsInputBreakdownShowsShares(t *testing.T) {
	totals := Totals{InputTokens: 1500, CacheReadTokens: 1000, CacheCreationTokens: 100}
	want := "1,500 tokens — fresh 400 (26.7%) · cache read 1,000 (66.7%) · cache write 100 (6.7%)"
	if got := totals.InputBreakdown(); got != want {
		t.Fatalf("InputBreakdown() = %q, want %q", got, want)
	}
}

func TestTotalsInputBreakdownOmitsSharesWithoutCache(t *testing.T) {
	totals := Totals{InputTokens: 1200}
	if got := totals.InputBreakdown(); got != "1,200 tokens" {
		t.Fatalf("InputBreakdown() = %q, want no cache split", got)
	}
}

func TestTotalsOutputBreakdownShowsReasoningShare(t *testing.T) {
	totals := Totals{OutputTokens: 1000, ReasoningTokens: 250}
	want := "1,000 tokens — answer 750 (75.0%) · reasoning 250 (25.0%)"
	if got := totals.OutputBreakdown(); got != want {
		t.Fatalf("OutputBreakdown() = %q, want %q", got, want)
	}
}

func TestTotalsOutputBreakdownOmitsSplitWithoutReasoning(t *testing.T) {
	totals := Totals{OutputTokens: 300}
	if got := totals.OutputBreakdown(); got != "300 tokens" {
		t.Fatalf("OutputBreakdown() = %q, want no reasoning split", got)
	}
}

func TestSummaryAddMessageCountsReasoning(t *testing.T) {
	var summary Summary
	summary.AddMessage("m", providers.UsageInfo{CompletionTokens: 100, ReasoningTokens: 40})
	summary.AddMessage("m", providers.UsageInfo{CompletionTokens: 50, ReasoningTokens: 10})

	if summary.ReasoningTokens != 50 || summary.Models[0].ReasoningTokens != 50 {
		t.Fatalf("reasoning = %d (model %d), want 50", summary.ReasoningTokens, summary.Models[0].ReasoningTokens)
	}
}

func TestFormatShare(t *testing.T) {
	cases := []struct {
		tokens, input int
		want          string
	}{
		{0, 100, "0%"},
		{1, 1_000_000, "<0.1%"},
		{5, 1000, "0.5%"},
		{1000, 1000, "100.0%"},
	}
	for _, tc := range cases {
		if got := formatShare(tc.tokens, tc.input); got != tc.want {
			t.Fatalf("formatShare(%d, %d) = %q, want %q", tc.tokens, tc.input, got, tc.want)
		}
	}
}

func TestFormatTokens(t *testing.T) {
	cases := map[int]string{
		0:       "0",
		999:     "999",
		1000:    "1,000",
		1234567: "1,234,567",
		-1234:   "-1,234",
	}
	for in, want := range cases {
		if got := FormatTokens(in); got != want {
			t.Fatalf("FormatTokens(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestSummaryAddCallDoesNotCountTurn(t *testing.T) {
	var s Summary
	u := providers.UsageInfo{
		PromptTokens:     83,
		CompletionTokens: 30,
		TotalTokens:      113,
		CostUSD:          0.000508,
		AudioSeconds:     9.2,
	}
	if !s.AddCall("openrouter-stt", u) {
		t.Fatal("AddCall() = false, want true")
	}
	if s.Requests != 1 || s.Turns != 0 || s.InputTokens != 83 || s.OutputTokens != 30 ||
		s.TotalTokens != 113 || s.CostUSD != 0.000508 || s.AudioSeconds != 9.2 {
		t.Fatalf("Totals = %+v", s.Totals)
	}
	if len(s.Models) != 1 || s.Models[0].Model != "openrouter-stt" || s.Models[0].Turns != 0 {
		t.Fatalf("Models = %+v", s.Models)
	}
	if s.AddCall("empty", providers.UsageInfo{}) {
		t.Fatal("AddCall() = true for empty usage")
	}
}

func TestFormatCost(t *testing.T) {
	cases := map[float64]string{
		0:       "not reported",
		0.00005: "<$0.0001",
		0.014:   "$0.0140",
		1.5:     "$1.50",
	}
	for in, want := range cases {
		if got := FormatCost(in); got != want {
			t.Fatalf("FormatCost(%v) = %q, want %q", in, got, want)
		}
	}
}
