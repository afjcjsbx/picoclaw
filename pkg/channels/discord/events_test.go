package discord

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func newEventTestChannel(
	t *testing.T,
	cfg *config.DiscordSettings,
) (*DiscordChannel, *bus.MessageBus, *discordgo.Session) {
	t.Helper()

	messageBus := bus.NewMessageBus()
	session, err := discordgo.New("Bot test-token")
	if err != nil {
		t.Fatalf("discordgo.New() error = %v", err)
	}
	session.State.User = &discordgo.User{ID: "bot-1"}

	ch := &DiscordChannel{
		BaseChannel: channels.NewBaseChannel("discord", nil, messageBus, []string{"*"}),
		session:     session,
		config:      cfg,
		bus:         messageBus,
		botUserID:   "bot-1",
		ctx:         context.Background(),
	}
	return ch, messageBus, session
}

func receiveEvent(t *testing.T, messageBus *bus.MessageBus) bus.InboundMessage {
	t.Helper()
	select {
	case msg := <-messageBus.InboundChan():
		return msg
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for Discord event")
		return bus.InboundMessage{}
	}
}

func assertNoEvent(t *testing.T, messageBus *bus.MessageBus) {
	t.Helper()
	select {
	case msg := <-messageBus.InboundChan():
		t.Fatalf("unexpected Discord event: %#v", msg)
	default:
	}
}

func TestHandleGuildMemberAdd_ForwardsEvent(t *testing.T) {
	messageJoin := true
	ch, messageBus, session := newEventTestChannel(t, &config.DiscordSettings{
		Events: config.DiscordEventSettings{MemberJoin: messageJoin, MemberChannelID: "welcome-1"},
	})
	if err := session.State.GuildAdd(&discordgo.Guild{
		ID:              "guild-1",
		Name:            "Test Guild",
		MemberCount:     42,
		SystemChannelID: "system-1",
	}); err != nil {
		t.Fatalf("GuildAdd() error = %v", err)
	}

	ch.handleGuildMemberAdd(session, &discordgo.GuildMemberAdd{Member: &discordgo.Member{
		GuildID: "guild-1",
		Nick:    "Alice",
		User:    &discordgo.User{ID: "user-1", Username: "alice"},
	}})

	msg := receiveEvent(t, messageBus)
	if msg.Context.Channel != "system" {
		t.Fatalf("event channel = %q, want system", msg.Context.Channel)
	}
	if msg.Context.ChatID != "discord:welcome-1" {
		t.Fatalf("event chat ID = %q, want discord:welcome-1", msg.Context.ChatID)
	}
	if msg.Context.SenderID != discordEventMemberJoined {
		t.Fatalf("event sender = %q, want %q", msg.Context.SenderID, discordEventMemberJoined)
	}
	for _, want := range []string{"@alice", `"Alice"`, "ID user-1", `"Test Guild"`, "ID guild-1", "member count 42"} {
		if !strings.Contains(msg.Content, want) {
			t.Fatalf("event content %q does not contain %q", msg.Content, want)
		}
	}
}

func TestHandleGuildMemberAdd_UsesGuildSystemChannel(t *testing.T) {
	ch, messageBus, session := newEventTestChannel(t, &config.DiscordSettings{
		ChannelIDs: config.FlexibleStringSlice{"system-1"},
		Events:     config.DiscordEventSettings{MemberJoin: true},
	})
	if err := session.State.GuildAdd(&discordgo.Guild{
		ID:              "guild-1",
		Name:            "Test Guild",
		MemberCount:     2,
		SystemChannelID: "system-1",
	}); err != nil {
		t.Fatalf("GuildAdd() error = %v", err)
	}

	ch.handleGuildMemberAdd(session, &discordgo.GuildMemberAdd{Member: &discordgo.Member{
		GuildID: "guild-1",
		User:    &discordgo.User{ID: "user-1", Username: "alice"},
	}})

	msg := receiveEvent(t, messageBus)
	if msg.Context.ChatID != "discord:system-1" {
		t.Fatalf("event chat ID = %q, want discord:system-1", msg.Context.ChatID)
	}
}

func TestHandleGuildMemberAdd_SkipsDisallowedSystemChannel(t *testing.T) {
	ch, messageBus, session := newEventTestChannel(t, &config.DiscordSettings{
		ChannelIDs: config.FlexibleStringSlice{"other-1"},
		Events:     config.DiscordEventSettings{MemberJoin: true},
	})
	if err := session.State.GuildAdd(&discordgo.Guild{
		ID:              "guild-1",
		SystemChannelID: "system-1",
	}); err != nil {
		t.Fatalf("GuildAdd() error = %v", err)
	}

	ch.handleGuildMemberAdd(session, &discordgo.GuildMemberAdd{Member: &discordgo.Member{
		GuildID: "guild-1",
		User:    &discordgo.User{ID: "user-1", Username: "alice"},
	}})

	assertNoEvent(t, messageBus)
}

