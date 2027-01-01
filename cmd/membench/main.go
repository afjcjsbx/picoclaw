package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

var (
	flagData              string
	flagOut               string
	flagDataset           string
	flagMode              string
	flagBudget            int
	flagMaxTokens         int
	flagMaxSamples        int
	flagEvalMode          string
	flagAPIBase           string
	flagAPIKey            string
	flagModel             string
	flagProvider          string
	flagNoThinking        bool
	flagLimit             int
	flagTimeout           int
	flagRetries           int
	flagJudgeModel        string
	flagJudgeProvider     string
	flagJudgeAPIBase      string
	flagJudgeAPIKey       string
	flagConcurrency       int
	flagSampleConcurrency int
)

func main() {
	// Suppress seahorse/agent INFO logs during benchmark
	logger.SetLevel(logger.WARN)

	rootCmd := &cobra.Command{
		Use:   "membench",
		Short: "Memory benchmark tool for picoclaw (LoCoMo and LongMemEval_S)",
	}

	evalCmd := &cobra.Command{
		Use:   "eval",
		Short: "Run end-to-end QA evaluation through the real agent loop",
		RunE:  runEval,
	}
	addEvalFlags(evalCmd)

	reportCmd := &cobra.Command{
		Use:   "report",
		Short: "Output comparison results from evaluation",
		RunE:  runReport,
	}
	reportCmd.Flags().StringVar(&flagOut, "out", "./bench-out", "output working directory")

	runCmd := &cobra.Command{
		Use:   "run",
		Short: "Convenience: eval + report (same as eval)",
		RunE:  runEval,
	}
	addEvalFlags(runCmd)

	rootCmd.AddCommand(evalCmd, reportCmd, runCmd)

	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

func addEvalFlags(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&flagData, "data", "", "dataset file or directory (required)")
	f.StringVar(&flagOut, "out", "./bench-out", "output working directory")
	f.StringVar(&flagDataset, "dataset", DatasetLoCoMo, "dataset: locomo or longmemeval_s")
	f.StringVar(&flagMode, "mode", "all", "modes to run: seahorse, legacy, full, comma-separated list, or all")
	f.IntVar(&flagBudget, "budget", 4000, "agent context_window token budget for seahorse/legacy modes")
	f.IntVar(&flagMaxTokens, "max-tokens", 512, "max response tokens for answering model calls")
	f.IntVar(&flagMaxSamples, "max-samples", 0, "max conversations/samples to evaluate (0 = all)")
	f.IntVar(&flagLimit, "limit", 0, "max QA questions per sample (0 = all)")
	f.StringVar(&flagEvalMode, "eval-mode", "llm", "evaluation mode (only llm/judge is supported)")
	f.StringVar(
		&flagProvider,
		"provider",
		"",
		"provider protocol for the agent loop: openai (default), opencode-go, ... (env: MEMBENCH_PROVIDER)",
	)
	f.StringVar(
		&flagAPIBase,
		"api-base",
		"",
		"API base URL (e.g. http://host/v1, or https://opencode.ai/inference/go for opencode-go; default: http://127.0.0.1:8080/v1, env: MEMBENCH_API_BASE)",
	)
	f.StringVar(&flagAPIKey, "api-key", "", "API key for the LLM endpoint (env: MEMBENCH_API_KEY)")
	f.StringVar(&flagModel, "model", "", "model name for answer, summarizer and judge (env: MEMBENCH_MODEL)")
	f.BoolVar(
		&flagNoThinking,
		"no-thinking",
		false,
		"disable thinking mode via chat_template_kwargs / think / thinking fields",
	)
	f.IntVar(&flagTimeout, "timeout", 120, "HTTP timeout in seconds for LLM requests")
	f.IntVar(&flagRetries, "retries", 3, "max retry attempts (>=1) for transient LLM errors (timeout/5xx/429)")
	f.StringVar(&flagJudgeModel, "judge-model", "", "model for judge scoring (defaults to --model)")
	f.StringVar(
		&flagJudgeProvider,
		"judge-provider",
		"",
		"provider protocol for judge scoring (defaults to --provider)",
	)
	f.StringVar(&flagJudgeAPIBase, "judge-api-base", "", "API base URL for judge model (defaults to --api-base)")
	f.StringVar(&flagJudgeAPIKey, "judge-api-key", "", "API key for judge model (defaults to --api-key)")
	f.IntVar(&flagConcurrency, "concurrency", 1, "number of concurrent QA evaluations per sample")
	f.IntVar(
		&flagSampleConcurrency,
		"sample-concurrency",
		1,
		"number of samples evaluated concurrently (LongMemEval benefits from this)",
	)
}

