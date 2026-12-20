package discord

import (
	"context"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/stretchr/testify/require"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func newObserveTestDiscordChannel(
	t *testing.T,
	groupTrigger config.GroupTriggerConfig,
) (*DiscordChannel, *bus.MessageBus) {
	t.Helper()

	session, err := discordgo.New("Bot test-token")
	require.NoError(t, err)
	session.State.User = &discordgo.User{ID: "bot-1"}

	messageBus := bus.NewMessageBus()
	ch := &DiscordChannel{
		BaseChannel: channels.NewBaseChannel("discord", nil, messageBus, []string{"*"},
			channels.WithGroupTrigger(groupTrigger),
		),
		session:   session,
		config:    &config.DiscordSettings{},
		ctx:       context.Background(),
		botUserID: "bot-1",
	}
	return ch, messageBus
}

func TestHandleMessage_ObserveUnmentionedGuildMessage(t *testing.T) {
	ch, messageBus := newObserveTestDiscordChannel(t, config.GroupTriggerConfig{
		MentionOnly:                     true,
		ObserveUnmentionedGroupMessages: true,
	})

	ch.handleMessage(ch.session, &discordgo.MessageCreate{Message: &discordgo.Message{
		ID:        "msg-1",
		GuildID:   "guild-1",
		ChannelID: "channel-1",
		Author:    &discordgo.User{ID: "user-1", Username: "alice"},
		Content:   "hello everyone",
	}})

	select {
	case inbound := <-messageBus.InboundChan():
		require.True(t, inbound.Context.Observe, "observed message must carry the observe flag")
		require.Equal(t, "hello everyone", inbound.Content)
		require.Equal(t, "user-1", inbound.Context.SenderID)
		require.Equal(t, "alice", inbound.Sender.Username)
		require.Empty(t, inbound.Media)
	case <-time.After(time.Second):
		t.Fatal("observed guild message was not forwarded")
	}
}

func TestHandleMessage_ObserveUnmentionedGuildAttachmentOnly(t *testing.T) {
	ch, messageBus := newObserveTestDiscordChannel(t, config.GroupTriggerConfig{
		MentionOnly:                     true,
		ObserveUnmentionedGroupMessages: true,
	})

	ch.handleMessage(ch.session, &discordgo.MessageCreate{Message: &discordgo.Message{
		ID:        "msg-2",
		GuildID:   "guild-1",
		ChannelID: "channel-1",
		Author:    &discordgo.User{ID: "user-1", Username: "alice"},
		Attachments: []*discordgo.MessageAttachment{{
			Filename: "image.png",
			URL:      "http://127.0.0.1/image.png",
		}},
	}})

	select {
	case inbound := <-messageBus.InboundChan():
		require.True(t, inbound.Context.Observe)
		require.Equal(t, "[attachment: image.png]", inbound.Content)
		require.Empty(t, inbound.Media, "observed attachments must not be downloaded")
	case <-time.After(time.Second):
		t.Fatal("observed attachment message was not forwarded")
	}
}

func TestHandleMessage_ObserveSkipsCommandsAndBots(t *testing.T) {
	tests := []struct {
		name   string
		author *discordgo.User
		text   string
	}{
		{
			name:   "command for another bot",
			author: &discordgo.User{ID: "user-1", Username: "alice"},
			text:   "/start",
		},
		{
			name:   "message from another bot",
			author: &discordgo.User{ID: "bot-2", Username: "helper", Bot: true},
			text:   "bot chatter",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ch, messageBus := newObserveTestDiscordChannel(t, config.GroupTriggerConfig{
				MentionOnly:                     true,
				ObserveUnmentionedGroupMessages: true,
			})

			ch.handleMessage(ch.session, &discordgo.MessageCreate{Message: &discordgo.Message{
				ID:        "msg-3",
				GuildID:   "guild-1",
				ChannelID: "channel-1",
				Author:    tc.author,
				Content:   tc.text,
			}})

			select {
			case inbound := <-messageBus.InboundChan():
				t.Fatalf("message must not be observed: %#v", inbound)
			default:
			}
		})
	}
}

func TestHandleMessage_ObserveDisabledDropsUnmentionedMessage(t *testing.T) {
	ch, messageBus := newObserveTestDiscordChannel(t, config.GroupTriggerConfig{MentionOnly: true})

	ch.handleMessage(ch.session, &discordgo.MessageCreate{Message: &discordgo.Message{
		ID:        "msg-4",
		GuildID:   "guild-1",
		ChannelID: "channel-1",
		Author:    &discordgo.User{ID: "user-1", Username: "alice"},
		Content:   "hello everyone",
	}})

	select {
	case inbound := <-messageBus.InboundChan():
		t.Fatalf("unexpected inbound message with observation disabled: %#v", inbound)
	default:
	}
}

func TestHandleMessage_ObserveRespectsChannelAllowlist(t *testing.T) {
	ch, messageBus := newObserveTestDiscordChannel(t, config.GroupTriggerConfig{
		MentionOnly:                     true,
		ObserveUnmentionedGroupMessages: true,
	})
	ch.config = &config.DiscordSettings{ChannelIDs: config.FlexibleStringSlice{"other-channel"}}

	ch.handleMessage(ch.session, &discordgo.MessageCreate{Message: &discordgo.Message{
		ID:        "msg-6",
		GuildID:   "guild-1",
		ChannelID: "channel-1",
		Author:    &discordgo.User{ID: "user-1", Username: "alice"},
		Content:   "hello everyone",
	}})

	select {
	case inbound := <-messageBus.InboundChan():
		t.Fatalf("disallowed channel must not be observed: %#v", inbound)
	default:
	}
}

func TestHandleMessage_MentionedMessageIsNotObserved(t *testing.T) {
	ch, messageBus := newObserveTestDiscordChannel(t, config.GroupTriggerConfig{
		MentionOnly:                     true,
		ObserveUnmentionedGroupMessages: true,
	})

	ch.handleMessage(ch.session, &discordgo.MessageCreate{Message: &discordgo.Message{
		ID:        "msg-5",
		GuildID:   "guild-1",
		ChannelID: "channel-1",
		Author:    &discordgo.User{ID: "user-1", Username: "alice"},
		Content:   "<@bot-1> hello",
		Mentions:  []*discordgo.User{{ID: "bot-1"}},
	}})

	select {
	case inbound := <-messageBus.InboundChan():
		require.False(t, inbound.Context.Observe, "addressed messages must run a turn")
		require.Equal(t, "hello", inbound.Content)
	case <-time.After(time.Second):
		t.Fatal("addressed guild message was not forwarded")
	}
}
