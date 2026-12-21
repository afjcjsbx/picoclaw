package discord

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/identity"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

const (
	discordEventPublishTimeout = 5 * time.Second
	discordEventContentLimit   = 600
	// discordEventMessageCacheSize bounds the per-channel message cache used
	// by the message update/delete handlers. It is only enabled when at least
	// one message event is forwarded.
	discordEventMessageCacheSize = 100

	discordEventMemberJoined   = "discord:member_join"
	discordEventMemberLeft     = "discord:member_leave"
	discordEventMessageUpdated = "discord:message_update"
	discordEventMessageDeleted = "discord:message_delete"
	discordEventWelcomeHint    = " A welcome message is appropriate if this server greets new members."
	discordEventUpdateHint     = "\nConsider whether an earlier answer referenced the edited content."
	discordEventDeleteHint     = "\nConsider whether an earlier answer referenced the deleted message."
	discordEventUnknownContent = "(empty)"
	discordEventUnknownUser    = "an unknown user"
	discordEventUnknownChannel = "an unknown channel"
)

// handleGuildMemberAdd forwards a new guild member to the agent so it can
// welcome them when the server uses a greeting flow.
func (c *DiscordChannel) handleGuildMemberAdd(s *discordgo.Session, e *discordgo.GuildMemberAdd) {
	if c == nil || c.config == nil || !c.config.Events.MemberJoin || e == nil || e.Member == nil {
		return
	}
	if e.User == nil || e.User.Bot || (c.botUserID != "" && e.User.ID == c.botUserID) {
		return
	}

	target := c.memberEventChannel(s, e.GuildID)
	if target == "" {
		logger.DebugCF(
			"discord",
			"Skipping member join event without a target channel",
			map[string]any{
				"guild_id": e.GuildID,
				"user_id":  e.User.ID,
			},
		)
		return
	}

	parts := []string{
		fmt.Sprintf("Discord member joined: %s", discordUserEventLabel(e.User, e.Nick)),
	}
	if guild := c.guildEventLabel(s, e.GuildID); guild != "" {
		parts = append(parts, fmt.Sprintf("server %q (ID %s)", guild, e.GuildID))
	}
	if guild := c.stateGuild(s, e.GuildID); guild != nil && guild.MemberCount > 0 {
		parts = append(parts, fmt.Sprintf("member count %d", guild.MemberCount))
	}
	content := strings.Join(parts, ", ") + "." + discordEventWelcomeHint
	c.publishSystemEvent(target, discordEventMemberJoined, content)
}

// handleGuildMemberRemove forwards a member departure to the agent.
func (c *DiscordChannel) handleGuildMemberRemove(
	s *discordgo.Session,
	e *discordgo.GuildMemberRemove,
) {
	if c == nil || c.config == nil || !c.config.Events.MemberLeave || e == nil || e.Member == nil {
		return
	}
	if e.User == nil || e.User.Bot || (c.botUserID != "" && e.User.ID == c.botUserID) {
		return
	}

	target := c.memberEventChannel(s, e.GuildID)
	if target == "" {
		logger.DebugCF(
			"discord",
			"Skipping member leave event without a target channel",
			map[string]any{
				"guild_id": e.GuildID,
				"user_id":  e.User.ID,
			},
		)
		return
	}

	parts := []string{
		fmt.Sprintf("Discord member left: %s", discordUserEventLabel(e.User, e.Nick)),
	}
	if guild := c.guildEventLabel(s, e.GuildID); guild != "" {
		parts = append(parts, fmt.Sprintf("server %q (ID %s)", guild, e.GuildID))
	}
	if guild := c.stateGuild(s, e.GuildID); guild != nil && guild.MemberCount > 0 {
		parts = append(parts, fmt.Sprintf("member count %d", guild.MemberCount))
	}
	content := strings.Join(parts, ", ") + "."
	c.publishSystemEvent(target, discordEventMemberLeft, content)
}

// handleMessageUpdate forwards user edits to the agent. Embed and link-preview
// refreshes are ignored: only a change to the message body produces a notice.
func (c *DiscordChannel) handleMessageUpdate(s *discordgo.Session, e *discordgo.MessageUpdate) {
	if c == nil || c.config == nil || !c.config.Events.MessageUpdate || e == nil ||
		e.Message == nil {
		return
	}
	msg := e.Message
	if !c.messageEventAllowed(msg) {
		return
	}
	// Without a cached previous revision this is likely an embed-only update,
	// which carries no user-authored content change. Discord may also omit the
	// content field on preview refreshes; treat an empty body as no edit.
	if e.BeforeUpdate == nil || e.BeforeUpdate.Content == msg.Content || msg.Content == "" {
		return
	}

	content := fmt.Sprintf(
		"Discord message edited in %s by %s (message ID %s).\nPrevious content:\n%s\nNew content:\n%s",
		c.channelEventLabel(s, msg.ChannelID, msg.GuildID),
		discordUserEventLabel(msg.Author, ""),
		msg.ID,
		discordEventContentBlock(e.BeforeUpdate.Content),
		discordEventContentBlock(msg.Content),
	) + discordEventUpdateHint
	c.publishSystemEvent(msg.ChannelID, discordEventMessageUpdated, content)
}

