package main

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func TestCleanEvalResults(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("eval_seahorse_s1.json")
	mustWrite("eval_full_s1.json")
	mustWrite("results.json")
	mustWrite("notes.txt")
	if err := os.Mkdir(filepath.Join(dir, "eval_dir.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := CleanEvalResults(dir); err != nil {
		t.Fatal(err)
	}
	for _, removed := range []string{"eval_seahorse_s1.json", "eval_full_s1.json", "results.json"} {
		if _, err := os.Stat(filepath.Join(dir, removed)); !os.IsNotExist(err) {
			t.Errorf("%s was not removed", removed)
		}
	}
	for _, kept := range []string{"notes.txt", "eval_dir.json"} {
		if _, err := os.Stat(filepath.Join(dir, kept)); err != nil {
			t.Errorf("%s should have been kept: %v", kept, err)
		}
	}
}

func TestParseModes(t *testing.T) {
	modes, err := parseModes("all")
	if err != nil {
		t.Fatal(err)
	}
	if len(modes) != 3 {
		t.Fatalf("all modes = %v, want 3", modes)
	}
	modes, err = parseModes("seahorse,full")
	if err != nil {
		t.Fatal(err)
	}
	if len(modes) != 2 || modes[0] != modeSeahorse || modes[1] != modeFull {
		t.Fatalf("modes = %v", modes)
	}
	if _, err := parseModes("bogus"); err == nil {
		t.Fatal("expected error for bogus mode")
	}
}

func TestAggregateResultsAndSavings(t *testing.T) {
	yes, no := true, false
	hit := 0.5
	fullResults := []EvalResult{
		{
			Mode:     modeFull,
			SampleID: "s1",
			QAResults: []QAResult{
				{
					Category: "1", Correct: &yes, TokenF1: 0.8, HitRate: &hit,
					Tokens: QATokens{
						Answer:      TokenUsage{Requests: 1, InputTokens: 1000, OutputTokens: 20},
						FirstAnswer: TokenUsage{Requests: 1, InputTokens: 1000, OutputTokens: 20},
					},
				},
				{
					Category: "2", Correct: &no, TokenF1: 0.2, HitRate: &hit,
					Tokens: QATokens{
						Answer:      TokenUsage{Requests: 1, InputTokens: 1000, OutputTokens: 30},
						FirstAnswer: TokenUsage{Requests: 1, InputTokens: 1000, OutputTokens: 30},
					},
				},
			},
		},
	}
	seaResults := []EvalResult{
		{
			Mode:       modeSeahorse,
			SampleID:   "s1",
			PrepTokens: TokenUsage{Requests: 2, InputTokens: 300, OutputTokens: 40},
			QAResults: []QAResult{
				{
					Category: "1", Correct: &yes, TokenF1: 0.8, HitRate: &hit,
					Tokens: QATokens{
						Answer:      TokenUsage{Requests: 1, InputTokens: 200, OutputTokens: 20},
						FirstAnswer: TokenUsage{Requests: 1, InputTokens: 200, OutputTokens: 20},
						Summarizer:  TokenUsage{Requests: 1, InputTokens: 50, OutputTokens: 10},
					},
				},
				{
					Category: "2", Correct: &yes, TokenF1: 0.6, HitRate: &hit,
					Tokens: QATokens{
						Answer:      TokenUsage{Requests: 1, InputTokens: 300, OutputTokens: 30},
						FirstAnswer: TokenUsage{Requests: 1, InputTokens: 300, OutputTokens: 30},
					},
				},
			},
		},
	}

	aggs := aggregateResults(append(append([]EvalResult{}, fullResults...), seaResults...))
	full := aggs[modeFull]
	sea := aggs[modeSeahorse]

	if full.AccuracyPct != 50 {
		t.Errorf("full accuracy = %.2f, want 50", full.AccuracyPct)
	}
	if sea.AccuracyPct != 100 {
		t.Errorf("seahorse accuracy = %.2f, want 100", sea.AccuracyPct)
	}
	if sea.TotalQuestions != 2 || sea.JudgedQuestions != 2 || sea.CorrectQuestions != 2 {
		t.Errorf("sea counts = %+v", sea)
	}
	if sea.ContextTokens != 500 {
		t.Errorf("sea context tokens = %d, want 500", sea.ContextTokens)
	}
	if sea.SummarizerContextTokens != 350 {
		t.Errorf("sea summarizer tokens = %d, want 350", sea.SummarizerContextTokens)
	}
	if sea.TotalContextTokens != 850 {
		t.Errorf("sea total tokens = %d, want 850", sea.TotalContextTokens)
	}
	wantSaved := (2000.0 - 500.0) / 2000.0 * 100
	if sea.TokensSavedPct == nil || math.Abs(*sea.TokensSavedPct-wantSaved) > 1e-9 {
		t.Errorf("sea tokens_saved_pct = %v, want %.2f", sea.TokensSavedPct, wantSaved)
	}
	if full.TokensSavedPct == nil || *full.TokensSavedPct != 0 {
		t.Errorf("full tokens_saved_pct = %v, want 0", full.TokensSavedPct)
	}
	if sea.BaselineMode != modeFull {
		t.Errorf("baseline = %q", sea.BaselineMode)
	}
	if len(sea.ByCategory) != 2 {
		t.Errorf("categories = %v", sea.ByCategory)
	}
	cm := sea.ByCategory["1"]
	if cm == nil || cm.CorrectCount != 1 || cm.JudgedCount != 1 || cm.QuestionCount != 1 {
		t.Errorf("cat1 = %+v", cm)
	}
	if cm.HitRate == nil || *cm.HitRate != 0.5 {
		t.Errorf("cat1 hit rate = %v", cm.HitRate)
	}

	// Without the full baseline savings stay nil.
	onlySea := aggregateResults(seaResults)
	if onlySea[modeSeahorse].TokensSavedPct != nil {
		t.Errorf("expected nil savings without full baseline")
	}
}

type fakeProvider struct {
	resp *providers.LLMResponse
}

func (f *fakeProvider) Chat(
	_ context.Context,
	_ []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	return f.resp, nil
}

func (f *fakeProvider) GetDefaultModel() string { return "fake-model" }

type errorProvider struct {
	reply string
	err   error
}

func (p *errorProvider) Chat(
	_ context.Context,
	_ []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	if p.err != nil {
		return nil, p.err
	}
	return &providers.LLMResponse{Content: p.reply}, nil
}

func (p *errorProvider) GetDefaultModel() string { return "error-model" }

func TestValidateFullBaseline(t *testing.T) {
	if err := validateFullBaseline(countingSnapshot{}); err != nil {
		t.Fatalf("healthy baseline rejected: %v", err)
	}
	overflow := countingSnapshot{contextOverflows: 1}
	if err := validateFullBaseline(overflow); err == nil || !strings.Contains(err.Error(), "context window") {
		t.Fatalf("overflow error = %v, want context window rejection", err)
	}
	compacted := countingSnapshot{summarizer: TokenUsage{Requests: 1}}
	if err := validateFullBaseline(compacted); err == nil || !strings.Contains(err.Error(), "summarization") {
		t.Fatalf("compaction error = %v, want summarization rejection", err)
	}
}

func TestCountingProviderRecordsContextOverflow(t *testing.T) {
	cp := newCountingProvider(&errorProvider{err: context.DeadlineExceeded}, false)
	if _, err := cp.Chat(context.Background(), []providers.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "hello"},
	}, nil, "m", nil); err == nil {
		t.Fatal("expected error")
	}
	if got := cp.snapshot().contextOverflows; got != 0 {
		t.Fatalf("deadline error counted as context overflow: %d", got)
	}

	cp = newCountingProvider(&errorProvider{err: errors.New("maximum context length exceeded")}, false)
	if _, err := cp.Chat(context.Background(), []providers.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "hello"},
	}, nil, "m", nil); err == nil {
		t.Fatal("expected error")
	}
	if got := cp.snapshot().contextOverflows; got != 1 {
		t.Fatalf("context overflows = %d, want 1", got)
	}
}

