//go:build !no_seahorse && !mipsle && !netbsd && !(freebsd && arm)

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/agent"
	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

type fakeChatRequest struct {
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	Tools []json.RawMessage `json:"tools"`
}

func messageText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(raw)
}

func newFakeLLMServer(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	return newFakeLLMServerFailingOn(t, "")
}

func newFakeLLMServerFailingOn(t *testing.T, failSubstring string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req fakeChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var joined strings.Builder
		for _, m := range req.Messages {
			joined.WriteString(messageText(m.Content))
			joined.WriteByte('\n')
		}
		promptText := joined.String()
		if failSubstring != "" && strings.Contains(promptText, failSubstring) {
			http.Error(w, "simulated sample failure", http.StatusBadRequest)
			return
		}
		promptTokens := len(promptText) / 4
		if promptTokens < 1 {
			promptTokens = 1
		}

		content := "Paris"
		lower := strings.ToLower(promptText)
		switch {
		case strings.Contains(lower, "is the model response correct?") ||
			strings.Contains(lower, "does the model correctly identify the question as unanswerable?"):
			content = "yes"
		case len(req.Messages) == 1 && req.Messages[0].Role == "user" && len(req.Tools) == 0:
			content = "Summary: blue."
		}
		completionTokens := len(content) / 4
		if completionTokens < 1 {
			completionTokens = 1
		}
		resp := map[string]any{
			"id":      "chatcmpl-test",
			"object":  "chat.completion",
			"created": 1,
			"model":   "test-model",
			"choices": []map[string]any{{
				"index": 0,
				"message": map[string]any{
					"role":    "assistant",
					"content": content,
				},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{
				"prompt_tokens":     promptTokens,
				"completion_tokens": completionTokens,
				"total_tokens":      promptTokens + completionTokens,
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestSeahorseModeUsesSeahorseContextManager(t *testing.T) {
	opts := evalOptions{
		budget:    4000,
		maxTokens: 512,
		answer: LLMClientOptions{
			Model: "test-model", BaseURL: "http://127.0.0.1:1/v1", APIKey: "k",
		},
	}
	cfg := buildBenchConfig(t.TempDir(), modeSeahorse, opts)
	msgBus := bus.NewMessageBus()
	al := agent.NewAgentLoop(cfg, msgBus, &fakeProvider{resp: &providers.LLMResponse{Content: "ok"}})
	defer func() {
		al.Close()
		msgBus.Close()
	}()
	if got := al.ContextManagerKind(); got != modeSeahorse {
		t.Fatalf("seahorse mode context manager = %q, want %q", got, modeSeahorse)
	}
}

func TestEvaluateModeContinuesAfterSampleFailure(t *testing.T) {
	server, _ := newFakeLLMServerFailingOn(t, "POISON_SAMPLE")
	base := server.URL + "/v1"
	opts := evalOptions{
		dataset:           DatasetLoCoMo,
		budget:            4000,
		maxTokens:         512,
		concurrency:       1,
		sampleConcurrency: 2,
		answer: LLMClientOptions{
			BaseURL: base, Model: "test-model", APIKey: "k",
			Timeout: 10 * time.Second, MaxRetries: 0,
		},
		judge: LLMClientOptions{
			BaseURL: base, Model: "test-model", APIKey: "k",
			Timeout: 10 * time.Second, MaxRetries: 0,
		},
	}
	makeConv := func(id, text string) Conversation {
		return Conversation{
			ID: id,
			Turns: []Turn{
				{Role: "user", Text: text, CreatedAt: time.Date(2023, 5, 8, 13, 56, 0, 0, time.UTC)},
			},
			Questions: []Question{{
				ID: id + ":q0", Text: "What is the answer?", PromptText: "What is the answer?",
				GoldAnswer: "Paris", Category: "1",
			}},
		}
	}
	convs := []Conversation{
		makeConv("good", "A normal conversation."),
		makeConv("bad", "POISON_SAMPLE causes a failing request."),
	}
	results, err := evaluateMode(context.Background(), DatasetLoCoMo, convs, modeFull, opts)
	if err == nil || !strings.Contains(err.Error(), "bad") {
		t.Fatalf("evaluateMode error = %v, want failure for bad sample", err)
	}
	if len(results) != 1 || results[0].SampleID != "good" {
		t.Fatalf("results = %+v, want only the good sample", results)
	}
}

func TestEvaluateModeEndToEndWithFakeServer(t *testing.T) {
	server, _ := newFakeLLMServer(t)
	base := server.URL + "/v1"
	opts := evalOptions{
		dataset:     DatasetLoCoMo,
		budget:      4000,
		maxTokens:   512,
		concurrency: 1,
		answer: LLMClientOptions{
			BaseURL: base, Model: "test-model", APIKey: "k",
			Timeout: 10 * time.Second, MaxRetries: 0,
		},
		judge: LLMClientOptions{
			BaseURL: base, Model: "test-model", APIKey: "k",
			Timeout: 10 * time.Second, MaxRetries: 0,
		},
	}

	start := time.Date(2023, 5, 8, 13, 56, 0, 0, time.UTC)
	conv := Conversation{ID: "conv-integration"}
	for i := 0; i < 44; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		conv.Turns = append(conv.Turns, Turn{
			Role: role,
			Text: fmt.Sprintf("turn number %d: this is a longer synthetic message with enough "+
				"words to carry a meaningful number of context tokens for compaction", i),
			CreatedAt: start.Add(time.Duration(i) * time.Minute),
		})
	}
	conv.Questions = []Question{
		{
			ID:         "conv-integration:qa0",
			Text:       "What is the answer?",
			PromptText: "What is the answer?",
			GoldAnswer: "Paris",
			Category:   "1",
		},
		{
			ID:         "conv-integration:qa1",
			Text:       "What is the second?",
			PromptText: "What is the second?",
			GoldAnswer: "Paris",
			Category:   "2",
		},
	}

	ctx := context.Background()
	seaResults, err := evaluateMode(ctx, DatasetLoCoMo, []Conversation{conv}, modeSeahorse, opts)
	if err != nil {
		t.Fatalf("seahorse evaluateMode: %v", err)
	}
	fullResults, err := evaluateMode(ctx, DatasetLoCoMo, []Conversation{conv}, modeFull, opts)
	if err != nil {
		t.Fatalf("full evaluateMode: %v", err)
	}
	if len(seaResults) != 1 || len(fullResults) != 1 {
		t.Fatalf("results = %d/%d, want 1/1", len(seaResults), len(fullResults))
	}

	sea := seaResults[0]
	if len(sea.QAResults) != 2 {
		t.Fatalf("seahorse QA results = %d, want 2", len(sea.QAResults))
	}
	for i, qa := range sea.QAResults {
		if qa.Correct == nil || !*qa.Correct {
			t.Errorf("seahorse answer %d not judged correct: %+v", i, qa)
		}
		if qa.Answer != "Paris" {
			t.Errorf("seahorse answer %d = %q, want Paris", i, qa.Answer)
		}
		if qa.Tokens.FirstAnswer.InputTokens == 0 || qa.Tokens.Answer.InputTokens == 0 {
			t.Errorf("seahorse answer %d input tokens = 0", i)
		}
	}
	// Each question runs in its own copied workspace: token usage must be
	// nearly identical (no previous Q/A leaking into the next question).
	diff := sea.QAResults[0].Tokens.FirstAnswer.InputTokens - sea.QAResults[1].Tokens.FirstAnswer.InputTokens
	if diff < 0 {
		diff = -diff
	}
	if diff > 5 {
		t.Errorf("per-question isolation broken: input tokens %d vs %d",
			sea.QAResults[0].Tokens.FirstAnswer.InputTokens, sea.QAResults[1].Tokens.FirstAnswer.InputTokens)
	}
	if sea.PrepTokens.Requests == 0 || sea.PrepTokens.InputTokens == 0 {
		t.Errorf("expected compaction prep tokens, got %+v", sea.PrepTokens)
	}
	full := fullResults[0]
	if full.PrepTokens.Requests != 0 {
		t.Errorf("full mode should not compact, prep tokens = %+v", full.PrepTokens)
	}
	for i, qa := range full.QAResults {
		if qa.Correct == nil || !*qa.Correct {
			t.Errorf("full answer %d not judged correct", i)
		}
		if qa.Tokens.FirstAnswer.InputTokens <= sea.QAResults[i].Tokens.FirstAnswer.InputTokens {
			t.Errorf("seahorse context tokens (%d) should be lower than full (%d) for question %d",
				sea.QAResults[i].Tokens.FirstAnswer.InputTokens, qa.Tokens.FirstAnswer.InputTokens, i)
		}
	}

	all := append(append([]EvalResult{}, seaResults...), fullResults...)
	aggs := aggregateResults(all)
	if aggs[modeSeahorse].AccuracyPct != 100 || aggs[modeFull].AccuracyPct != 100 {
		t.Errorf("accuracies = %.2f / %.2f, want 100/100",
			aggs[modeSeahorse].AccuracyPct, aggs[modeFull].AccuracyPct)
	}
	saved := aggs[modeSeahorse].TokensSavedPct
	if saved == nil || *saved <= 0 {
		t.Errorf("tokens_saved_pct = %v, want > 0", saved)
	}
	if aggs[modeSeahorse].SummarizerContextTokens == 0 {
		t.Errorf("expected summarizer context tokens to be recorded")
	}

	outDir := t.TempDir()
	if saveErr := SaveResults(all, outDir); saveErr != nil {
		t.Fatalf("SaveResults: %v", saveErr)
	}
	if saveErr := SaveAggregated(all, outDir); saveErr != nil {
		t.Fatalf("SaveAggregated: %v", saveErr)
	}
	raw, err := os.ReadFile(filepath.Join(outDir, "results.json"))
	if err != nil {
		t.Fatalf("read results.json: %v", err)
	}
	var savedJSON map[string]map[string]any
	if unmarshalErr := json.Unmarshal(raw, &savedJSON); unmarshalErr != nil {
		t.Fatalf("unmarshal results.json: %v", unmarshalErr)
	}
	seaJSON, ok := savedJSON[modeSeahorse]
	if !ok {
		t.Fatalf("results.json missing seahorse mode: %s", raw)
	}
	for _, key := range []string{"context_tokens", "tokens_saved_pct", "accuracy_pct"} {
		if _, ok := seaJSON[key]; !ok {
			t.Errorf("results.json seahorse missing %q: %s", key, raw)
		}
	}
	if savedJSON[modeFull]["tokens_saved_pct"] != float64(0) {
		t.Errorf("full tokens_saved_pct = %v, want 0", savedJSON[modeFull]["tokens_saved_pct"])
	}
	loaded, err := LoadEvalResults(outDir)
	if err != nil {
		t.Fatalf("LoadEvalResults: %v", err)
	}
	if len(loaded) != 2 {
		t.Errorf("LoadEvalResults = %d, want 2", len(loaded))
	}
}