func TestHandleGuildMemberEvents_SkipsDisabledBotsAndSelf(t *testing.T) {
	tests := []struct {
		name string
		join bool
		cfg  config.DiscordEventSettings
		user *discordgo.User
	}{
		{
			name: "join disabled",
			cfg:  config.DiscordEventSettings{},
			user: &discordgo.User{ID: "user-1", Username: "alice"},
		},
		{
			name: "bot member",
			join: true,
			cfg:  config.DiscordEventSettings{MemberJoin: true, MemberChannelID: "welcome-1"},
			user: &discordgo.User{ID: "user-1", Username: "alice", Bot: true},
		},
		{
			name: "self member",
			join: true,
			cfg:  config.DiscordEventSettings{MemberJoin: true, MemberChannelID: "welcome-1"},
			user: &discordgo.User{ID: "bot-1", Username: "picoclaw"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ch, messageBus, session := newEventTestChannel(
				t,
				&config.DiscordSettings{Events: tt.cfg},
			)
			member := &discordgo.GuildMemberAdd{Member: &discordgo.Member{
				GuildID: "guild-1",
				User:    tt.user,
			}}
			if tt.join {
				ch.handleGuildMemberAdd(session, member)
			} else {
				ch.handleGuildMemberRemove(session, &discordgo.GuildMemberRemove{Member: member.Member})
			}
			assertNoEvent(t, messageBus)
		})
	}
}

func TestHandleGuildMemberRemove_ForwardsEvent(t *testing.T) {
	ch, messageBus, session := newEventTestChannel(t, &config.DiscordSettings{
		Events: config.DiscordEventSettings{MemberLeave: true, MemberChannelID: "welcome-1"},
	})
	if err := session.State.GuildAdd(&discordgo.Guild{
		ID:          "guild-1",
		Name:        "Test Guild",
		MemberCount: 41,
	}); err != nil {
		t.Fatalf("GuildAdd() error = %v", err)
	}

	ch.handleGuildMemberRemove(session, &discordgo.GuildMemberRemove{Member: &discordgo.Member{
		GuildID: "guild-1",
		User:    &discordgo.User{ID: "user-1", Username: "alice"},
	}})

	msg := receiveEvent(t, messageBus)
	if msg.Context.SenderID != discordEventMemberLeft {
		t.Fatalf("event sender = %q, want %q", msg.Context.SenderID, discordEventMemberLeft)
	}
	for _, want := range []string{"member left", "@alice", "member count 41"} {
		if !strings.Contains(msg.Content, want) {
			t.Fatalf("event content %q does not contain %q", msg.Content, want)
		}
	}
}

func TestHandleMessageUpdate_ForwardsEditedContent(t *testing.T) {
	ch, messageBus, session := newEventTestChannel(t, &config.DiscordSettings{
		Events: config.DiscordEventSettings{MessageUpdate: true},
	})
	if err := session.State.GuildAdd(&discordgo.Guild{ID: "guild-1"}); err != nil {
		t.Fatalf("GuildAdd() error = %v", err)
	}
	if err := session.State.ChannelAdd(&discordgo.Channel{
		ID: "chat-1", GuildID: "guild-1", Name: "general",
	}); err != nil {
		t.Fatalf("ChannelAdd() error = %v", err)
	}

	updated := &discordgo.Message{
		ID:        "msg-1",
		ChannelID: "chat-1",
		GuildID:   "guild-1",
		Author:    &discordgo.User{ID: "user-1", Username: "alice"},
		Content:   "new text",
	}
	ch.handleMessageUpdate(session, &discordgo.MessageUpdate{
		Message:      updated,
		BeforeUpdate: &discordgo.Message{Content: "old text"},
	})

	msg := receiveEvent(t, messageBus)
	if msg.Context.ChatID != "discord:chat-1" {
		t.Fatalf("event chat ID = %q, want discord:chat-1", msg.Context.ChatID)
	}
	if msg.Context.SenderID != discordEventMessageUpdated {
		t.Fatalf("event sender = %q, want %q", msg.Context.SenderID, discordEventMessageUpdated)
	}
	for _, want := range []string{"#general", "@alice", "msg-1", "Previous content:\nold text", "New content:\nnew text"} {
		if !strings.Contains(msg.Content, want) {
			t.Fatalf("event content %q does not contain %q", msg.Content, want)
		}
	}
}