func TestAggregateCountsJudgeFailuresAsIncorrect(t *testing.T) {
	yes := true
	results := []EvalResult{{
		Mode:     modeSeahorse,
		SampleID: "s1",
		QAResults: []QAResult{
			{
				Category: "1",
				Correct:  &yes,
				TokenF1:  1,
				Tokens:   QATokens{Answer: TokenUsage{Requests: 1, InputTokens: 100}},
			},
			{
				Category: "1", Correct: nil, TokenF1: 0, JudgeError: "judge timed out",
				Tokens: QATokens{Answer: TokenUsage{Requests: 1, InputTokens: 100}},
			},
		},
	}}
	agg := aggregateResults(results)[modeSeahorse]
	if agg.TotalQuestions != 2 || agg.JudgedQuestions != 1 || agg.JudgeFailures != 1 {
		t.Fatalf("counts = total=%d judged=%d failures=%d, want 2/1/1",
			agg.TotalQuestions, agg.JudgedQuestions, agg.JudgeFailures)
	}
	if agg.AccuracyPct != 50 {
		t.Fatalf("accuracy = %.2f, want 50 (judge failure counted incorrect)", agg.AccuracyPct)
	}
	cat := agg.ByCategory["1"]
	if cat == nil || cat.AccuracyPct != 50 || cat.JudgeFailures != 1 {
		t.Fatalf("category = %+v, want 50%% with 1 judge failure", cat)
	}
}

