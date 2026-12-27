package evolution

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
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
// agent's provider. It is safe for concurrent use: SkipWhenBusy admits one
// request at a time and makes other cold paths fall back to heuristics instead
// of queueing.
type BoundedProvider struct {
	inner         providers.LLMProvider
	maxInputChars int
	skipWhenBusy  bool
	busy          atomic.Bool
	truncationLog sync.Once
}

func NewBoundedProvider(
	inner providers.LLMProvider,
	cfg config.EvolutionConfig,
) providers.LLMProvider {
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
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	options map[string]any,
) (*providers.LLMResponse, error) {
	if p == nil || p.inner == nil {
		return nil, errors.New("evolution: LLM provider is not configured")
	}
	if p.skipWhenBusy {
		if !p.busy.CompareAndSwap(false, true) {
			return nil, ErrLLMBusy
		}
		defer p.busy.Store(false)
	}
	if !consumeLLMBudget(ctx) {
		return nil, ErrLLMBudgetExhausted
	}

	bounded, truncated := boundProviderMessages(messages, p.maxInputChars)
	if truncated {
		p.truncationLog.Do(func() {
			logger.WarnCF("agent", "Evolution LLM input truncated", map[string]any{
				"max_input_chars": p.maxInputChars,
			})
		})
	}
	return p.inner.Chat(ctx, bounded, tools, model, options)
}

func boundProviderMessages(
	messages []providers.Message,
	maxChars int,
) ([]providers.Message, bool) {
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

	bounded := append([]providers.Message(nil), messages...)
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