func TestHandleMessageUpdate_SkipsNoise(t *testing.T) {
	tests := []struct {
		name   string
		cfg    config.DiscordEventSettings
		msg    *discordgo.Message
		before *discordgo.Message
	}{
		{
			name: "disabled",
			cfg:  config.DiscordEventSettings{},
			msg: &discordgo.Message{
				ID:        "msg-1",
				ChannelID: "chat-1",
				GuildID:   "guild-1",
				Content:   "new",
				Author:    &discordgo.User{ID: "user-1"},
			},
			before: &discordgo.Message{Content: "old"},
		},
		{
			name: "unchanged content",
			cfg:  config.DiscordEventSettings{MessageUpdate: true},
			msg: &discordgo.Message{
				ID:        "msg-1",
				ChannelID: "chat-1",
				GuildID:   "guild-1",
				Content:   "same",
				Author:    &discordgo.User{ID: "user-1"},
			},
			before: &discordgo.Message{Content: "same"},
		},
		{
			name: "no cached previous revision",
			cfg:  config.DiscordEventSettings{MessageUpdate: true},
			msg: &discordgo.Message{
				ID:        "msg-1",
				ChannelID: "chat-1",
				GuildID:   "guild-1",
				Content:   "new",
				Author:    &discordgo.User{ID: "user-1"},
			},
		},
		{
			name: "embed-only update with omitted content",
			cfg:  config.DiscordEventSettings{MessageUpdate: true},
			msg: &discordgo.Message{
				ID:        "msg-1",
				ChannelID: "chat-1",
				GuildID:   "guild-1",
				Author:    &discordgo.User{ID: "user-1"},
			},
			before: &discordgo.Message{Content: "old"},
		},
		{
			name: "bot author",
			cfg:  config.DiscordEventSettings{MessageUpdate: true},
			msg: &discordgo.Message{
				ID:        "msg-1",
				ChannelID: "chat-1",
				GuildID:   "guild-1",
				Content:   "new",
				Author:    &discordgo.User{ID: "user-1", Bot: true},
			},
			before: &discordgo.Message{Content: "old"},
		},
		{
			name: "self author",
			cfg:  config.DiscordEventSettings{MessageUpdate: true},
			msg: &discordgo.Message{
				ID:        "msg-1",
				ChannelID: "chat-1",
				GuildID:   "guild-1",
				Content:   "new",
				Author:    &discordgo.User{ID: "bot-1"},
			},
			before: &discordgo.Message{Content: "old"},
		},
		{
			name: "channel not allowed",
			cfg:  config.DiscordEventSettings{MessageUpdate: true},
			msg: &discordgo.Message{
				ID:        "msg-1",
				ChannelID: "chat-1",
				GuildID:   "guild-1",
				Content:   "new",
				Author:    &discordgo.User{ID: "user-1"},
			},
			before: &discordgo.Message{Content: "old"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := &config.DiscordSettings{Events: tt.cfg}
			if tt.name == "channel not allowed" {
				settings.ChannelIDs = config.FlexibleStringSlice{"other-1"}
			}
			ch, messageBus, session := newEventTestChannel(t, settings)
			ch.handleMessageUpdate(session, &discordgo.MessageUpdate{
				Message:      tt.msg,
				BeforeUpdate: tt.before,
			})
			assertNoEvent(t, messageBus)
		})
	}
}

func TestHandleMessageDelete_ForwardsCachedContent(t *testing.T) {
	ch, messageBus, session := newEventTestChannel(t, &config.DiscordSettings{
		Events: config.DiscordEventSettings{MessageDelete: true},
	})
	if err := session.State.GuildAdd(&discordgo.Guild{ID: "guild-1"}); err != nil {
		t.Fatalf("GuildAdd() error = %v", err)
	}
	if err := session.State.ChannelAdd(&discordgo.Channel{
		ID: "chat-1", GuildID: "guild-1", Name: "general",
	}); err != nil {
		t.Fatalf("ChannelAdd() error = %v", err)
	}

	ch.handleMessageDelete(session, &discordgo.MessageDelete{
		Message: &discordgo.Message{ID: "msg-1", ChannelID: "chat-1", GuildID: "guild-1"},
		BeforeDelete: &discordgo.Message{
			ID:        "msg-1",
			ChannelID: "chat-1",
			GuildID:   "guild-1",
			Author:    &discordgo.User{ID: "user-1", Username: "alice"},
			Content:   "deleted text",
		},
	})

	msg := receiveEvent(t, messageBus)
	if msg.Context.ChatID != "discord:chat-1" {
		t.Fatalf("event chat ID = %q, want discord:chat-1", msg.Context.ChatID)
	}
	if msg.Context.SenderID != discordEventMessageDeleted {
		t.Fatalf("event sender = %q, want %q", msg.Context.SenderID, discordEventMessageDeleted)
	}
	for _, want := range []string{"message deleted", "#general", "@alice", "deleted text"} {
		if !strings.Contains(msg.Content, want) {
			t.Fatalf("event content %q does not contain %q", msg.Content, want)
		}
	}
}

