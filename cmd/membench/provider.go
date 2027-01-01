package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/agent"
	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/tokenizer"
)

const (
	benchModelAlias   = "membench"
	fullContextWindow = 2_000_000
	maxPreparePasses  = 64
	benchMaxToolIters = 8
)

// TokenUsage is provider-reported token usage (or a tokenizer estimate when
// the provider omitted usage) for one class of LLM calls.
type TokenUsage struct {
	Requests        int `json:"requests"`
	InputTokens     int `json:"input_tokens"`
	OutputTokens    int `json:"output_tokens"`
	CacheReadTokens int `json:"cache_read_tokens,omitempty"`
	MissingUsage    int `json:"missing_usage,omitempty"`
}

func (u *TokenUsage) add(other TokenUsage) {
	u.Requests += other.Requests
	u.InputTokens += other.InputTokens
	u.OutputTokens += other.OutputTokens
	u.CacheReadTokens += other.CacheReadTokens
	u.MissingUsage += other.MissingUsage
}

// countingProvider wraps an LLMProvider and classifies every call as either an
// answer-phase call or a summarizer/compaction call. Both the Seahorse
// completeFn and the legacy summarizer send a single user message with no
// system prompt and no tools, so they are distinguishable from agent calls
// (which always include a system message and, for Seahorse, tool definitions).
// It therefore instruments the summarizer calls that bypass the session JSONL
// usage ledger.
type countingProvider struct {
	inner            providers.LLMProvider
	mu               sync.Mutex
	answer           TokenUsage
	firstAnswer      TokenUsage
	summarizer       TokenUsage
	contextOverflows int
	capturePrompt    bool
	promptText       string
}

func newCountingProvider(inner providers.LLMProvider, capturePrompt bool) *countingProvider {
	return &countingProvider{inner: inner, capturePrompt: capturePrompt}
}

func (p *countingProvider) GetDefaultModel() string { return p.inner.GetDefaultModel() }

func (p *countingProvider) Chat(
	ctx context.Context,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	options map[string]any,
) (*providers.LLMResponse, error) {
	resp, err := p.inner.Chat(ctx, messages, tools, model, options)
	if err != nil {
		if isContextLimitError(err) {
			p.mu.Lock()
			p.contextOverflows++
			p.mu.Unlock()
		}
		return resp, err
	}
	u := tokenUsageForCall(resp, messages, tools)
	p.mu.Lock()
	if isSummarizerCall(messages, tools) {
		p.summarizer.add(u)
	} else {
		if p.answer.Requests == 0 {
			p.firstAnswer = u
		}
		p.answer.add(u)
		if p.capturePrompt && p.promptText == "" {
			var sb strings.Builder
			for _, m := range messages {
				sb.WriteString(m.Content)
				sb.WriteString("\n")
			}
			p.promptText = sb.String()
		}
	}
	p.mu.Unlock()
	return resp, nil
}

type countingSnapshot struct {
	answer           TokenUsage
	firstAnswer      TokenUsage
	summarizer       TokenUsage
	contextOverflows int
	promptText       string
}

func (p *countingProvider) snapshot() countingSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return countingSnapshot{
		answer:           p.answer,
		firstAnswer:      p.firstAnswer,
		summarizer:       p.summarizer,
		contextOverflows: p.contextOverflows,
		promptText:       p.promptText,
	}
}

