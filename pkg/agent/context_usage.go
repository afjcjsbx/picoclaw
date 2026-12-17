package agent

import (
	"context"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

// currentContextUsage returns the usage of the prompt the active ContextManager
// assembles for the session, plus the number of messages in that prompt. The
// manager is the source of truth: seahorse compaction folds old messages into
// summaries in its own store without rewriting the JSONL session history, so
// reading Sessions directly would keep reporting the pre-compaction size.
// Falls back to the session store when assembly fails.
func (al *AgentLoop) currentContextUsage(
	agent *AgentInstance,
	sessionKey string,
) (*bus.ContextUsage, int) {
	if agent == nil || agent.Sessions == nil {
		return nil, 0
	}
	if al != nil && al.contextManager != nil {
		assembled, err := al.contextManager.Assemble(context.Background(), &AssembleRequest{
			SessionKey: sessionKey,
			Budget:     agent.ContextWindow,
			MaxTokens:  agent.MaxTokens,
		})
		switch {
		case err != nil:
			warnSessionStoreError(sessionKey, "assemble context usage", err)
		case assembled != nil:
			return contextUsageFromMessages(agent, assembled.History, assembled.Summary), len(assembled.History)
		}
	}

	history, summary := readSessionContext(agent, sessionKey)
	return contextUsageFromMessages(agent, history, summary), len(history)
}

// readSessionContext reads the raw history and summary. This is a best-effort
// estimator used by the UI and command stats, so read failures are logged and
// the zero value is used instead of aborting the estimate.
func readSessionContext(agent *AgentInstance, sessionKey string) ([]providers.Message, string) {
	history, err := agent.Sessions.GetHistory(context.Background(), sessionKey)
	if err != nil {
		warnSessionStoreError(sessionKey, "get history", err)
		history = []providers.Message{}
	}
	summary, err := agent.Sessions.GetSummary(context.Background(), sessionKey)
	if err != nil {
		warnSessionStoreError(sessionKey, "get summary", err)
		summary = ""
	}
	return history, summary
}

// contextUsageFromMessages estimates usage for a concrete prompt context.
// summary must be the summary BuildMessages will inject, which is why assembled
// contexts pass the ContextManager's summary instead of the session store's.
func contextUsageFromMessages(
	agent *AgentInstance,
	history []providers.Message,
	summary string,
) *bus.ContextUsage {
	if agent == nil {
		return nil
	}
	contextWindow := agent.ContextWindow
	if contextWindow <= 0 {
		return nil
	}

	historyTokens := 0
	for _, m := range history {
		historyTokens += estimateMessageTokensForProvider(agent.Provider, m)
	}

	// System message tokens: uses EstimateSystemTokens which mirrors
	// the full system message composition in BuildMessages (static prompt,
	// dynamic context, active skills, summary with wrapping prefix).
	systemTokens := 0
	if agent.ContextBuilder != nil {
		// Pass nil for active skills: skills are only injected when the user
		// explicitly activates them via /use, which is rare. Using nil matches
		// the common case and avoids over-counting all installed skills.
		systemTokens = agent.ContextBuilder.EstimateSystemTokens(summary, nil)
	}

	// Tool definition tokens
	toolTokens := 0
	if agent.Tools != nil {
		toolTokens = EstimateToolDefsTokens(agent.Tools.ToProviderDefs())
	}

	// Used = history + system (includes summary) + tools
	usedTokens := historyTokens + systemTokens + toolTokens

	return newContextUsage(
		contextWindow,
		agent.MaxTokens,
		agent.SummarizeTokenPercent,
		usedTokens,
		historyTokens,
	)
}

// contextUsageFromPrompt estimates usage for a prompt that is already built.
// The system message is part of messages, so it is counted there instead of
// being estimated again; toolDefs are the definitions sent with that prompt.
func contextUsageFromPrompt(
	agent *AgentInstance,
	contextWindow, maxTokens int,
	messages []providers.Message,
	toolDefs []providers.ToolDefinition,
) *bus.ContextUsage {
	if agent == nil {
		return nil
	}
	start := promptPrefixStart(messages)
	usedTokens := EstimateToolDefsTokens(toolDefs)
	historyTokens := 0
	for i, msg := range messages {
		tokens := estimateMessageTokensForProvider(agent.Provider, msg)
		usedTokens += tokens
		if i >= start {
			historyTokens += tokens
		}
	}
	return newContextUsage(
		contextWindow,
		maxTokens,
		agent.SummarizeTokenPercent,
		usedTokens,
		historyTokens,
	)
}

func newContextUsage(
	contextWindow, maxTokens, summarizeTokenPercent, usedTokens, historyTokens int,
) *bus.ContextUsage {
	if contextWindow <= 0 {
		return nil
	}

	// Effective budget = contextWindow minus output reserve (maxTokens)
	effectiveWindow := usableContextTokensFor(contextWindow, maxTokens)

	// compressAt = effectiveWindow: aligns with isOverContextBudget's
	// proactive trigger (msgTokens + toolTokens + maxTokens > contextWindow).
	compressAt := effectiveWindow

	// summarizeAt = soft summarization trigger, compared against UsedTokens
	// before every LLM call (see Pipeline.CompactBeforeLLM).
	summarizeAt := summarizeThresholdFor(contextWindow, maxTokens, summarizeTokenPercent)

	usedPercent := 0
	if compressAt > 0 {
		usedPercent = usedTokens * 100 / compressAt
	}
	if usedPercent > 100 {
		usedPercent = 100
	}

	return &bus.ContextUsage{
		UsedTokens:        usedTokens,
		TotalTokens:       contextWindow,
		HistoryTokens:     historyTokens,
		CompressAtTokens:  compressAt,
		SummarizeAtTokens: summarizeAt,
		UsedPercent:       usedPercent,
	}
}

// usableContextTokens is the prompt budget left once the output reserve
// (MaxTokens) is taken out of the context window.
func usableContextTokens(agent *AgentInstance) int {
	return usableContextTokensFor(agent.ContextWindow, agent.MaxTokens)
}

func usableContextTokensFor(contextWindow, maxTokens int) int {
	if usable := contextWindow - maxTokens; usable >= 0 {
		return usable
	}
	return contextWindow
}

// summarizeThresholdTokens is the prompt size at which summarization starts:
// SummarizeTokenPercent of the usable window, capped at the window itself so
// summarization never fires later than emergency compression.
// CompactBeforeLLM compares it against the real prompt size from the session's
// usage anchor when the provider reported one, and against the heuristic
// otherwise.
func summarizeThresholdTokens(agent *AgentInstance) int {
	return summarizeThresholdFor(agent.ContextWindow, agent.MaxTokens, agent.SummarizeTokenPercent)
}

func summarizeThresholdFor(contextWindow, maxTokens, percent int) int {
	usable := usableContextTokensFor(contextWindow, maxTokens)
	threshold := usable * percent / 100
	if threshold <= 0 || threshold > usable {
		return usable
	}
	return threshold
}
