package discord

import (
	"context"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

const maxDiscordConversationDepth = 32

type discordMessageFetcher func(context.Context, string, string) (*discordgo.Message, error)

// resolveDiscordConversationID returns the root message ID for a Discord reply
// chain. A top-level message starts a new conversation; replies inherit the
// root of the message they reference.
func resolveDiscordConversationID(
	ctx context.Context,
	message *discordgo.Message,
	fetch discordMessageFetcher,
) string {
	if message == nil {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}

	channelID := strings.TrimSpace(message.ChannelID)
	current := message
	fallbackID := strings.TrimSpace(message.ID)
	seen := make(map[string]struct{}, maxDiscordConversationDepth)

	for depth := 0; depth < maxDiscordConversationDepth && current != nil; depth++ {
		if id := strings.TrimSpace(current.ID); id != "" {
			if _, exists := seen[id]; exists {
				return strings.TrimSpace(message.ID)
			}
			seen[id] = struct{}{}
			fallbackID = id
		}

		reference := current.MessageReference
		if reference == nil || strings.TrimSpace(reference.MessageID) == "" {
			return fallbackID
		}

		parentID := strings.TrimSpace(reference.MessageID)
		parentChannelID := strings.TrimSpace(reference.ChannelID)
		if parentChannelID == "" {
			parentChannelID = channelID
		}
		if parentChannelID != channelID {
			// Cross-channel replies must not continue a conversation in another
			// chat. The current message starts an independent root instead.
			return strings.TrimSpace(message.ID)
		}
		if _, exists := seen[parentID]; exists {
			return strings.TrimSpace(message.ID)
		}

		fallbackID = parentID
		parent := current.ReferencedMessage
		if parent != nil && strings.TrimSpace(parent.ID) != "" && strings.TrimSpace(parent.ID) != parentID {
			parent = nil
		}
		if parent != nil &&
			strings.TrimSpace(parent.ChannelID) != "" &&
			strings.TrimSpace(parent.ChannelID) != channelID {
			return strings.TrimSpace(message.ID)
		}
		if parent == nil {
			if fetch == nil {
				return parentID
			}
			fetched, err := fetch(ctx, channelID, parentID)
			if err != nil || fetched == nil {
				// The immediate parent is still a stable fallback when Discord
				// cannot return a deleted or inaccessible message.
				return parentID
			}
			parent = fetched
		}
		current = parent
	}

	return fallbackID
}

func (c *DiscordChannel) conversationID(session *discordgo.Session, message *discordgo.Message) string {
	if session == nil {
		return resolveDiscordConversationID(context.Background(), message, nil)
	}

	ctx := c.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	return resolveDiscordConversationID(ctx, message, func(
		ctx context.Context,
		channelID, messageID string,
	) (*discordgo.Message, error) {
		return session.ChannelMessage(channelID, messageID, discordgo.WithContext(ctx))
	})
}
