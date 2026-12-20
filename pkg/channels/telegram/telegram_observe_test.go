package telegram

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mymmrac/telego"
	ta "github.com/mymmrac/telego/telegoapi"
	"github.com/stretchr/testify/require"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func newObserveTestChannel(
	t *testing.T,
	groupTrigger config.GroupTriggerConfig,
) (*TelegramChannel, *bus.MessageBus, *stubCaller) {
	t.Helper()

	caller := &stubCaller{
		callFn: func(_ context.Context, url string, _ *ta.RequestData) (*ta.Response, error) {
			if strings.HasSuffix(url, "/getMe") {
				return successUserResponse(t, &telego.User{ID: 1, IsBot: true, Username: "testbot"}), nil
			}
			t.Fatalf("unexpected API call for an observed group message: %s", url)
			return nil, nil
		},
	}
	ch := newTestChannel(t, caller)
	ch.ctx = context.Background()
	messageBus := bus.NewMessageBus()
	ch.BaseChannel = channels.NewBaseChannel("telegram", nil, messageBus, nil,
		channels.WithMaxMessageLength(4000),
		channels.WithGroupTrigger(groupTrigger),
	)
	ch.SetRunning(true)
	return ch, messageBus, caller
}

func TestHandleMessage_ObserveUnmentionedGroupMessage(t *testing.T) {
	ch, messageBus, caller := newObserveTestChannel(t, config.GroupTriggerConfig{
		MentionOnly:                     true,
		ObserveUnmentionedGroupMessages: true,
	})

	msg := &telego.Message{
		MessageID: 42,
		Text:      "hello everyone",
		Chat:      telego.Chat{ID: -100, Type: "supergroup"},
		From:      &telego.User{ID: 7, FirstName: "Alice", Username: "alice"},
	}
	require.NoError(t, ch.handleMessage(context.Background(), msg))

	select {
	case inbound := <-messageBus.InboundChan():
		require.True(t, inbound.Context.Observe, "observed message must carry the observe flag")
		require.Equal(t, "hello everyone", inbound.Content)
		require.Equal(t, "7", inbound.Context.SenderID)
		require.Equal(t, "Alice", inbound.Sender.DisplayName)
		require.Equal(t, "alice", inbound.Sender.Username)
	case <-time.After(time.Second):
		t.Fatal("observed group message was not forwarded")
	}
	require.Zero(t, countAPICalls(caller, "getFile"), "observed media must not be downloaded")
	require.Zero(t, countAPICalls(caller, "sendMessage"), "observed messages must not trigger chat activity")
}

func TestHandleMessage_ObserveUnmentionedGroupMediaMarker(t *testing.T) {
	ch, messageBus, caller := newObserveTestChannel(t, config.GroupTriggerConfig{
		MentionOnly:                     true,
		ObserveUnmentionedGroupMessages: true,
	})

	msg := &telego.Message{
		MessageID: 43,
		Chat:      telego.Chat{ID: -100, Type: "supergroup"},
		From:      &telego.User{ID: 7, FirstName: "Alice"},
		Photo:     []telego.PhotoSize{{FileID: "photo-file"}},
	}
	require.NoError(t, ch.handleMessage(context.Background(), msg))

	select {
	case inbound := <-messageBus.InboundChan():
		require.True(t, inbound.Context.Observe)
		require.Equal(t, "[photo]", inbound.Content)
		require.Empty(t, inbound.Media)
	case <-time.After(time.Second):
		t.Fatal("observed photo message was not forwarded")
	}
	require.Zero(t, countAPICalls(caller, "getFile"), "observed photo must not be downloaded")
}

func TestHandleMessage_ObserveSkipsCommandsAndBots(t *testing.T) {
	tests := []struct {
		name string
		msg  *telego.Message
	}{
		{
			name: "command for another bot",
			msg: &telego.Message{
				MessageID: 44,
				Text:      "/start@otherbot",
				Chat:      telego.Chat{ID: -100, Type: "supergroup"},
				From:      &telego.User{ID: 7, FirstName: "Alice"},
			},
		},
		{
			name: "message from another bot",
			msg: &telego.Message{
				MessageID: 45,
				Text:      "bot chatter",
				Chat:      telego.Chat{ID: -100, Type: "supergroup"},
				From:      &telego.User{ID: 8, IsBot: true, FirstName: "HelperBot"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ch, messageBus, _ := newObserveTestChannel(t, config.GroupTriggerConfig{
				MentionOnly:                     true,
				ObserveUnmentionedGroupMessages: true,
			})

			require.NoError(t, ch.handleMessage(context.Background(), tc.msg))

			select {
			case inbound := <-messageBus.InboundChan():
				t.Fatalf("message must not be observed: %#v", inbound)
			default:
			}
		})
	}
}

func TestHandleMessage_ObserveDisabledDropsUnmentionedMessage(t *testing.T) {
	ch, messageBus, _ := newObserveTestChannel(t, config.GroupTriggerConfig{MentionOnly: true})

	msg := &telego.Message{
		MessageID: 46,
		Text:      "hello everyone",
		Chat:      telego.Chat{ID: -100, Type: "supergroup"},
		From:      &telego.User{ID: 7, FirstName: "Alice"},
	}
	require.NoError(t, ch.handleMessage(context.Background(), msg))

	select {
	case inbound := <-messageBus.InboundChan():
		t.Fatalf("unexpected inbound message with observation disabled: %#v", inbound)
	default:
	}
}

func TestHandleMessage_MentionedMessageIsNotObserved(t *testing.T) {
	ch, messageBus, _ := newObserveTestChannel(t, config.GroupTriggerConfig{
		MentionOnly:                     true,
		ObserveUnmentionedGroupMessages: true,
	})

	msg := &telego.Message{
		MessageID: 47,
		Text:      "@testbot hello",
		Entities: []telego.MessageEntity{{
			Type:   telego.EntityTypeMention,
			Offset: 0,
			Length: len([]rune("@testbot")),
		}},
		Chat: telego.Chat{ID: -100, Type: "supergroup"},
		From: &telego.User{ID: 7, FirstName: "Alice"},
	}
	require.NoError(t, ch.handleMessage(context.Background(), msg))

	select {
	case inbound := <-messageBus.InboundChan():
		require.False(t, inbound.Context.Observe, "addressed messages must run a turn")
		require.Equal(t, "hello", inbound.Content)
	case <-time.After(time.Second):
		t.Fatal("addressed group message was not forwarded")
	}
}
