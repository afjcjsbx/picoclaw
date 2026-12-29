// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

// promptTokensForTurn estimates the prompt about to be sent for the active
// model, preferring the provider-reported usage anchor when it still describes
// the prompt prefix.
func (p *Pipeline) promptTokensForTurn(
	ts *turnState,
	exec *turnExecution,
	provider providers.LLMProvider,
	toolTokens int,
) (int, bool) {
	if promptTokens, anchored := p.anchoredPromptTokens(ts, exec, toolTokens); anchored {
		return promptTokens, true
	}
	total := toolTokens
	for _, m := range exec.messages {
		total += estimateMessageTokensForProvider(provider, m)
	}
	return total, false
}

func (p *Pipeline) preparedCompactionEnabled(ts *turnState) bool {
	if p == nil || ts == nil || ts.agent == nil || p.ContextManager == nil {
		return false
	}
	if !ts.agent.PrepareCompaction || ts.opts.NoHistory || !ts.opts.EnableSummary {
		return false
	}
	_, ok := p.ContextManager.(CompactionPreparer)
	return ok
}

// prepareCompactionBeforeTools starts a background summary pass when the
// prompt has entered the band below the summarize threshold. The active turn
// remains protected by the snapshot, so only completed turns are summarized.
func (p *Pipeline) prepareCompactionBeforeTools(
	ctx context.Context,
	ts *turnState,
	exec *turnExecution,
) {
	if exec == nil || !p.preparedCompactionEnabled(ts) {
		return
	}
	preparer := p.ContextManager.(CompactionPreparer)
	threshold := exec.activeSummarizeThreshold(ts.agent)
	if threshold <= 0 || exec.contextWindow <= 0 {
		return
	}
	provider := exec.activeProvider
	if provider == nil {
		provider = ts.agent.Provider
	}
	toolDefs := filterToolsByTurnProfile(ts.agent.Tools.ToProviderDefs(), ts.profile)
	toolTokens := EstimateToolDefsTokens(toolDefs)
	promptTokens, _ := p.promptTokensForTurn(ts, exec, provider, toolTokens)
	if promptTokens < preparedCompactionBandFloor(threshold) {
		return
	}
	// Past the hard budget a synchronous compaction is mandatory anyway;
	// preparing a summary would not be usable for deferral.
	if promptTokens >= exec.activePromptBudget() {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if exec.preparedCompactionChecked {
		return
	}
	exec.preparedCompactionChecked = true
	preparer.StartPreparedCompaction(ctx, &PrepareCompactionRequest{
		SessionKey:         ts.sessionKey,
		Protection:         exec.activeProtection(p.Cfg, ts.agent),
		ActiveTurnMessages: ts.persistedMessagesSnapshot(),
	})
}

// prepareCompactionAtTurnEnd starts a background summary pass once the
// completed turn's context is near the agent's summarize threshold. The pass
// is detached, so it never delays delivery of the turn's response.
func (p *Pipeline) prepareCompactionAtTurnEnd(ts *turnState) {
	if !p.preparedCompactionEnabled(ts) {
		return
	}
	history, summary := readSessionContext(ts.agent, ts.sessionKey)
	usage := contextUsageFromMessages(ts.agent, history, summary)
	p.prepareCompactionAtTurnEndWithUsage(ts, usage)
}

func (p *Pipeline) prepareCompactionAtTurnEndWithUsage(ts *turnState, usage *bus.ContextUsage) {
	if !p.preparedCompactionEnabled(ts) || usage == nil {
		return
	}
	threshold := summarizeThresholdTokens(ts.agent)
	if threshold <= 0 {
		return
	}
	if usage.UsedTokens < preparedCompactionBandFloor(threshold) {
		return
	}
	if usage.CompressAtTokens > 0 && usage.UsedTokens >= usage.CompressAtTokens {
		// Already over the hard budget: the next LLM call must compact
		// synchronously instead of waiting on a background pass.
		return
	}
	preparer := p.ContextManager.(CompactionPreparer)
	preparer.StartPreparedCompaction(context.Background(), &PrepareCompactionRequest{
		SessionKey: ts.sessionKey,
	})
}
