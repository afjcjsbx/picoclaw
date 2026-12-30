package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

const (
	modeSeahorse = "seahorse"
	modeLegacy   = "legacy"
	modeFull     = "full"
)

type evalOptions struct {
	dataset           string
	outDir            string
	modes             []string
	budget            int
	maxTokens         int
	maxSamples        int
	limit             int
	concurrency       int
	sampleConcurrency int
	answer            LLMClientOptions
	judge             LLMClientOptions
}

// EvalResult holds per-sample evaluation results for one mode.
type EvalResult struct {
	Mode       string     `json:"mode"`
	Dataset    string     `json:"dataset"`
	SampleID   string     `json:"sampleId"`
	QAResults  []QAResult `json:"qaResults"`
	PrepTokens TokenUsage `json:"prep_tokens"`
	Agg        AggMetrics `json:"aggregated"`
}

// QAResult holds metrics and raw output for a single QA pair.
type QAResult struct {
	QuestionID   string   `json:"question_id"`
	Question     string   `json:"question"`
	Category     string   `json:"category"`
	GoldAnswer   string   `json:"gold_answer"`
	Answer       string   `json:"answer"`
	JudgeRaw     string   `json:"judge_raw,omitempty"`
	JudgeError   string   `json:"judge_error,omitempty"`
	Correct      *bool    `json:"correct"`
	IsAbstention bool     `json:"is_abstention,omitempty"`
	TokenF1      float64  `json:"token_f1"`
	HitRate      *float64 `json:"hit_rate,omitempty"`
	Tokens       QATokens `json:"tokens"`
}

// QATokens splits the token usage of one question into answer-phase calls,
// the initial answer call, and any compaction/summarizer calls triggered while
// answering it.
type QATokens struct {
	Answer      TokenUsage `json:"answer"`
	FirstAnswer TokenUsage `json:"first_answer"`
	Summarizer  TokenUsage `json:"summarizer"`
}

// CatMetrics holds metrics for one LoCoMo category or LongMemEval question type.
type CatMetrics struct {
	AccuracyPct   float64  `json:"accuracy_pct"`
	F1            float64  `json:"f1"`
	HitRate       *float64 `json:"hit_rate,omitempty"`
	QuestionCount int      `json:"question_count"`
	JudgedCount   int      `json:"judged_questions"`
	JudgeFailures int      `json:"judge_failures"`
	CorrectCount  int      `json:"correct_questions"`
}

// AggMetrics holds aggregated evaluation metrics for one mode.
type AggMetrics struct {
	AccuracyPct             float64                `json:"accuracy_pct"`
	F1                      float64                `json:"f1"`
	HitRate                 *float64               `json:"hit_rate,omitempty"`
	ByCategory              map[string]*CatMetrics `json:"by_category"`
	TotalQuestions          int                    `json:"total_questions"`
	JudgedQuestions         int                    `json:"judged_questions"`
	JudgeFailures           int                    `json:"judge_failures"`
	CorrectQuestions        int                    `json:"correct_questions"`
	ContextTokens           int                    `json:"context_tokens"`
	AnswerContextTokens     int                    `json:"answer_context_tokens"`
	OutputTokens            int                    `json:"output_tokens"`
	AnswerRequests          int                    `json:"answer_requests"`
	SummarizerContextTokens int                    `json:"summarizer_context_tokens"`
	SummarizerOutputTokens  int                    `json:"summarizer_output_tokens"`
	SummarizerRequests      int                    `json:"summarizer_requests"`
	TotalContextTokens      int                    `json:"total_context_tokens"`
	MissingUsage            int                    `json:"missing_usage,omitempty"`
	TokensSavedPct          *float64               `json:"tokens_saved_pct"`
	TotalTokensSavedPct     *float64               `json:"total_tokens_saved_pct,omitempty"`
	BaselineMode            string                 `json:"baseline_mode,omitempty"`
}

