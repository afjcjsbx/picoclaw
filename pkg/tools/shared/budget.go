package toolshared

import "context"

// resultBudgetContextKey carries the active model's per-result budget to a
// single tool execution. The registry and tools read it from ctx, so concurrent
// sessions with different models never mutate shared tool state.
type resultBudgetContextKey struct{}

// WithToolResultBudget attaches the active per-result budget to ctx. A
// non-positive budget means large-result spilling is disabled.
func WithToolResultBudget(ctx context.Context, maxInlineRunes int) context.Context {
	return context.WithValue(ctx, resultBudgetContextKey{}, maxInlineRunes)
}

// ToolResultBudgetFromContext returns the per-result budget attached by the
// agent pipeline. ok is false when the caller must use its static fallback. The
// per-turn budget is enforced by the pipeline between calls, so tools never
// need it.
func ToolResultBudgetFromContext(ctx context.Context) (maxInlineRunes int, ok bool) {
	maxInlineRunes, ok = ctx.Value(resultBudgetContextKey{}).(int)
	return maxInlineRunes, ok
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

	// ReadPageHeaderReserveBytes leaves room for the metadata header and the
	// continuation hint a read page carries.
	ReadPageHeaderReserveBytes = 512
	// DefaultReadPageBytes is the largest page a tool suggests when it points
	// at a stored artifact, and the raw byte page used to continue a cut line.
	DefaultReadPageBytes = 8 * 1024
)

// ReadPageBytes returns the byte page a tool can return inline under
// budgetRunes once the page header is reserved. A non-positive budget means
// spilling is disabled and returns maxBytes uncapped; a positive maxBytes caps
// the result.
func ReadPageBytes(budgetRunes int, maxBytes int64) int64 {
	if budgetRunes <= 0 {
		return maxBytes
	}
	reserve := min(int64(ReadPageHeaderReserveBytes), int64(budgetRunes)/4)
	page := max(int64(budgetRunes)-reserve, 1)
	if maxBytes > 0 && page > maxBytes {
		return maxBytes
	}
	return page
}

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

	budget := clampBudgetRunes(
		contextWindow*3/8, DefaultResultBudgetFloorRunes, DefaultResultBudgetCeilingRunes, contextWindow,
	)
	return min(budget, configured)
}

// ResultBudgets returns the effective per-result and per-turn inline budgets
// for a model window. A non-positive per-result cap disables spilling, so the
// aggregate check is disabled with it.
func ResultBudgets(contextWindow int, windowKnown bool, configured int) (inline, turn int) {
	inline = ResultBudgetRunes(contextWindow, windowKnown, configured)
	if inline <= 0 {
		return inline, 0
	}
	return inline, TurnBudgetRunes(contextWindow, windowKnown)
}

// TurnBudgetRunes returns the aggregate inline budget for all tool results in
// one turn. Like ResultBudgetRunes it only trusts a declared window: with none
// (or a non-positive one) the aggregate check is disabled, because a window
// guessed from max_tokens must not start reducing results that the per-result
// cap used to leave inline.
func TurnBudgetRunes(contextWindow int, windowKnown bool) int {
	if contextWindow <= 0 || !windowKnown {
		return 0
	}
	return clampBudgetRunes(
		contextWindow*3/4, DefaultTurnBudgetFloorRunes, DefaultTurnBudgetCeilingRunes, contextWindow,
	)
}

// clampBudgetRunes bounds a budget to [floor, ceiling]. The floor never exceeds
// half of the window (2.5 runes per token), so a tiny window is not promised a
// budget that is most of what it can hold.
func clampBudgetRunes(budget, floor, ceiling, contextWindow int) int {
	floor = min(floor, contextWindow*5/4)
	return min(max(budget, floor), ceiling)
}
