package evolution

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	logger "github.com/afjcjsbx/picoclaw/plugins/evolution/internal/plog"
)

var (
	// ErrLLMBudgetExhausted is returned once a cold path has spent its
	// configured number of LLM calls. Callers fall back to heuristics.
	ErrLLMBudgetExhausted = errors.New("evolution: LLM call budget exhausted")
	// ErrLLMBusy is returned when another cold path is already using the
	// provider and skip_when_busy is enabled.
	ErrLLMBusy = errors.New("evolution: LLM provider is busy")
)

type llmBudgetKey struct{}

type llmRunBudget struct {
	mu        sync.Mutex
	remaining int
}

// WithLLMRunBudget attaches a per-cold-path call budget to ctx. A non-positive
// maxCalls leaves the context unchanged, which means unlimited.
func WithLLMRunBudget(ctx context.Context, maxCalls int) context.Context {
	if maxCalls <= 0 {
		return ctx
	}
	return context.WithValue(ctx, llmBudgetKey{}, &llmRunBudget{remaining: maxCalls})
}

func consumeLLMBudget(ctx context.Context) bool {
	budget, _ := ctx.Value(llmBudgetKey{}).(*llmRunBudget)
	if budget == nil {
		return true
	}
	budget.mu.Lock()
	defer budget.mu.Unlock()
	if budget.remaining <= 0 {
		return false
	}
	budget.remaining--
	return true
}

// BoundedProvider applies the evolution input and call limits around the
// plugin's LLM client. It is safe for concurrent use: SkipWhenBusy admits one
// request at a time and makes other cold paths fall back to heuristics instead
// of queueing.
type BoundedProvider struct {
	inner         LLM
	maxInputChars int
	skipWhenBusy  bool
	busy          atomic.Bool
	truncationLog sync.Once
}

func NewBoundedProvider(inner LLM, cfg Config) LLM {
	if inner == nil {
		return nil
	}
	return &BoundedProvider{
		inner:         inner,
		maxInputChars: cfg.EffectiveMaxInputChars(),
		skipWhenBusy:  cfg.SkipWhenBusy,
	}
}

func (p *BoundedProvider) GetDefaultModel() string {
	if p == nil || p.inner == nil {
		return ""
	}
	return p.inner.GetDefaultModel()
}

func (p *BoundedProvider) Chat(
	ctx context.Context,
	messages []Message,
	model string,
	temperature float64,
) (string, error) {
	if p == nil || p.inner == nil {
		return "", errors.New("evolution: LLM provider is not configured")
	}
	if p.skipWhenBusy {
		if !p.busy.CompareAndSwap(false, true) {
			return "", ErrLLMBusy
		}
		defer p.busy.Store(false)
	}
	if !consumeLLMBudget(ctx) {
		return "", ErrLLMBudgetExhausted
	}

	bounded, truncated := boundProviderMessages(messages, p.maxInputChars)
	if truncated {
		p.truncationLog.Do(func() {
			logger.WarnCF("evolution", "Evolution LLM input truncated", map[string]any{
				"max_input_chars": p.maxInputChars,
			})
		})
	}
	return p.inner.Chat(ctx, bounded, model, temperature)
}

func boundProviderMessages(
	messages []Message,
	maxChars int,
) ([]Message, bool) {
	if maxChars <= 0 {
		return messages, false
	}
	total := 0
	for _, message := range messages {
		total += len(message.Content)
	}
	if total <= maxChars {
		return messages, false
	}

	bounded := append([]Message(nil), messages...)
	for i := len(bounded) - 1; i >= 0 && total > maxChars; i-- {
		over := total - maxChars
		if over >= len(bounded[i].Content) {
			total -= len(bounded[i].Content)
			bounded[i].Content = ""
			continue
		}
		keep := len(bounded[i].Content) - over
		bounded[i].Content = truncateMiddle(bounded[i].Content, keep)
		total = maxChars
	}
	return bounded, true
}

const providerTruncationMarker = "\n...[truncated]...\n"

func truncateMiddle(value string, keep int) string {
	if keep <= 0 {
		return ""
	}
	if len(value) <= keep {
		return value
	}
	if keep <= len(providerTruncationMarker) {
		return value[:utf8Boundary(value, keep)]
	}
	head := (keep - len(providerTruncationMarker)) * 2 / 3
	tail := keep - len(providerTruncationMarker) - head
	head = utf8Boundary(value, head)
	tailStart := utf8Boundary(value, len(value)-tail)
	if tailStart < head {
		tailStart = head
	}
	return value[:head] + providerTruncationMarker + value[tailStart:]
}

func utf8Boundary(value string, index int) int {
	if index >= len(value) {
		return len(value)
	}
	if index < 0 {
		return 0
	}
	for index > 0 && !utf8.RuneStart(value[index]) {
		index--
	}
	return index
}