// evaluateMode runs the full end-to-end evaluation for one mode across all
// conversations.
func evaluateMode(
	ctx context.Context,
	dsName string,
	convs []Conversation,
	mode string,
	opts evalOptions,
) ([]EvalResult, error) {
	inner, err := newInnerProvider(opts.answer)
	if err != nil {
		return nil, err
	}
	judgeClient, err := NewLLMClient(opts.judge)
	if err != nil {
		return nil, err
	}
	capturePrompt := dsName == DatasetLoCoMo

	evalOne := func(conv *Conversation) (*EvalResult, error) {
		if len(conv.Questions) == 0 {
			return nil, nil
		}
		log.Printf("[%s] %s: preparing workspace (%d turns, %d questions)",
			mode, conv.ID, len(conv.Turns), len(conv.Questions))
		prepared, err := prepareBaseWorkspace(ctx, conv, mode, opts, inner)
		if err != nil {
			return nil, fmt.Errorf("%s/%s: prepare: %w", mode, conv.ID, err)
		}
		qaResults, err := evaluateQuestions(ctx, dsName, conv, mode, opts, inner, judgeClient, prepared, capturePrompt)
		_ = os.RemoveAll(prepared.workspace)
		if err != nil {
			return nil, fmt.Errorf("%s/%s: %w", mode, conv.ID, err)
		}
		result := EvalResult{
			Mode:       mode,
			Dataset:    dsName,
			SampleID:   conv.ID,
			QAResults:  qaResults,
			PrepTokens: prepared.prepSummarizer,
			Agg:        aggregateQAResults(qaResults, prepared.prepSummarizer),
		}
		if opts.outDir != "" {
			if err := SaveResults([]EvalResult{result}, opts.outDir); err != nil {
				return nil, fmt.Errorf("%s/%s: %w", mode, conv.ID, err)
			}
		}
		return &result, nil
	}

	sampleConc := opts.sampleConcurrency
	if sampleConc < 1 {
		sampleConc = 1
	}
	out := make([]*EvalResult, len(convs))
	sampleErrs := make([]error, len(convs))
	if sampleConc == 1 {
		for ci := range convs {
			res, err := evalOne(&convs[ci])
			if err != nil {
				log.Printf("WARN: sample failed: %v", err)
				sampleErrs[ci] = err
				continue
			}
			out[ci] = res
		}
	} else {
		var wg sync.WaitGroup
		sem := make(chan struct{}, sampleConc)
		for ci := range convs {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				res, err := evalOne(&convs[idx])
				if err != nil {
					log.Printf("WARN: sample failed: %v", err)
					sampleErrs[idx] = err
					return
				}
				out[idx] = res
			}(ci)
		}
		wg.Wait()
	}
	results := make([]EvalResult, 0, len(convs))
	for _, res := range out {
		if res != nil {
			results = append(results, *res)
		}
	}
	var failed []error
	for _, err := range sampleErrs {
		if err != nil {
			failed = append(failed, err)
		}
	}
	return results, errors.Join(failed...)
}

