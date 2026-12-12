package cliprovider

import (
	"reflect"
	"testing"
)

func TestCodexUsageInfo(t *testing.T) {
	got := (&codexUsage{
		InputTokens:       100,
		CachedInputTokens: 50,
		OutputTokens:      20,
	}).Info()

	want := &UsageInfo{
		PromptTokens:     150,
		CompletionTokens: 20,
		TotalTokens:      170,
		CacheReadTokens:  50,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("codexUsage.Info() = %+v, want %+v", got, want)
	}

	if got := (&codexUsage{}).Info(); got != nil {
		t.Fatalf("empty codexUsage.Info() = %+v, want nil", got)
	}
	var nilUsage *codexUsage
	if got := nilUsage.Info(); got != nil {
		t.Fatalf("nil codexUsage.Info() = %+v, want nil", got)
	}
}

func TestClaudeCLIUsageInfo(t *testing.T) {
	got := claudeCliUsageInfo{
		InputTokens:              100,
		OutputTokens:             20,
		CacheCreationInputTokens: 30,
		CacheReadInputTokens:     40,
	}.Info(0.5)

	want := &UsageInfo{
		PromptTokens:        170,
		CompletionTokens:    20,
		TotalTokens:         190,
		CacheReadTokens:     40,
		CacheCreationTokens: 30,
		CostUSD:             0.5,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("claudeCliUsageInfo.Info() = %+v, want %+v", got, want)
	}

	if got := (claudeCliUsageInfo{}).Info(0); got != nil {
		t.Fatalf("empty claudeCliUsageInfo.Info() = %+v, want nil", got)
	}
	if got := (claudeCliUsageInfo{}).Info(0.25); got == nil || got.CostUSD != 0.25 {
		t.Fatalf("cost-only claudeCliUsageInfo.Info() = %+v, want cost 0.25", got)
	}
}
