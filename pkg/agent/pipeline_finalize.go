// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

// Finalize handles turn finalization, either:
// - Early return when allResponsesHandled=true (ExecuteTools already finalized)
// - Normal finalization for allResponsesHandled=false (sets finalContent, saves session, compact)
func (p *Pipeline) Finalize(
	ctx context.Context,
	turnCtx context.Context,
	ts *turnState,
	exec *turnExecution,
	turnStatus TurnEndStatus,
	finalContent string,
) (turnResult, error) {
	al := p.al
	ts.sealTurnUsage()

	// When allResponsesHandled=true, ExecuteTools already finalized
	// (added handledToolResponseSummary, saved session, set phase to Completed).
	// But still check for hard abort - if requested, abort the turn.
	if exec.allResponsesHandled {
		if ts.hardAbortRequested() {
			return al.abortTurn(ts)
		}
		ts.setPhase(TurnPhaseCompleted)
		return turnResult{
			finalContent: finalContent,
			modelName:    exec.llmModelName,
			status:       turnStatus,
			followUps:    append([]bus.InboundMessage(nil), ts.followUps...),
		}, nil
	}

	ts.setPhase(TurnPhaseFinalizing)
	ts.setFinalContent(finalContent)
	if !ts.opts.NoHistory {
		finalMsg := providers.Message{
			Role:             "assistant",
			Content:          finalContent,
			ModelName:        exec.llmModelName,
			ReasoningContent: responseReasoningContent(exec.response),
			Usage:            ts.GetTurnUsage(),
		}
		warnSessionStoreError(
			ts.sessionKey,
			"add full message",
			ts.agent.Sessions.AddFullMessage(ctx, ts.sessionKey, finalMsg),
		)
		ts.recordPersistedMessage(finalMsg)
		ts.ingestMessage(turnCtx, al, finalMsg)
		if err := ts.agent.Sessions.Save(ctx, ts.sessionKey); err != nil {
			al.emitEvent(
				runtimeevents.KindAgentError,
				ts.eventMeta("runTurn", "turn.error"),
				ErrorPayload{
					Stage:   "session_save",
					Message: err.Error(),
				},
			)
			cancelConfiguredStreamingLLM(turnCtx, exec)
			return turnResult{status: TurnEndStatusError}, err
		}
	}

	if !ts.opts.NoHistory && ts.opts.EnableSummary {
		// Post-turn compaction reshapes the shared session for later turns, so
		// it sizes to the agent's own window, not to whichever model (a light
		// tier, an escalation or a fallback) happened to answer this turn.
		al.contextManager.Compact(
			turnCtx,
			&CompactRequest{
				SessionKey: ts.sessionKey,
				Reason:     ContextCompressReasonSummarize,
				Budget:     usableContextTokens(ts.agent),
			},
		)
		forgetSeenReads(ts.agent, ts.sessionKey)
	}

	contextUsage, _ := al.currentContextUsage(ts.agent, ts.sessionKey)
	// A group turn that ends in a silence marker must not stream or publish its
	// final text. Cancel the stream (clearing a visible draft) and leave the
	// placeholder cleanup to the delivery path. A real reply that merely ends
	// with a trailing marker is delivered without the marker.
	deliveryContent := finalContent
	silent := false
	if ts.allowsSilentReply() {
		deliveryContent, silent = silentReplyState(ts.opts.Dispatch.InboundContext, finalContent)
	}
	var streamErr error
	if silent {
		cancelConfiguredStreamingLLM(turnCtx, exec)
	} else {
		streamErr = finalizeConfiguredStreamingLLM(turnCtx, ts, exec, deliveryContent, contextUsage)
	}
	// If streaming never became visible, keep the legacy Pico interim publish path
	// so the final answer is still delivered outside normal SendResponse.
	if !silent &&
		((streamErr != nil && !isConfiguredStreamingVisibleError(streamErr)) || exec.streamingFallback) &&
		!ts.opts.SendResponse && ts.opts.AllowInterimPicoPublish && deliveryContent != "" {
		msg := outboundMessageForTurnWithOptions(ts, deliveryContent, outboundTurnMessageOptions{
			modelName: exec.llmModelName,
		})
		msg.ContextUsage = contextUsage
		msg.Usage = ts.GetTurnUsage().TokenUsage()
		markFinalOutbound(&msg)
		_ = al.bus.PublishOutbound(turnCtx, msg)
	}
	if streamErr != nil && isConfiguredStreamingVisibleError(streamErr) {
		ts.setPhase(TurnPhaseCompleted)
		return turnResult{
			finalContent: finalContent,
			status:       TurnEndStatusError,
			followUps:    append([]bus.InboundMessage(nil), ts.followUps...),
		}, streamErr
	}
	ts.setPhase(TurnPhaseCompleted)
	return turnResult{
		finalContent: finalContent,
		modelName:    exec.llmModelName,
		status:       turnStatus,
		followUps:    append([]bus.InboundMessage(nil), ts.followUps...),
	}, nil
}