func evaluateQuestions(
	ctx context.Context,
	dsName string,
	conv *Conversation,
	mode string,
	opts evalOptions,
	inner providers.LLMProvider,
	judgeClient *LLMClient,
	prepared *preparedSample,
	capturePrompt bool,
) ([]QAResult, error) {
	results := make([]QAResult, len(conv.Questions))
	errs := make([]error, len(conv.Questions))

	runOne := func(idx int) {
		q := &conv.Questions[idx]
		workspace := prepared.workspace
		removeWorkspace := func() {}
		if len(conv.Questions) > 1 {
			dir, err := os.MkdirTemp("", "membench-q-*")
			if err != nil {
				errs[idx] = err
				return
			}
			if err := copyDir(prepared.workspace, dir); err != nil {
				_ = os.RemoveAll(dir)
				errs[idx] = fmt.Errorf("copy workspace: %w", err)
				return
			}
			workspace = dir
			removeWorkspace = func() { _ = os.RemoveAll(dir) }
		}
		defer removeWorkspace()

		prompt := q.PromptText
		if prompt == "" {
			prompt = q.Text
		}
		answer, err := answerQuestionWithAgent(
			ctx, workspace, prepared.sessionKey, prompt, mode, opts, inner, capturePrompt)
		if err != nil {
			errs[idx] = fmt.Errorf("question %s: %w", q.ID, err)
			return
		}

		correct, judgeRaw, judgeErr := judgeAnswer(ctx, judgeClient, dsName, q, answer.answer)
		judgeErrMsg := ""
		if judgeErr != nil {
			judgeErrMsg = judgeErr.Error()
			log.Printf("WARN: judge failed for %s %s: %v (raw=%q)", mode, q.ID, judgeErr, judgeRaw)
		}

		var hitRate *float64
		if dsName == DatasetLoCoMo {
			hr := RecallHitRate(q.Evidence, conv, answer.promptText)
			hitRate = &hr
		}

		results[idx] = QAResult{
			QuestionID:   q.ID,
			Question:     q.Text,
			Category:     q.Category,
			GoldAnswer:   q.GoldAnswer,
			Answer:       answer.answer,
			JudgeRaw:     judgeRaw,
			JudgeError:   judgeErrMsg,
			Correct:      correct,
			IsAbstention: q.IsAbstention,
			TokenF1:      TokenOverlapF1(answer.answer, q.GoldAnswer),
			HitRate:      hitRate,
			Tokens: QATokens{
				Answer:      answer.answerTokens,
				FirstAnswer: answer.firstAnswerTokens,
				Summarizer:  answer.summarizerTokens,
			},
		}
		log.Printf("[%s] %s %s: correct=%v tokens_in=%d tokens_out=%d",
			mode, conv.ID, q.ID, correct != nil && *correct,
			answer.answerTokens.InputTokens, answer.answerTokens.OutputTokens)
	}

	if opts.concurrency <= 1 {
		for i := range conv.Questions {
			runOne(i)
		}
	} else {
		sem := make(chan struct{}, opts.concurrency)
		var wg sync.WaitGroup
		for i := range conv.Questions {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				runOne(idx)
			}(i)
		}
		wg.Wait()
	}
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return results, nil
}

func aggregateQAResults(qaResults []QAResult, prepSummarizer TokenUsage) AggMetrics {
	agg := AggMetrics{ByCategory: map[string]*CatMetrics{}}

	type catAccum struct {
		total, judged, failures, correct int
		f1Sum                            float64
		f1Count                          int
		hitSum                           float64
		hitCount                         int
	}
	cats := map[string]*catAccum{}
	var (
		f1Sum, hitSum     float64
		f1Count, hitCount int
	)

	agg.SummarizerContextTokens += prepSummarizer.InputTokens
	agg.SummarizerOutputTokens += prepSummarizer.OutputTokens
	agg.SummarizerRequests += prepSummarizer.Requests
	agg.MissingUsage += prepSummarizer.MissingUsage

	for i := range qaResults {
		qr := &qaResults[i]
		agg.TotalQuestions++
		acc := cats[qr.Category]
		if acc == nil {
			acc = &catAccum{}
			cats[qr.Category] = acc
		}
		acc.total++
		if qr.Correct != nil {
			agg.JudgedQuestions++
			acc.judged++
			if *qr.Correct {
				agg.CorrectQuestions++
				acc.correct++
			}
		} else {
			agg.JudgeFailures++
			acc.failures++
		}
		f1Sum += qr.TokenF1
		f1Count++
		acc.f1Sum += qr.TokenF1
		acc.f1Count++
		if qr.HitRate != nil {
			hitSum += *qr.HitRate
			hitCount++
			acc.hitSum += *qr.HitRate
			acc.hitCount++
		}
		agg.ContextTokens += qr.Tokens.FirstAnswer.InputTokens
		agg.AnswerContextTokens += qr.Tokens.Answer.InputTokens
		agg.OutputTokens += qr.Tokens.Answer.OutputTokens
		agg.AnswerRequests += qr.Tokens.Answer.Requests
		agg.SummarizerContextTokens += qr.Tokens.Summarizer.InputTokens
		agg.SummarizerOutputTokens += qr.Tokens.Summarizer.OutputTokens
		agg.SummarizerRequests += qr.Tokens.Summarizer.Requests
		agg.MissingUsage += qr.Tokens.Answer.MissingUsage + qr.Tokens.Summarizer.MissingUsage
	}

	agg.TotalContextTokens = agg.AnswerContextTokens + agg.SummarizerContextTokens
	if agg.TotalQuestions > 0 {
		// Judge failures count as incorrect so a failing judge cannot inflate
		// accuracy by shrinking the denominator.
		agg.AccuracyPct = float64(agg.CorrectQuestions) / float64(agg.TotalQuestions) * 100
	}
	if f1Count > 0 {
		agg.F1 = f1Sum / float64(f1Count)
	}
	if hitCount > 0 {
		v := hitSum / float64(hitCount)
		agg.HitRate = &v
	}
	for cat, acc := range cats {
		cm := &CatMetrics{
			QuestionCount: acc.total,
			JudgedCount:   acc.judged,
			JudgeFailures: acc.failures,
			CorrectCount:  acc.correct,
		}
		if acc.total > 0 {
			cm.AccuracyPct = float64(acc.correct) / float64(acc.total) * 100
		}
		if acc.f1Count > 0 {
			cm.F1 = acc.f1Sum / float64(acc.f1Count)
		}
		if acc.hitCount > 0 {
			v := acc.hitSum / float64(acc.hitCount)
			cm.HitRate = &v
		}
		agg.ByCategory[cat] = cm
	}
	return agg
}

