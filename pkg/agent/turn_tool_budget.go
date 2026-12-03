package agent

import (
	"github.com/sipeed/picoclaw/pkg/config"
	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

// setActiveModelConfig records the model config that serves the turn and
// derives its context and tool-result budgets. Every model switch goes through
// this method, so a caller cannot change the model and leave the budgets stale.
func (exec *turnExecution) setActiveModelConfig(
	mc *config.ModelConfig,
	cfg *config.Config,
	agent *AgentInstance,
) {
	exec.activeModelConfig = mc
	exec.setActiveToolBudget(mc, cfg, agent)
}

// setActiveToolBudget resolves the context window and tool-result budgets for
// the model that is actually serving the turn. It is called whenever the active
// model changes: initial selection, routing escalation, image routing, a
// hook-selected model, or a successful fallback candidate.
func (exec *turnExecution) setActiveToolBudget(
	mc *config.ModelConfig,
	cfg *config.Config,
	agent *AgentInstance,
) {
	if exec == nil || agent == nil {
		return
	}
	if cfg == nil {
		exec.contextWindow = agent.ContextWindow
		exec.contextWindowKnown = agent.ContextWindowKnown
		exec.maxTokens = agent.MaxTokens
		exec.toolResultBudgetRunes = agent.MaxInlineResultRunes
		exec.toolTurnBudgetRunes = agent.ToolTurnBudgetRunes
		return
	}

	defaults := &cfg.Agents.Defaults
	contextWindow := agent.ContextWindow
	maxTokens := agent.MaxTokens
	windowKnown := agent.ContextWindowKnown
	if mc != nil {
		maxTokens = resolveMaxTokens(defaults, mc)
		contextWindow = resolveContextWindow(defaults, mc, maxTokens)
		windowKnown = resolveContextWindowKnown(defaults, mc)
	}
	inline, turn := toolshared.ResultBudgets(
		contextWindow,
		windowKnown,
		cfg.Tools.GetMaxInlineResultChars(),
	)
	exec.contextWindow = contextWindow
	exec.contextWindowKnown = windowKnown
	exec.maxTokens = maxTokens
	exec.toolResultBudgetRunes = inline
	exec.toolTurnBudgetRunes = turn
}

// activePromptBudget is the prompt budget for the model serving the turn.
// newTurnExecution seeds the window from the agent, so it is always set.
func (exec *turnExecution) activePromptBudget() int {
	return usableContextTokensFor(exec.contextWindow, exec.maxTokens)
}

// activeSummarizeThreshold is the soft summarization trigger for the active
// model. It mirrors summarizeThresholdTokens but uses the turn's window.
func (exec *turnExecution) activeSummarizeThreshold(agent *AgentInstance) int {
	if agent == nil {
		return 0
	}
	return summarizeThresholdFor(exec.contextWindow, exec.maxTokens, agent.SummarizeTokenPercent)
}

// activeProtection resolves the head/tail policy, and the summarize threshold
// that goes with it, for the active model. It returns nil when the active window
// is unknown, leaving the agent's policy in place.
func (exec *turnExecution) activeProtection(cfg *config.Config, agent *AgentInstance) *ContextProtection {
	if exec == nil || cfg == nil || exec.contextWindow <= 0 {
		return nil
	}
	protection := resolveContextProtection(&cfg.Agents.Defaults, exec.contextWindow, exec.maxTokens)
	protection.SummarizeThreshold = exec.activeSummarizeThreshold(agent)
	return &protection
}