func TestCountingProviderSplitsAnswerAndSummarizer(t *testing.T) {
	fake := &fakeProvider{resp: &providers.LLMResponse{
		Content: "ok",
		Usage:   &providers.UsageInfo{PromptTokens: 100, CompletionTokens: 10, TotalTokens: 110},
	}}
	cp := newCountingProvider(fake, true)

	// Answer call: system + user, even without tools.
	if _, err := cp.Chat(context.Background(), []providers.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "hello"},
	}, nil, "m", nil); err != nil {
		t.Fatal(err)
	}
	// Summarizer call: single user message, no tools.
	if _, err := cp.Chat(context.Background(), []providers.Message{
		{Role: "user", Content: "summarize this"},
	}, nil, "m", nil); err != nil {
		t.Fatal(err)
	}
	snap := cp.snapshot()
	if snap.answer.Requests != 1 || snap.answer.InputTokens != 100 || snap.answer.OutputTokens != 10 {
		t.Errorf("answer usage = %+v", snap.answer)
	}
	if snap.firstAnswer.Requests != 1 || snap.firstAnswer.InputTokens != 100 {
		t.Errorf("first answer usage = %+v", snap.firstAnswer)
	}
	if snap.summarizer.Requests != 1 || snap.summarizer.InputTokens != 100 || snap.summarizer.OutputTokens != 10 {
		t.Errorf("summarizer usage = %+v", snap.summarizer)
	}
	if !strings.Contains(snap.promptText, "sys") || !strings.Contains(snap.promptText, "hello") {
		t.Errorf("prompt text = %q", snap.promptText)
	}
}

