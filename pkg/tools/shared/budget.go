package toolshared

import "context"

// resultBudgetContextKey carries the active model's tool-result budgets to a
// single tool execution. The registry and tools read it from ctx, so concurrent
// sessions with different models never mutate shared tool state.
type resultBudgetContextKey struct{}

// WithToolResultBudget attaches the active per-result and per-turn budgets to
// ctx. A non-positive per-result budget means large-result spilling is disabled.
func WithToolResultBudget(ctx context.Context, maxInlineRunes, turnRunes int) context.Context {
	return context.WithValue(ctx, resultBudgetContextKey{}, [2]int{maxInlineRunes, turnRunes})
}

// ToolResultBudgetFromContext returns the per-result and per-turn budgets
// attached by the agent pipeline. ok is false when the caller must use its
// static fallback.
func ToolResultBudgetFromContext(ctx context.Context) (maxInlineRunes, turnRunes int, ok bool) {
	value, ok := ctx.Value(resultBudgetContextKey{}).([2]int)
	if !ok {
		return 0, 0, false
	}
	return value[0], value[1], true
}

// Tool-result context budgets. They are derived from the model's context
// window so a small local model does not receive a result that fills its
// window, while a large model can keep more of a useful result inline instead
// of reading it back from an artifact in several calls.
//
// The conversion uses the same conservative 2.5 characters/token estimate as
// pkg/tokenizer: one token is 2.5 runes, so 15% of a window is 0.375 runes per
// window token. Real English/code text is usually denser, so this under-fills
// the window rather than overflowing it.
const (
	// DefaultResultBudgetFloorRunes is the smallest per-result budget. It keeps
	// a tiny model's preview useful.
	DefaultResultBudgetFloorRunes = 4 * 1024
	// DefaultResultBudgetCeilingRunes caps one result even on very large
	// windows. It matches the default read_file page ceiling.
	DefaultResultBudgetCeilingRunes = 64 * 1024
	// DefaultTurnBudgetFloorRunes is the smallest aggregate tool-output budget
	// for one turn.
	DefaultTurnBudgetFloorRunes = 16 * 1024
	// DefaultTurnBudgetCeilingRunes caps the aggregate turn budget.
	DefaultTurnBudgetCeilingRunes = 128 * 1024
	// unknownWindowResultBudgetRunes is the conservative per-result budget when
	// the model does not declare context_window. It preserves the historical
	// 16 KiB cap instead of trusting the max_tokens*4 fallback.
	unknownWindowResultBudgetRunes = 16 * 1024
)

// ResultBudgetRunes returns the effective per-tool-result inline budget in
// runes. configured is tools.max_inline_result_chars and acts as an absolute
// cap; a non-positive value disables spilling. windowKnown reports whether
// context_window was declared explicitly; an unknown window keeps the
// conservative legacy budget.
func ResultBudgetRunes(contextWindow int, windowKnown bool, configured int) int {
	if configured <= 0 {
		return configured
	}
	if contextWindow <= 0 || !windowKnown {
		return min(configured, unknownWindowResultBudgetRunes)
	}

	budget := contextWindow * 3 / 8
	if budget < DefaultResultBudgetFloorRunes {
		budget = DefaultResultBudgetFloorRunes
	}
	if budget > DefaultResultBudgetCeilingRunes {
		budget = DefaultResultBudgetCeilingRunes
	}
	return min(budget, configured)
}

// TurnBudgetRunes returns the aggregate inline budget for all tool results in
// one turn. A non-positive context window disables the aggregate check.
func TurnBudgetRunes(contextWindow int) int {
	if contextWindow <= 0 {
		return 0
	}
	budget := contextWindow * 3 / 4
	if budget < DefaultTurnBudgetFloorRunes {
		budget = DefaultTurnBudgetFloorRunes
	}
	if budget > DefaultTurnBudgetCeilingRunes {
		budget = DefaultTurnBudgetCeilingRunes
	}
	return budget
}
