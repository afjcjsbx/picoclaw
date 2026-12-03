package agent

import (
	"github.com/sipeed/picoclaw/pkg/config"
	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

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
		windowKnown = mc.ContextWindow > 0 || defaults.ContextWindow > 0
	}
	exec.setActiveToolBudgetFor(contextWindow, maxTokens, windowKnown, cfg, agent)
}

// setActiveToolBudgetFor applies budgets for an explicit window. The fallback
// chain uses it to keep the smaller window when the next request may retry a
// different candidate.
func (exec *turnExecution) setActiveToolBudgetFor(
	contextWindow, maxTokens int,
	windowKnown bool,
	cfg *config.Config,
	agent *AgentInstance,
) {
	if exec == nil || agent == nil || cfg == nil {
		return
	}
	inline := toolshared.ResultBudgetRunes(
		contextWindow,
		windowKnown,
		cfg.Tools.GetMaxInlineResultChars(),
	)
	turn := toolshared.TurnBudgetRunes(contextWindow)
	if inline <= 0 {
		turn = 0
	}
	exec.contextWindow = contextWindow
	exec.contextWindowKnown = windowKnown
	exec.maxTokens = maxTokens
	exec.toolResultBudgetRunes = inline
	exec.toolTurnBudgetRunes = turn
}

// activePromptBudget is the prompt budget for the model serving the turn. A
// zero-valued execution (for example a test or an injected provider) falls back
// to the agent's resolved primary values.
func (exec *turnExecution) activePromptBudget(agent *AgentInstance) int {
	contextWindow, maxTokens := exec.contextWindow, exec.maxTokens
	if agent != nil {
		if contextWindow <= 0 {
			contextWindow = agent.ContextWindow
		}
		if maxTokens <= 0 {
			maxTokens = agent.MaxTokens
		}
	}
	return usableContextTokensFor(contextWindow, maxTokens)
}

// activeSummarizeThreshold is the soft summarization trigger for the active
// model. It mirrors summarizeThresholdTokens but uses the turn's window.
func (exec *turnExecution) activeSummarizeThreshold(agent *AgentInstance) int {
	if agent == nil {
		return 0
	}
	contextWindow, maxTokens := exec.contextWindow, exec.maxTokens
	if contextWindow <= 0 {
		contextWindow = agent.ContextWindow
	}
	if maxTokens <= 0 {
		maxTokens = agent.MaxTokens
	}
	return summarizeThresholdFor(contextWindow, maxTokens, agent.SummarizeTokenPercent)
}

// activeProtection resolves the head/tail policy for the active model. It
// returns nil when the active window is unknown, leaving the agent's policy in
// place.
func (exec *turnExecution) activeProtection(cfg *config.Config) *ContextProtection {
	if exec == nil || cfg == nil || exec.contextWindow <= 0 {
		return nil
	}
	protection := resolveContextProtection(&cfg.Agents.Defaults, exec.contextWindow, exec.maxTokens)
	return &protection
}