// isContextLimitError mirrors the provider error classification used by the
// agent loop's overflow-recovery path.
func isContextLimitError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{
		"context_length_exceeded",
		"context window",
		"context_window",
		"maximum context length",
		"token limit",
		"too many tokens",
		"max_tokens",
		"invalidparameter",
		"prompt is too long",
		"request too large",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// validateFullBaseline rejects a full-history baseline sample when the real
// provider context window forced the agent to compact or trim the history.
func validateFullBaseline(snap countingSnapshot) error {
	if snap.contextOverflows > 0 {
		return fmt.Errorf(
			"full baseline exceeded the provider context window; refusing to treat compacted/truncated history as full")
	}
	if snap.summarizer.Requests > 0 {
		return fmt.Errorf(
			"full baseline triggered context summarization; refusing to treat a compacted history as full")
	}
	return nil
}

func isSummarizerCall(messages []providers.Message, tools []providers.ToolDefinition) bool {
	return len(tools) == 0 && len(messages) == 1 && messages[0].Role == "user"
}

func estimateInputTokens(messages []providers.Message, tools []providers.ToolDefinition) int {
	total := 0
	for _, m := range messages {
		total += tokenizer.EstimateMessageTokensWithOptions(
			m, tokenizer.EstimateOptions{IncludeReasoning: true})
	}
	return total + tokenizer.EstimateToolDefsTokens(tools)
}

func estimateOutputTokens(resp *providers.LLMResponse) int {
	if resp == nil {
		return 0
	}
	content := resp.Content
	if content == "" {
		content = resp.ReasoningContent
	}
	if content == "" {
		return 0
	}
	return tokenizer.EstimateMessageTokens(providers.Message{Content: content})
}

func tokenUsageForCall(
	resp *providers.LLMResponse,
	messages []providers.Message,
	tools []providers.ToolDefinition,
) TokenUsage {
	u := TokenUsage{Requests: 1}
	if resp != nil && resp.Usage != nil &&
		(resp.Usage.PromptTokens > 0 || resp.Usage.CompletionTokens > 0 || resp.Usage.TotalTokens > 0) {
		usage := resp.Usage
		u.InputTokens = usage.PromptTokens
		u.OutputTokens = usage.CompletionTokens
		u.CacheReadTokens = usage.CacheReadTokens
		if u.InputTokens <= 0 && usage.TotalTokens > 0 && u.OutputTokens > 0 &&
			usage.TotalTokens >= u.OutputTokens {
			u.InputTokens = usage.TotalTokens - u.OutputTokens
		}
		if u.OutputTokens <= 0 && usage.TotalTokens > 0 && u.InputTokens > 0 &&
			usage.TotalTokens >= u.InputTokens {
			u.OutputTokens = usage.TotalTokens - u.InputTokens
		}
		if u.InputTokens <= 0 {
			u.InputTokens = estimateInputTokens(messages, tools)
			u.MissingUsage = 1
		}
		if u.OutputTokens <= 0 {
			u.OutputTokens = estimateOutputTokens(resp)
			u.MissingUsage = 1
		}
		return u
	}
	// Fallback: estimate with the shared tokenizer so a provider that omits
	// usage does not silently report zero context tokens.
	u.MissingUsage = 1
	u.InputTokens = estimateInputTokens(messages, tools)
	u.OutputTokens = estimateOutputTokens(resp)
	return u
}

func noThinkingExtraBody(noThinking bool) map[string]any {
	if !noThinking {
		return nil
	}
	return map[string]any{
		"chat_template_kwargs": map[string]any{"enable_thinking": false},
		"think":                false,
		"thinking":             map[string]any{"type": "disabled"},
	}
}

func benchModelConfig(opts LLMClientOptions) *config.ModelConfig {
	return benchModelConfigNamed(benchModelAlias, opts)
}

func benchModelConfigNamed(modelName string, opts LLMClientOptions) *config.ModelConfig {
	provider := strings.TrimSpace(opts.Provider)
	if provider == "" {
		provider = "openai"
	}
	mc := &config.ModelConfig{
		ModelName: modelName,
		Provider:  provider,
		Model:     opts.Model,
		APIBase:   opts.BaseURL,
		ExtraBody: noThinkingExtraBody(opts.NoThinking),
	}
	if strings.TrimSpace(opts.APIKey) != "" {
		mc.APIKeys = config.SimpleSecureStrings(opts.APIKey)
	}
	if opts.Timeout > 0 {
		secs := int(opts.Timeout / time.Second)
		if secs < 1 {
			secs = 1
		}
		mc.RequestTimeout = secs
	}
	return mc
}

func newInnerProvider(opts LLMClientOptions) (providers.LLMProvider, error) {
	provider, _, err := providers.CreateProviderFromConfig(benchModelConfig(opts))
	if err != nil {
		return nil, fmt.Errorf("create provider: %w", err)
	}
	return provider, nil
}

func float64Ptr(v float64) *float64 { return &v }

func buildBenchConfig(workspace, mode string, opts evalOptions) *config.Config {
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = workspace
	cfg.Agents.Defaults.ModelName = benchModelAlias
	cfg.Agents.Defaults.Provider = "openai"
	cfg.Agents.Defaults.MaxTokens = opts.maxTokens
	cfg.Agents.Defaults.ContextWindow = opts.budget
	if opts.answer.MaxRetries > 0 {
		cfg.Agents.Defaults.MaxLLMRetries = opts.answer.MaxRetries
	}
	cfg.Agents.Defaults.MaxToolIterations = benchMaxToolIters
	cfg.Agents.Defaults.Temperature = float64Ptr(0)
	cfg.Agents.Defaults.Memory = config.MemoryConfig{}
	cfg.Agents.Defaults.SummarizeTokenPercent = 75
	cfg.Agents.Defaults.MaxParallelTurns = 1
	cfg.Agents.Defaults.SteeringMode = "one-at-a-time"
	switch mode {
	case modeSeahorse:
		cfg.Agents.Defaults.ContextManager = "seahorse"
	case modeLegacy:
		cfg.Agents.Defaults.ContextManager = "legacy"
	case modeFull:
		cfg.Agents.Defaults.ContextManager = "legacy"
		cfg.Agents.Defaults.ContextWindow = max(fullContextWindow, opts.budget)
		cfg.Agents.Defaults.SummarizeTokenPercent = 100
	}
	cfg.Evolution.Enabled = false
	cfg.Plugins.Enabled = false
	cfg.Tools.MCP.Enabled = false
	for _, spec := range config.ToolCatalog() {
		_ = cfg.Tools.SetToolEnabled(spec.Name, false)
	}
	durable := false
	cfg.Session.DurableWrites = &durable
	cfg.ModelList = []*config.ModelConfig{benchModelConfig(opts.answer)}
	return cfg
}

type preparedSample struct {
	workspace      string
	sessionKey     string
	prepSummarizer TokenUsage
}

// prepareBaseWorkspace creates an isolated workspace seeded with the full
// conversation and (for seahorse/legacy) runs the real context-manager
// compaction path until no more progress is possible. The resulting workspace
// is then copied per question so questions never contaminate each other.
func ensureBenchContextManager(al *agent.AgentLoop, mode string) error {
	if mode != modeSeahorse {
		return nil
	}
	if al.ContextManagerKind() != modeSeahorse {
		return fmt.Errorf(
			"seahorse context manager is unavailable; refusing to benchmark the legacy fallback as %q",
			mode,
		)
	}
	return nil
}

func prepareBaseWorkspace(
	ctx context.Context,
	conv *Conversation,
	mode string,
	opts evalOptions,
	inner providers.LLMProvider,
) (*preparedSample, error) {
	workspace, err := os.MkdirTemp("", "membench-*")
	if err != nil {
		return nil, err
	}
	cleanupOnError := true
	defer func() {
		if cleanupOnError {
			_ = os.RemoveAll(workspace)
		}
	}()
	sessionKey, err := seedSessionHistory(workspace, conv)
	if err != nil {
		return nil, err
	}
	cp := newCountingProvider(inner, false)
	cfg := buildBenchConfig(workspace, mode, opts)
	msgBus := bus.NewMessageBus()
	al := agent.NewAgentLoop(cfg, msgBus, cp)
	if err := ensureBenchContextManager(al, mode); err != nil {
		al.Close()
		msgBus.Close()
		return nil, err
	}
	if mode != modeFull {
		for pass := 0; pass < maxPreparePasses; pass++ {
			reply, err := al.ProcessDirect(ctx, "/compact", sessionKey)
			if err != nil {
				al.Close()
				msgBus.Close()
				return nil, fmt.Errorf("prepare compaction pass %d: %w", pass+1, err)
			}
			if strings.HasPrefix(reply, "Failed to compact") {
				al.Close()
				msgBus.Close()
				return nil, fmt.Errorf("prepare compaction pass %d: %s", pass+1, reply)
			}
			if !strings.HasPrefix(reply, "Context compacted") {
				log.Printf("[%s] %s: workspace prepared in %d compaction pass(es)", mode, conv.ID, pass)
				break
			}
			if pass == maxPreparePasses-1 {
				log.Printf("[%s] %s: reached max compaction passes (%d)", mode, conv.ID, maxPreparePasses)
			}
		}
	}
	prepSummarizer := cp.snapshot().summarizer
	al.Close()
	msgBus.Close()
	cleanupOnError = false
	return &preparedSample{
		workspace:      workspace,
		sessionKey:     sessionKey,
		prepSummarizer: prepSummarizer,
	}, nil
}

type agentAnswer struct {
	answer            string
	answerTokens      TokenUsage
	firstAnswerTokens TokenUsage
	summarizerTokens  TokenUsage
	promptText        string
}

// answerQuestionWithAgent runs one question through a real AgentLoop backed by
// the selected context manager. The counting provider wraps the agent's
// provider, so usage is captured for every LLM call (including tool loops and
// any summarizer calls triggered during the turn).
func answerQuestionWithAgent(
	ctx context.Context,
	workspace, sessionKey, prompt, mode string,
	opts evalOptions,
	inner providers.LLMProvider,
	capturePrompt bool,
) (*agentAnswer, error) {
	cp := newCountingProvider(inner, capturePrompt)
	cfg := buildBenchConfig(workspace, mode, opts)
	msgBus := bus.NewMessageBus()
	al := agent.NewAgentLoop(cfg, msgBus, cp)
	if err := ensureBenchContextManager(al, mode); err != nil {
		al.Close()
		msgBus.Close()
		return nil, err
	}
	reply, err := al.ProcessDirect(ctx, prompt, sessionKey)
	al.Close()
	msgBus.Close()
	if err != nil {
		return nil, err
	}
	snap := cp.snapshot()
	if mode == modeFull {
		if err := validateFullBaseline(snap); err != nil {
			return nil, err
		}
	}
	return &agentAnswer{
		answer:            strings.TrimSpace(reply),
		answerTokens:      snap.answer,
		firstAnswerTokens: snap.firstAnswer,
		summarizerTokens:  snap.summarizer,
		promptText:        snap.promptText,
	}, nil
}