func parseModes(raw string) ([]string, error) {
	raw = strings.TrimSpace(strings.ToLower(raw))
	if raw == "" || raw == "all" {
		return []string{modeSeahorse, modeLegacy, modeFull}, nil
	}
	seen := map[string]bool{}
	var modes []string
	for _, part := range strings.Split(raw, ",") {
		mode := strings.TrimSpace(part)
		switch mode {
		case modeSeahorse, modeLegacy, modeFull:
			if !seen[mode] {
				seen[mode] = true
				modes = append(modes, mode)
			}
		case "":
			continue
		default:
			return nil, fmt.Errorf("invalid mode %q: must be seahorse, legacy, full, or all", mode)
		}
	}
	if len(modes) == 0 {
		return nil, fmt.Errorf("--mode must select at least one of seahorse, legacy, full")
	}
	return modes, nil
}

func runEval(cmd *cobra.Command, args []string) error {
	if flagData == "" {
		return fmt.Errorf("--data is required")
	}
	evalMode := strings.ToLower(strings.TrimSpace(flagEvalMode))
	if evalMode == "" {
		evalMode = "llm"
	}
	if evalMode != "llm" && evalMode != "judge" {
		return fmt.Errorf(
			"invalid --eval-mode %q: the token-only retrieval mode was removed; use llm/judge",
			flagEvalMode,
		)
	}
	if flagBudget <= 0 {
		return fmt.Errorf("--budget must be > 0, got %d", flagBudget)
	}
	if flagMaxTokens <= 0 {
		return fmt.Errorf("--max-tokens must be > 0, got %d", flagMaxTokens)
	}
	modes, err := parseModes(flagMode)
	if err != nil {
		return err
	}

	ds, err := NewDataset(flagDataset)
	if err != nil {
		return err
	}
	convs, err := ds.Load(flagData)
	if err != nil {
		return fmt.Errorf("load dataset: %w", err)
	}
	if flagMaxSamples > 0 && len(convs) > flagMaxSamples {
		convs = convs[:flagMaxSamples]
	}
	if flagLimit > 0 {
		for i := range convs {
			if len(convs[i].Questions) > flagLimit {
				convs[i].Questions = convs[i].Questions[:flagLimit]
			}
		}
	}
	log.Printf("Loaded dataset=%s samples=%d modes=%s", ds.Name(), len(convs), strings.Join(modes, ","))

	answerOpts, err := buildLLMOptions()
	if err != nil {
		return err
	}
	judgeOpts := buildJudgeLLMOptions(answerOpts)
	log.Printf("Provider=%s answer model=%s base=%s no-thinking=%v",
		answerOpts.Provider, answerOpts.Model, answerOpts.BaseURL, answerOpts.NoThinking)
	log.Printf("Judge model=%s base=%s no-thinking=%v",
		judgeOpts.Model, judgeOpts.BaseURL, judgeOpts.NoThinking)

	if err := CleanEvalResults(flagOut); err != nil {
		return fmt.Errorf("clean output dir: %w", err)
	}

	opts := evalOptions{
		dataset:           ds.Name(),
		outDir:            flagOut,
		modes:             modes,
		budget:            flagBudget,
		maxTokens:         flagMaxTokens,
		maxSamples:        flagMaxSamples,
		limit:             flagLimit,
		concurrency:       flagConcurrency,
		sampleConcurrency: flagSampleConcurrency,
		answer:            answerOpts,
		judge:             judgeOpts,
	}

	ctx := context.Background()
	var (
		allResults []EvalResult
		evalErrs   []error
	)
	for _, mode := range modes {
		log.Printf("Evaluating mode=%s", mode)
		results, err := evaluateMode(ctx, ds.Name(), convs, mode, opts)
		if err != nil {
			wrapped := fmt.Errorf("evaluate mode %s: %w", mode, err)
			log.Printf("WARN: %v", wrapped)
			evalErrs = append(evalErrs, wrapped)
		}
		allResults = append(allResults, results...)
	}
	if len(allResults) > 0 {
		if err := SaveResults(allResults, flagOut); err != nil {
			return fmt.Errorf("save results: %w", err)
		}
		if err := SaveAggregated(allResults, flagOut); err != nil {
			return fmt.Errorf("save aggregated: %w", err)
		}
		PrintComparison(allResults)
	} else if len(evalErrs) == 0 {
		PrintComparison(allResults)
	}
	if len(evalErrs) > 0 {
		return errors.Join(evalErrs...)
	}
	return nil
}

