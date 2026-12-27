package protocoltypes

import (
	"reflect"
	"testing"
)

func TestUsageInfoTokenUsage(t *testing.T) {
	t.Run("converts every counter", func(t *testing.T) {
		got := (&UsageInfo{
			PromptTokens:        100,
			CompletionTokens:    50,
			TotalTokens:         150,
			CacheReadTokens:     40,
			CacheCreationTokens: 10,
			CostUSD:             0.25,
			Requests:            3,
			ContextTokens:       90,
			DurationMS:          1000,
			ElapsedMS:           2000,
			ToolDurationMS:      300,
			ToolCalls:           4,
			AverageTTFTMS:       120,
		}).TokenUsage()

		want := &TokenUsage{
			InputTokens:         100,
			OutputTokens:        50,
			TotalTokens:         150,
			CacheReadTokens:     40,
			CacheCreationTokens: 10,
			CostUSD:             0.25,
			Requests:            3,
			ContextTokens:       90,
			DurationMS:          1000,
			ElapsedMS:           2000,
			ToolDurationMS:      300,
			ToolCalls:           4,
			AverageTTFTMS:       120,
		}
		if got == nil || *got != *want {
			t.Fatalf("TokenUsage() = %+v, want %+v", got, want)
		}
	})

	t.Run("derives a missing total", func(t *testing.T) {
		got := (&UsageInfo{PromptTokens: 100, CompletionTokens: 25}).TokenUsage()
		if got == nil || got.TotalTokens != 125 {
			t.Fatalf("TokenUsage() = %+v, want total 125", got)
		}
	})

	t.Run("nil and empty reports convert to nil", func(t *testing.T) {
		var nilUsage *UsageInfo
		if got := nilUsage.TokenUsage(); got != nil {
			t.Fatalf("nil UsageInfo.TokenUsage() = %+v, want nil", got)
		}
		if got := (&UsageInfo{}).TokenUsage(); got != nil {
			t.Fatalf("empty UsageInfo.TokenUsage() = %+v, want nil", got)
		}
	})
}

func TestUsageInfoAddCall(t *testing.T) {
	var total UsageInfo
	total.AddCall(&UsageInfo{
		PromptTokens:     100,
		CompletionTokens: 20,
		CacheReadTokens:  30,
		CostUSD:          0.01,
		DurationMS:       500,
	})
	total.AddCall(&UsageInfo{
		PromptTokens:     50,
		CompletionTokens: 5,
		TotalTokens:      55,
		CostUSD:          0.02,
		DurationMS:       250,
	})

	want := UsageInfo{
		PromptTokens:     150,
		CompletionTokens: 25,
		TotalTokens:      175, // 120 from the first call's derived total + 55
		CacheReadTokens:  30,
		CostUSD:          0.03,
		DurationMS:       750,
		Requests:         2,
	}
	if !reflect.DeepEqual(total, want) {
		t.Fatalf("AddCall() = %+v, want %+v", total, want)
	}
}

func TestUsageInfoTotalOrSum(t *testing.T) {
	if got := (UsageInfo{PromptTokens: 10, CompletionTokens: 5}).TotalOrSum(); got != 15 {
		t.Fatalf("TotalOrSum() = %d, want 15", got)
	}
	if got := (UsageInfo{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 99}).TotalOrSum(); got != 99 {
		t.Fatalf("TotalOrSum() = %d, want 99", got)
	}
}