func TestHandleMessageDelete_SkipsWithoutCachedContent(t *testing.T) {
	ch, messageBus, session := newEventTestChannel(t, &config.DiscordSettings{
		Events: config.DiscordEventSettings{MessageDelete: true},
	})

	ch.handleMessageDelete(session, &discordgo.MessageDelete{
		Message: &discordgo.Message{ID: "msg-1", ChannelID: "chat-1", GuildID: "guild-1"},
	})

	assertNoEvent(t, messageBus)
}

func TestHandleMessageUpdate_DMHonorsAllowDM(t *testing.T) {
	allowDM := false
	ch, messageBus, session := newEventTestChannel(t, &config.DiscordSettings{
		AllowDM: &allowDM,
		Events:  config.DiscordEventSettings{MessageUpdate: true},
	})

	ch.handleMessageUpdate(session, &discordgo.MessageUpdate{
		Message: &discordgo.Message{
			ID:        "msg-1",
			ChannelID: "dm-1",
			Author:    &discordgo.User{ID: "user-1", Username: "alice"},
			Content:   "new",
		},
		BeforeUpdate: &discordgo.Message{Content: "old"},
	})

	assertNoEvent(t, messageBus)
}

func TestHandleMessageUpdate_HonorsSenderAllowlist(t *testing.T) {
	messageBus := bus.NewMessageBus()
	session, err := discordgo.New("Bot test-token")
	if err != nil {
		t.Fatalf("discordgo.New() error = %v", err)
	}
	ch := &DiscordChannel{
		BaseChannel: channels.NewBaseChannel("discord", nil, messageBus, []string{"allowed-user"}),
		session:     session,
		config: &config.DiscordSettings{
			Events: config.DiscordEventSettings{MessageUpdate: true},
		},
		bus:       messageBus,
		botUserID: "bot-1",
		ctx:       context.Background(),
	}

	ch.handleMessageUpdate(session, &discordgo.MessageUpdate{
		Message: &discordgo.Message{
			ID:        "msg-1",
			ChannelID: "chat-1",
			GuildID:   "guild-1",
			Author:    &discordgo.User{ID: "user-1", Username: "alice"},
			Content:   "new",
		},
		BeforeUpdate: &discordgo.Message{Content: "old"},
	})

	assertNoEvent(t, messageBus)
}

func TestNewDiscordChannel_ConfiguresEventIntentsAndMessageCache(t *testing.T) {
	tests := []struct {
		name           string
		events         config.DiscordEventSettings
		wantMembers    bool
		wantContent    bool
		wantMessageCap int
	}{
		{
			name: "events disabled",
		},
		{
			name:        "member join",
			events:      config.DiscordEventSettings{MemberJoin: true},
			wantMembers: true,
		},
		{
			name:           "message update",
			events:         config.DiscordEventSettings{MessageUpdate: true},
			wantContent:    true,
			wantMessageCap: discordEventMessageCacheSize,
		},
		{
			name:           "all events",
			events:         config.DiscordEventSettings{MemberLeave: true, MessageDelete: true},
			wantMembers:    true,
			wantContent:    true,
			wantMessageCap: discordEventMessageCacheSize,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			messageBus := bus.NewMessageBus()
			ch, err := NewDiscordChannel(
				&config.Channel{},
				&config.DiscordSettings{
					Token:  *config.NewSecureString("test-token"),
					Events: tt.events,
				},
				messageBus,
			)
			if err != nil {
				t.Fatalf("NewDiscordChannel() error = %v", err)
			}

			gotMembers := ch.session.Identify.Intents&discordgo.IntentsGuildMembers != 0
			if gotMembers != tt.wantMembers {
				t.Fatalf("GuildMembers intent = %t, want %t", gotMembers, tt.wantMembers)
			}
			gotContent := ch.session.Identify.Intents&discordgo.IntentsMessageContent != 0
			if gotContent != tt.wantContent {
				t.Fatalf("MessageContent intent = %t, want %t", gotContent, tt.wantContent)
			}
			if ch.session.State.MaxMessageCount != tt.wantMessageCap {
				t.Fatalf(
					"MaxMessageCount = %d, want %d",
					ch.session.State.MaxMessageCount,
					tt.wantMessageCap,
				)
			}
		})
	}
}