func TestTokenUsageHandlesPartialProviderUsage(t *testing.T) {
	tests := []struct {
		name        string
		usage       *providers.UsageInfo
		wantInput   bool
		wantOutput  bool
		wantMissing int
	}{
		{
			name:        "missing prompt tokens",
			usage:       &providers.UsageInfo{CompletionTokens: 10},
			wantInput:   true,
			wantOutput:  true,
			wantMissing: 1,
		},
		{
			name:        "prompt only with total",
			usage:       &providers.UsageInfo{PromptTokens: 100, TotalTokens: 120},
			wantInput:   true,
			wantOutput:  true,
			wantMissing: 0,
		},
		{
			name:        "total only",
			usage:       &providers.UsageInfo{TotalTokens: 50},
			wantInput:   true,
			wantOutput:  true,
			wantMissing: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cp := newCountingProvider(&fakeProvider{
				resp: &providers.LLMResponse{Content: "ok", Usage: tt.usage},
			}, false)
			if _, err := cp.Chat(context.Background(), []providers.Message{
				{Role: "system", Content: "sys"},
				{Role: "user", Content: "hello"},
			}, nil, "m", nil); err != nil {
				t.Fatal(err)
			}
			snap := cp.snapshot()
			if tt.wantInput && snap.answer.InputTokens <= 0 {
				t.Errorf("InputTokens = %d, want > 0", snap.answer.InputTokens)
			}
			if tt.wantOutput && snap.answer.OutputTokens <= 0 {
				t.Errorf("OutputTokens = %d, want > 0", snap.answer.OutputTokens)
			}
			if snap.answer.MissingUsage != tt.wantMissing {
				t.Errorf("MissingUsage = %d, want %d", snap.answer.MissingUsage, tt.wantMissing)
			}
		})
	}
}

func TestCountingProviderFallsBackToEstimator(t *testing.T) {
	fake := &fakeProvider{resp: &providers.LLMResponse{Content: "answer text"}}
	cp := newCountingProvider(fake, false)
	if _, err := cp.Chat(context.Background(), []providers.Message{
		{Role: "system", Content: "system prompt"},
		{Role: "user", Content: "some question"},
	}, nil, "m", nil); err != nil {
		t.Fatal(err)
	}
	snap := cp.snapshot()
	if snap.answer.Requests != 1 || snap.answer.MissingUsage != 1 {
		t.Errorf("answer = %+v, want missing usage fallback", snap.answer)
	}
	if snap.answer.InputTokens == 0 || snap.answer.OutputTokens == 0 {
		t.Errorf("answer token estimates = %+v, want > 0", snap.answer)
	}
}

func TestOpenCodeGoJudgeOptions(t *testing.T) {
	oldModel, oldProvider, oldBase, oldKey := flagModel, flagProvider, flagAPIBase, flagAPIKey
	oldJudgeModel, oldJudgeProvider, oldJudgeBase, oldJudgeKey :=
		flagJudgeModel, flagJudgeProvider, flagJudgeAPIBase, flagJudgeAPIKey
	oldTimeout, oldRetries := flagTimeout, flagRetries
	t.Cleanup(func() {
		flagModel, flagProvider, flagAPIBase, flagAPIKey = oldModel, oldProvider, oldBase, oldKey
		flagJudgeModel, flagJudgeProvider, flagJudgeAPIBase, flagJudgeAPIKey =
			oldJudgeModel, oldJudgeProvider, oldJudgeBase, oldJudgeKey
		flagTimeout, flagRetries = oldTimeout, oldRetries
	})
	flagModel = "glm-5.3-flash"
	flagProvider = "opencode-go"
	flagAPIBase = "https://opencode.ai/inference/go"
	flagAPIKey = "k"
	flagJudgeModel, flagJudgeProvider, flagJudgeAPIBase, flagJudgeAPIKey = "", "", "", ""
	flagTimeout, flagRetries = 120, 3

	opts, err := buildLLMOptions()
	if err != nil {
		t.Fatal(err)
	}
	if opts.Provider != "opencode-go" || opts.BaseURL != "https://opencode.ai/inference/go" {
		t.Errorf("answer opts = %+v", opts)
	}
	judge := buildJudgeLLMOptions(opts)
	if judge.Provider != "opencode-go" || judge.Model != "glm-5.3-flash" {
		t.Errorf("judge = %+v, want inherited opencode-go/glm-5.3-flash", judge)
	}
	if judge.BaseURL != "https://opencode.ai/inference/go" {
		t.Errorf("judge base = %q, want unmodified answer base", judge.BaseURL)
	}

	// Explicit judge provider/base/model/key override the answer settings.
	flagJudgeProvider = "openai"
	flagJudgeAPIBase = "http://judge.local/v1"
	flagJudgeModel = "judge-model"
	flagJudgeAPIKey = "judge-key"
	judge = buildJudgeLLMOptions(opts)
	if judge.Provider != "openai" || judge.BaseURL != "http://judge.local/v1" ||
		judge.Model != "judge-model" || judge.APIKey != "judge-key" {
		t.Errorf("judge override = %+v", judge)
	}

	// Model IDs are normalized through the same provider factory as the agent.
	client, err := NewLLMClient(LLMClientOptions{
		Provider: "opencode-go",
		Model:    "opencode-go/glm-5.3-flash",
		BaseURL:  "https://opencode.ai/inference/go",
		APIKey:   "k",
		Timeout:  time.Second,
	})
	if err != nil {
		t.Fatalf("NewLLMClient: %v", err)
	}
	if client.model != "glm-5.3-flash" {
		t.Errorf("judge model ID = %q, want normalized glm-5.3-flash", client.model)
	}

	mc := benchModelConfig(opts)
	if mc.Provider != "opencode-go" || mc.APIBase != "https://opencode.ai/inference/go" {
		t.Errorf("model config = %+v", mc)
	}
}

