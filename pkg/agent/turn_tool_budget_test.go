package agent

import (
	"testing"

	"github.com/sipeed/picoclaw/pkg/config"
	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

func TestTurnExecutionSetActiveToolBudget(t *testing.T) {
	cfg := &config.Config{}
	cfg.Tools.MaxInlineResultChars = 64 * 1024
	cfg.Agents.Defaults.MaxTokens = 8192
	agent := &AgentInstance{
		ContextWindow:         200_000,
		ContextWindowKnown:    true,
		MaxTokens:             8192,
		MaxInlineResultRunes:  64 * 1024,
		ToolTurnBudgetRunes:   128 * 1024,
		SummarizeTokenPercent: 75,
	}
	exec := &turnExecution{}

	active := &config.ModelConfig{ContextWindow: 32_000, MaxTokens: 4096}
	exec.setActiveToolBudget(active, cfg, agent)

	if exec.contextWindow != 32_000 || exec.maxTokens != 4096 {
		t.Fatalf("active context = %d/%d, want 32000/4096", exec.contextWindow, exec.maxTokens)
	}
	wantInline := toolshared.ResultBudgetRunes(32_000, true, 64*1024)
	wantTurn := toolshared.TurnBudgetRunes(32_000, true)
	if exec.toolResultBudgetRunes != wantInline || exec.toolTurnBudgetRunes != wantTurn {
		t.Fatalf("active budgets = %d/%d, want %d/%d",
			exec.toolResultBudgetRunes, exec.toolTurnBudgetRunes, wantInline, wantTurn)
	}
	if got, want := exec.activePromptBudget(agent), 32_000-4096; got != want {
		t.Fatalf("activePromptBudget = %d, want %d", got, want)
	}
	promptBudget := 32_000 - 4096
	if got, want := exec.activeSummarizeThreshold(agent), promptBudget*75/100; got != want {
		t.Fatalf("activeSummarizeThreshold = %d, want %d", got, want)
	}
	primaryProtection := resolveContextProtection(&cfg.Agents.Defaults, 200_000, 8192)
	activeProtection := exec.activeProtection(cfg, agent)
	if activeProtection == nil {
		t.Fatal("activeProtection = nil, want the active model's policy")
	}
	if activeProtection.TailTokenBudget >= primaryProtection.TailTokenBudget {
		t.Fatalf("active tail budget = %d, want < primary %d",
			activeProtection.TailTokenBudget, primaryProtection.TailTokenBudget)
	}

	// A fallback without a declared window keeps the conservative legacy
	// per-result budget instead of inheriting the primary's 64 KiB ceiling.
	exec.setActiveToolBudget(&config.ModelConfig{MaxTokens: 4096}, cfg, agent)
	if exec.toolResultBudgetRunes != 16*1024 {
		t.Fatalf("undeclared-window budget = %d, want 16384", exec.toolResultBudgetRunes)
	}
	// Nor does a window guessed from max_tokens drive the aggregate budget: with
	// no declared window only the per-result cap applies, as before the feature.
	if exec.toolTurnBudgetRunes != 0 {
		t.Fatalf("undeclared-window turn budget = %d, want the aggregate check disabled", exec.toolTurnBudgetRunes)
	}
}