// computeModeAgg aggregates results for a single mode from the raw per-question
// data (weighted by question count) plus the per-sample preparation tokens.
func computeModeAgg(results []EvalResult) AggMetrics {
	var qas []QAResult
	var prep TokenUsage
	for _, r := range results {
		qas = append(qas, r.QAResults...)
		prep.add(r.PrepTokens)
	}
	return aggregateQAResults(qas, prep)
}

func aggregateResults(results []EvalResult) map[string]*AggMetrics {
	byMode := map[string][]EvalResult{}
	for _, r := range results {
		byMode[r.Mode] = append(byMode[r.Mode], r)
	}
	aggs := make(map[string]*AggMetrics, len(byMode))
	for mode, modeResults := range byMode {
		agg := computeModeAgg(modeResults)
		aggs[mode] = &agg
	}
	applyTokenSavings(aggs)
	return aggs
}

// applyTokenSavings computes tokens_saved_pct against the full-history raw
// baseline (mode "full"). When the baseline is not part of the results the
// percentage fields stay nil (JSON null).
func applyTokenSavings(aggs map[string]*AggMetrics) {
	full, ok := aggs[modeFull]
	if !ok || full.ContextTokens <= 0 {
		for _, agg := range aggs {
			agg.TokensSavedPct = nil
			agg.TotalTokensSavedPct = nil
		}
		return
	}
	zero := 0.0
	full.TokensSavedPct = &zero
	if full.TotalContextTokens > 0 {
		full.TotalTokensSavedPct = &zero
	}
	full.BaselineMode = modeFull
	for mode, agg := range aggs {
		if mode == modeFull {
			continue
		}
		saved := (float64(full.ContextTokens) - float64(agg.ContextTokens)) /
			float64(full.ContextTokens) * 100
		agg.TokensSavedPct = &saved
		agg.BaselineMode = modeFull
		if full.TotalContextTokens > 0 {
			totalSaved := (float64(full.TotalContextTokens) - float64(agg.TotalContextTokens)) /
				float64(full.TotalContextTokens) * 100
			agg.TotalTokensSavedPct = &totalSaved
		}
	}
}

