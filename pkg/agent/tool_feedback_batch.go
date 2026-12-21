// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

// toolFeedbackBatch publishes the tool feedback for the tool calls of one LLM
// response as a single chat message. The first call that reaches publish also
// lists the calls after it with their arguments; later calls of the same
// response publish nothing.
type toolFeedbackBatch struct {
	al   *AgentLoop
	ts   *turnState
	exec *turnExecution
	sent bool
}

func newToolFeedbackBatch(al *AgentLoop, ts *turnState, exec *turnExecution) *toolFeedbackBatch {
	return &toolFeedbackBatch{
		al:   al,
		ts:   ts,
		exec: exec,
	}
}

// publish sends the feedback for exec.normalizedToolCalls[index], which runs as
// toolName with toolArgs after BeforeTool hooks. The first call that reaches
// this point lists every call of the same LLM response, and later calls publish
// nothing.
func (b *toolFeedbackBatch) publish(
	ctx context.Context,
	index int,
	toolCall providers.ToolCall,
	toolName string,
	toolArgs map[string]any,
	messages []providers.Message,
) {
	if !shouldPublishToolFeedback(b.al.cfg, b.ts) || b.ts.channel == "pico" {
		return
	}
	if b.sent {
		return
	}

	maxArgsLen := b.al.cfg.Agents.Defaults.GetToolFeedbackMaxArgsLength()
	explanation := toolFeedbackExplanationForToolCall(b.exec.response, toolCall, messages)
	if b.ts.repeatsToolFeedbackExplanation(explanation) {
		explanation = ""
	}
	calls := []utils.ToolFeedbackCall{{
		Name:        toolName,
		ArgsPreview: toolFeedbackArgsPreview(toolArgs, maxArgsLen),
	}}
	for _, next := range b.exec.normalizedToolCalls[index+1:] {
		calls = append(calls, utils.ToolFeedbackCall{
			Name:        next.Name,
			ArgsPreview: toolFeedbackArgsPreview(next.Arguments, maxArgsLen),
		})
	}
	content := utils.FormatMergedToolFeedbackMessage(calls, explanation)
	b.sent = true

	fbCtx, fbCancel := context.WithTimeout(ctx, 3*time.Second)
	defer fbCancel()
	_ = b.al.bus.PublishOutbound(fbCtx, outboundMessageForTurnWithOptions(
		b.ts,
		content,
		outboundTurnMessageOptions{kind: messageKindToolFeedback},
	))
}
