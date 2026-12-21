package discord

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestResolveDiscordConversationID(t *testing.T) {
	root := &discordgo.Message{ID: "root", ChannelID: "chat-1"}
	parent := &discordgo.Message{
		ID:                "parent",
		ChannelID:         "chat-1",
		MessageReference:  &discordgo.MessageReference{MessageID: "root", ChannelID: "chat-1"},
		ReferencedMessage: root,
	}

	tests := []struct {
		name      string
		message   *discordgo.Message
		fetch     discordMessageFetcher
		want      string
		wantFetch int
	}{
		{
			name: "top level message starts a conversation",
			message: &discordgo.Message{
				ID: "message-1", ChannelID: "chat-1",
			},
			want: "message-1",
		},
		{
			name: "embedded reply chain resolves to root",
			message: &discordgo.Message{
				ID:                "message-2",
				ChannelID:         "chat-1",
				MessageReference:  &discordgo.MessageReference{MessageID: "parent", ChannelID: "chat-1"},
				ReferencedMessage: parent,
			},
			want: "root",
		},
		{
			name: "missing referenced message is fetched",
			message: &discordgo.Message{
				ID:               "message-3",
				ChannelID:        "chat-1",
				MessageReference: &discordgo.MessageReference{MessageID: "parent", ChannelID: "chat-1"},
			},
			fetch: func(_ context.Context, channelID, messageID string) (*discordgo.Message, error) {
				if channelID != "chat-1" || messageID != "parent" {
					t.Fatalf("fetch(%q, %q), want chat-1, parent", channelID, messageID)
				}
				return parent, nil
			},
			want:      "root",
			wantFetch: 1,
		},
		{
			name: "fetch failure falls back to immediate parent",
			message: &discordgo.Message{
				ID:               "message-4",
				ChannelID:        "chat-1",
				MessageReference: &discordgo.MessageReference{MessageID: "missing", ChannelID: "chat-1"},
			},
			fetch: func(context.Context, string, string) (*discordgo.Message, error) {
				return nil, errors.New("not found")
			},
			want:      "missing",
			wantFetch: 1,
		},
		{
			name: "cross channel reference starts a new conversation",
			message: &discordgo.Message{
				ID:               "message-5",
				ChannelID:        "chat-1",
				MessageReference: &discordgo.MessageReference{MessageID: "other", ChannelID: "chat-2"},
			},
			want: "message-5",
		},
		{
			name: "referenced message in another channel starts a new conversation",
			message: &discordgo.Message{
				ID:               "message-6",
				ChannelID:        "chat-1",
				MessageReference: &discordgo.MessageReference{MessageID: "other", ChannelID: "chat-1"},
				ReferencedMessage: &discordgo.Message{
					ID: "other", ChannelID: "chat-2",
				},
			},
			want: "message-6",
		},
		{
			name: "reply cycle does not loop",
			message: &discordgo.Message{
				ID:               "message-7",
				ChannelID:        "chat-1",
				MessageReference: &discordgo.MessageReference{MessageID: "parent-7", ChannelID: "chat-1"},
				ReferencedMessage: &discordgo.Message{
					ID:               "parent-7",
					ChannelID:        "chat-1",
					MessageReference: &discordgo.MessageReference{MessageID: "message-7", ChannelID: "chat-1"},
					ReferencedMessage: &discordgo.Message{
						ID: "message-7", ChannelID: "chat-1",
					},
				},
			},
			want: "message-7",
		},
		{
			name:    "nil message has no conversation",
			message: nil,
			want:    "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fetchCalls := 0
			fetch := tt.fetch
			if fetch != nil {
				fetch = func(ctx context.Context, channelID, messageID string) (*discordgo.Message, error) {
					fetchCalls++
					return tt.fetch(ctx, channelID, messageID)
				}
			}
			if got := resolveDiscordConversationID(context.Background(), tt.message, fetch); got != tt.want {
				t.Fatalf("conversation ID = %q, want %q", got, tt.want)
			}
			if fetchCalls != tt.wantFetch {
				t.Fatalf("fetch calls = %d, want %d", fetchCalls, tt.wantFetch)
			}
		})
	}
}

func TestHandleMessage_ConversationID(t *testing.T) {
	tests := []struct {
		name    string
		message *discordgo.Message
		want    string
	}{
		{
			name: "top level tag",
			message: &discordgo.Message{
				ID: "tag-1", ChannelID: "chat-1", Author: &discordgo.User{ID: "user-1"}, Content: "hello",
			},
			want: "tag-1",
		},
		{
			name: "reply continues root conversation",
			message: &discordgo.Message{
				ID:               "reply-1",
				ChannelID:        "chat-1",
				Author:           &discordgo.User{ID: "user-1"},
				Content:          "follow up",
				MessageReference: &discordgo.MessageReference{MessageID: "tag-1", ChannelID: "chat-1"},
				ReferencedMessage: &discordgo.Message{
					ID: "tag-1", ChannelID: "chat-1", Author: &discordgo.User{ID: "user-1"},
				},
			},
			want: "tag-1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			messageBus := bus.NewMessageBus()
			session, err := discordgo.New("Bot test-token")
			if err != nil {
				t.Fatalf("discordgo.New() error = %v", err)
			}
			session.State.User = &discordgo.User{ID: "bot-1"}
			ch := &DiscordChannel{
				BaseChannel: channels.NewBaseChannel("discord", nil, messageBus, []string{"*"}),
				session:     session,
				config:      &config.DiscordSettings{},
				ctx:         context.Background(),
			}

			ch.handleMessage(session, &discordgo.MessageCreate{Message: tt.message})

			select {
			case inbound := <-messageBus.InboundChan():
				if inbound.Context.ConversationID != tt.want {
					t.Fatalf("ConversationID = %q, want %q", inbound.Context.ConversationID, tt.want)
				}
				if inbound.Context.Raw["conversation_id"] != tt.want {
					t.Fatalf("raw conversation_id = %q, want %q", inbound.Context.Raw["conversation_id"], tt.want)
				}
			case <-time.After(time.Second):
				t.Fatal("timeout waiting for inbound message")
			}
		})
	}
}