func runReport(cmd *cobra.Command, args []string) error {
	allResults, err := LoadEvalResults(flagOut)
	if err != nil {
		return err
	}
	if len(allResults) == 0 {
		return fmt.Errorf("no eval results found in %s", flagOut)
	}
	PrintComparison(allResults)
	return nil
}

// envOrFlag returns the flag value if non-empty, otherwise falls back to the
// environment variable.
func envOrFlag(flag, envKey string) string {
	if flag != "" {
		return flag
	}
	return os.Getenv(envKey)
}

// buildLLMOptions resolves answer/judge LLM client configuration from flags
// and environment variables. Flag values take precedence over environment.
//
// Environment variables:
//
//	MEMBENCH_API_BASE  – OpenAI-compatible base URL  (default http://127.0.0.1:8080/v1)
//	MEMBENCH_API_KEY   – Bearer token for the endpoint
//	MEMBENCH_MODEL     – Model name to send in the request
func buildLLMOptions() (LLMClientOptions, error) {
	base := envOrFlag(flagAPIBase, "MEMBENCH_API_BASE")
	if base == "" {
		base = "http://127.0.0.1:8080/v1"
	}
	model := envOrFlag(flagModel, "MEMBENCH_MODEL")
	if model == "" {
		return LLMClientOptions{}, fmt.Errorf(
			"--model or MEMBENCH_MODEL is required")
	}
	apiKey := envOrFlag(flagAPIKey, "MEMBENCH_API_KEY")
	provider := strings.ToLower(strings.TrimSpace(envOrFlag(flagProvider, "MEMBENCH_PROVIDER")))
	if provider == "" {
		provider = "openai"
	}
	if flagTimeout <= 0 {
		return LLMClientOptions{}, fmt.Errorf("--timeout must be > 0, got %d", flagTimeout)
	}
	if flagRetries <= 0 {
		return LLMClientOptions{}, fmt.Errorf("--retries must be >= 1, got %d", flagRetries)
	}
	return LLMClientOptions{
		BaseURL:    base,
		Model:      model,
		APIKey:     apiKey,
		Provider:   provider,
		NoThinking: flagNoThinking,
		Timeout:    time.Duration(flagTimeout) * time.Second,
		MaxRetries: flagRetries,
	}, nil
}

func buildJudgeLLMOptions(answer LLMClientOptions) LLMClientOptions {
	judge := answer
	if strings.TrimSpace(flagJudgeProvider) != "" {
		judge.Provider = strings.ToLower(strings.TrimSpace(flagJudgeProvider))
	}
	if flagJudgeModel != "" {
		judge.Model = flagJudgeModel
	}
	if flagJudgeAPIBase != "" {
		judge.BaseURL = flagJudgeAPIBase
	}
	if flagJudgeAPIKey != "" {
		judge.APIKey = flagJudgeAPIKey
	}
	return judge
}
