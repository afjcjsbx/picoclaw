// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/constants"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

// silentReplyDismissTimeout bounds the cleanup of a turn that decided to stay
// silent. The surrounding context may already be canceled by then.
const silentReplyDismissTimeout = 5 * time.Second

const groupSilentReplyPrompt = `## Group Chat

You are replying in a group chat. If a message does not need an answer from you - it is side conversation, is already answered, is only an acknowledgement, or is addressed to someone else - reply with exactly %s and nothing else. That marker is discarded and never delivered. Never use it when you have a real answer.`

// groupSilentReplyPromptPart tells the model that a group turn may end in
// silence. It is injected per turn and never persisted in the conversation.
func groupSilentReplyPromptPart() PromptPart {
	return PromptPart{
		ID:     "instruction.group_silent_reply",
		Layer:  PromptLayerInstruction,
		Slot:   PromptSlotRuntime,
		Source: PromptSource{ID: PromptSourceGroupSilence},
		Content: fmt.Sprintf(
			groupSilentReplyPrompt,
			constants.SilentReplyMarker,
		),
		Cache: PromptCacheNone,
	}
}

// allowsSilentReply reports whether this turn is a root turn in a conversation
// where a bare silence marker suppresses delivery.
func (ts *turnState) allowsSilentReply() bool {
	if ts == nil || ts.depth != 0 || ts.opts.Dispatch.InboundContext == nil {
		return false
	}
	return inboundAllowsSilentReply(ts.opts.Dispatch.InboundContext)
}

func inboundAllowsSilentReply(inbound *bus.InboundContext) bool {
	if inbound == nil {
		return false
	}
	if inbound.AllowSilentReply {
		return true
	}
	return constants.SilentReplySupported(inbound.Channel, inbound.ChatType)
}

// silentReplyState separates a trailing marker from a real reply and reports
// whether the whole response is intentional silence.
func silentReplyState(inbound *bus.InboundContext, response string) (string, bool) {
	if !inboundAllowsSilentReply(inbound) {
		return response, false
	}
	if cleaned := constants.StripTrailingSilentReply(response); cleaned != response {
		return cleaned, false
	}
	return response, constants.IsSilentReply(response)
}

// dismissSilentTurn removes the transient working state of a turn that chose
// not to reply: typing indicator, acknowledgement reaction, tool feedback
// animation, and the placeholder message.
func (al *AgentLoop) dismissSilentTurn(
	ctx context.Context,
	inbound *bus.InboundContext,
	channel, chatID string,
) {
	if al == nil || al.channelManager == nil || strings.TrimSpace(channel) == "" ||
		strings.TrimSpace(chatID) == "" {
		return
	}
	dismissCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), silentReplyDismissTimeout)
	defer cancel()
	al.channelManager.DismissPendingReply(dismissCtx, channel, chatID, inbound)
	logger.InfoCF("agent", "Suppressed silent group reply", map[string]any{
		"channel": channel,
		"chat_id": chatID,
	})
}