// CleanEvalResults removes previous per-sample and aggregated result files
// from outDir before a new evaluation run, so report/aggregation never mixes
// samples from different datasets or modes.
func CleanEvalResults(outDir string) error {
	entries, err := os.ReadDir(outDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		isEvalFile := strings.HasPrefix(name, "eval_") && strings.HasSuffix(name, ".json")
		if name != "results.json" && !isEvalFile {
			continue
		}
		if err := os.Remove(filepath.Join(outDir, name)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// SaveResults writes per-sample eval results to JSON files.
func SaveResults(results []EvalResult, outDir string) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}
	for _, r := range results {
		path := filepath.Join(outDir,
			fmt.Sprintf("eval_%s_%s.json", r.Mode, sanitizeFilename(r.SampleID)))
		data, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			return fmt.Errorf("marshal result: %w", err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			return fmt.Errorf("write result: %w", err)
		}
	}
	return nil
}

// SaveAggregated writes a combined results.json with all modes.
func SaveAggregated(results []EvalResult, outDir string) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}
	aggs := aggregateResults(results)
	data, err := json.MarshalIndent(aggs, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(outDir, "results.json"), data, 0o644)
}

func sanitizeFilename(s string) string {
	var sb strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			sb.WriteRune(r)
		default:
			sb.WriteByte('_')
		}
	}
	if sb.Len() == 0 {
		return "sample"
	}
	return sb.String()
}

// LoadEvalResults reads every eval_*.json file from outDir.
func LoadEvalResults(outDir string) ([]EvalResult, error) {
	entries, err := os.ReadDir(outDir)
	if err != nil {
		return nil, fmt.Errorf("read out dir: %w", err)
	}
	var all []EvalResult
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "eval_") ||
			!strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(outDir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			log.Printf("WARN: read %s: %v", path, err)
			continue
		}
		var r EvalResult
		if err := json.Unmarshal(data, &r); err != nil {
			log.Printf("WARN: parse %s: %v", path, err)
			continue
		}
		all = append(all, r)
	}
	return all, nil
}

// PrintComparison outputs a human-readable comparison table to stdout.
func PrintComparison(results []EvalResult) {
	if len(results) == 0 {
		fmt.Println("No evaluation results.")
		return
	}
	aggs := aggregateResults(results)
	modes := make([]string, 0, len(aggs))
	for mode := range aggs {
		modes = append(modes, mode)
	}
	sort.Strings(modes)

	fmt.Println()
	fmt.Printf("%-10s %10s %8s %13s %13s %12s %12s\n",
		"Mode", "Accuracy%", "F1", "ContextTokens", "TokensSaved%", "TotalTokens", "SummTokens")
	fmt.Println(strings.Repeat("-", 10+1+10+1+8+1+13+1+13+1+12+1+12))
	for _, mode := range modes {
		agg := aggs[mode]
		fmt.Printf("%-10s %9.2f%% %8.4f %13d %13s %12d %12d\n",
			mode,
			agg.AccuracyPct,
			agg.F1,
			agg.ContextTokens,
			formatSavedPct(agg.TokensSavedPct),
			agg.TotalContextTokens,
			agg.SummarizerContextTokens,
		)
		if agg.JudgeFailures > 0 {
			fmt.Printf("  judge failures (%s): %d (counted as incorrect)\n", mode, agg.JudgeFailures)
		}
	}

	for _, mode := range modes {
		agg := aggs[mode]
		cats := make([]string, 0, len(agg.ByCategory))
		for cat := range agg.ByCategory {
			cats = append(cats, cat)
		}
		sort.Strings(cats)
		if len(cats) == 0 {
			continue
		}
		fmt.Printf("\nCategories — %s\n", mode)
		for _, cat := range cats {
			cm := agg.ByCategory[cat]
			extra := ""
			if cm.HitRate != nil {
				extra = fmt.Sprintf("  hit=%.2f%%", *cm.HitRate*100)
			}
			if cm.JudgeFailures > 0 {
				extra += fmt.Sprintf("  judge_failures=%d", cm.JudgeFailures)
			}
			fmt.Printf("  %-32s %7.2f%%  (%d/%d, n=%d)%s\n",
				cat, cm.AccuracyPct, cm.CorrectCount, cm.JudgedCount, cm.QuestionCount, extra)
		}
	}
}

func formatSavedPct(v *float64) string {
	if v == nil {
		return "N/A"
	}
	return fmt.Sprintf("%.2f%%", *v)
}
