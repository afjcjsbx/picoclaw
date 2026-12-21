package discord

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

// discordAckReaction is the emoji used to acknowledge inbound messages and
// explicit reaction tool calls.
const discordAckReaction = "👀"

// ReactToMessage implements channels.ReactionCapable.
// It adds the acknowledgment reaction (👀) to a message and returns an undo
// function that removes the bot's own reaction. The undo function is
// idempotent.
func (c *DiscordChannel) ReactToMessage(ctx context.Context, chatID, messageID string) (func(), error) {
	if c.session == nil {
		return func() {}, fmt.Errorf("discord session not configured")
	}
	chatID = strings.TrimSpace(chatID)
	messageID = strings.TrimSpace(messageID)
	if chatID == "" || messageID == "" {
		return func() {}, fmt.Errorf("discord react: chat ID and message ID are required")
	}

	err := c.session.MessageReactionAdd(chatID, messageID, discordAckReaction, discordgo.WithContext(ctx))
	if err != nil {
		return func() {}, fmt.Errorf("discord react: %w", err)
	}

	var undone atomic.Bool
	undo := func() {
		if !undone.CompareAndSwap(false, true) {
			return
		}
		undoCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.session.MessageReactionRemove(
			chatID, messageID, discordAckReaction, "@me", discordgo.WithContext(undoCtx),
		); err != nil {
			logger.DebugCF("discord", "Failed to remove reaction", map[string]any{
				"chat_id":    chatID,
				"message_id": messageID,
				"error":      err.Error(),
			})
		}
	}
	return undo, nil
}