// handleMessageDelete forwards user deletions to the agent so it can correct
// answers that referenced the removed message.
func (c *DiscordChannel) handleMessageDelete(s *discordgo.Session, e *discordgo.MessageDelete) {
	if c == nil || c.config == nil || !c.config.Events.MessageDelete || e == nil ||
		e.Message == nil {
		return
	}
	// The deleted content and author are only known from the bounded gateway
	// message cache. Without them the notice would carry no useful context.
	if e.BeforeDelete == nil {
		return
	}
	msg := e.BeforeDelete
	if msg.ID == "" || !c.messageEventAllowed(msg) {
		return
	}

	content := fmt.Sprintf(
		"Discord message deleted in %s by %s (message ID %s).\nDeleted content:\n%s",
		c.channelEventLabel(s, msg.ChannelID, msg.GuildID),
		discordUserEventLabel(msg.Author, ""),
		msg.ID,
		discordEventContentBlock(msg.Content),
	) + discordEventDeleteHint
	c.publishSystemEvent(msg.ChannelID, discordEventMessageDeleted, content)
}

// publishSystemEvent publishes a channel event on the system lane. The agent
// processes it as a system notice and sends any answer back to targetChannelID.
func (c *DiscordChannel) publishSystemEvent(targetChannelID, event, content string) {
	targetChannelID = strings.TrimSpace(targetChannelID)
	if targetChannelID == "" || strings.TrimSpace(content) == "" || c.bus == nil {
		return
	}

	channelName := "discord"
	if c.BaseChannel != nil {
		if name := c.Name(); name != "" {
			channelName = name
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), discordEventPublishTimeout)
	defer cancel()
	err := c.bus.PublishInbound(ctx, bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:  "system",
			ChatID:   channelName + ":" + targetChannelID,
			ChatType: "channel",
			SenderID: event,
		},
		Content: content,
	})
	if err != nil {
		logger.WarnCF("discord", "Failed to publish Discord event", map[string]any{
			"event":      event,
			"channel_id": targetChannelID,
			"error":      err.Error(),
		})
		return
	}

	logger.DebugCF("discord", "Forwarded Discord event to agent", map[string]any{
		"event":      event,
		"channel_id": targetChannelID,
	})
}

// messageEventAllowed applies the same sender and channel filters used for
// regular inbound messages.
func (c *DiscordChannel) messageEventAllowed(msg *discordgo.Message) bool {
	if c == nil || c.BaseChannel == nil || c.config == nil || msg == nil || msg.Author == nil {
		return false
	}
	if msg.Author.Bot || (c.botUserID != "" && msg.Author.ID == c.botUserID) {
		return false
	}
	if msg.GuildID == "" {
		if !c.config.DMAllowed() {
			return false
		}
	} else if !c.channelAllowed(msg.ChannelID) {
		return false
	}

	sender := bus.SenderInfo{
		Platform:    "discord",
		PlatformID:  msg.Author.ID,
		CanonicalID: identity.BuildCanonicalID("discord", msg.Author.ID),
		Username:    msg.Author.Username,
		DisplayName: discordUserDisplayName(msg.Author),
	}
	return c.IsAllowedSender(sender)
}

// memberEventChannel resolves where member join/leave notices should be
// delivered: the explicit events.channel_id, or the guild system channel.
func (c *DiscordChannel) memberEventChannel(s *discordgo.Session, guildID string) string {
	if c == nil || c.config == nil {
		return ""
	}
	if id := strings.TrimSpace(c.config.Events.MemberChannelID); id != "" {
		return id
	}
	guild := c.stateGuild(s, guildID)
	if guild == nil {
		return ""
	}
	id := strings.TrimSpace(guild.SystemChannelID)
	if id == "" || !c.channelAllowed(id) {
		return ""
	}
	return id
}

func (c *DiscordChannel) stateGuild(s *discordgo.Session, guildID string) *discordgo.Guild {
	if s == nil || s.State == nil || guildID == "" {
		return nil
	}
	guild, err := s.State.Guild(guildID)
	if err != nil {
		return nil
	}
	return guild
}

func (c *DiscordChannel) guildEventLabel(s *discordgo.Session, guildID string) string {
	guild := c.stateGuild(s, guildID)
	if guild == nil {
		return ""
	}
	return strings.TrimSpace(guild.Name)
}

func (c *DiscordChannel) channelEventLabel(s *discordgo.Session, channelID, guildID string) string {
	if guildID == "" {
		return fmt.Sprintf("a direct message channel (ID %s)", channelID)
	}
	if s != nil && s.State != nil {
		if channel, err := s.State.Channel(channelID); err == nil && channel != nil {
			if name := strings.TrimSpace(channel.Name); name != "" {
				return fmt.Sprintf("#%s (ID %s)", name, channelID)
			}
		}
	}
	if channelID == "" {
		return discordEventUnknownChannel
	}
	return fmt.Sprintf("channel ID %s", channelID)
}

func discordUserEventLabel(user *discordgo.User, nickname string) string {
	if user == nil {
		return discordEventUnknownUser
	}
	label := "@" + user.Username
	display := strings.TrimSpace(nickname)
	if display == "" {
		display = strings.TrimSpace(user.GlobalName)
	}
	if display != "" && display != user.Username {
		label += fmt.Sprintf(" (%q)", display)
	}
	return fmt.Sprintf("%s, ID %s", label, user.ID)
}

func discordUserDisplayName(user *discordgo.User) string {
	if user == nil {
		return ""
	}
	if user.Discriminator != "" && user.Discriminator != "0" {
		return user.Username + "#" + user.Discriminator
	}
	return user.Username
}

func discordEventContentBlock(content string) string {
	content = strings.TrimSpace(content)
	if content == "" {
		return discordEventUnknownContent
	}
	return utils.Truncate(content, discordEventContentLimit)
}