func TestBuildLLMOptionsRejectsZeroRetries(t *testing.T) {
	oldModel, oldRetries := flagModel, flagRetries
	oldProvider, oldBase, oldTimeout := flagProvider, flagAPIBase, flagTimeout
	t.Cleanup(func() {
		flagModel, flagRetries = oldModel, oldRetries
		flagProvider, flagAPIBase, flagTimeout = oldProvider, oldBase, oldTimeout
	})
	flagModel = "test-model"
	flagRetries = 0
	flagProvider, flagAPIBase, flagTimeout = "", "", 120
	if _, err := buildLLMOptions(); err == nil || !strings.Contains(err.Error(), "--retries must be >= 1") {
		t.Fatalf("buildLLMOptions error = %v, want retry validation error", err)
	}
}

func TestBuildBenchConfigPropagatesRetries(t *testing.T) {
	opts := evalOptions{
		budget:    4000,
		maxTokens: 512,
		answer:    LLMClientOptions{Model: "test-model", BaseURL: "http://127.0.0.1:1/v1", MaxRetries: 5},
	}
	cfg := buildBenchConfig(t.TempDir(), modeSeahorse, opts)
	if got := cfg.Agents.Defaults.MaxLLMRetries; got != 5 {
		t.Fatalf("MaxLLMRetries = %d, want 5", got)
	}
}

func TestBuildBenchConfigModes(t *testing.T) {
	opts := evalOptions{
		budget:    4000,
		maxTokens: 512,
		answer:    LLMClientOptions{Model: "test-model", BaseURL: "http://127.0.0.1:1/v1", APIKey: "k"},
	}
	sea := buildBenchConfig(t.TempDir(), modeSeahorse, opts)
	if sea.Agents.Defaults.ContextManager != "seahorse" {
		t.Errorf("seahorse context manager = %q", sea.Agents.Defaults.ContextManager)
	}
	if sea.Agents.Defaults.ContextWindow != 4000 {
		t.Errorf("seahorse context window = %d", sea.Agents.Defaults.ContextWindow)
	}
	full := buildBenchConfig(t.TempDir(), modeFull, opts)
	if full.Agents.Defaults.ContextWindow != fullContextWindow {
		t.Errorf("full context window = %d, want %d", full.Agents.Defaults.ContextWindow, fullContextWindow)
	}
	if full.Agents.Defaults.ContextManager != "legacy" {
		t.Errorf("full context manager = %q, want legacy", full.Agents.Defaults.ContextManager)
	}
	legacy := buildBenchConfig(t.TempDir(), modeLegacy, opts)
	if legacy.Agents.Defaults.ContextManager != "legacy" || legacy.Agents.Defaults.ContextWindow != 4000 {
		t.Errorf("legacy config = %q/%d", legacy.Agents.Defaults.ContextManager, legacy.Agents.Defaults.ContextWindow)
	}
}
