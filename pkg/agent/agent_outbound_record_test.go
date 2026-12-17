package agent

import (
	"context"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

// seedChatSession stores a user message in the session an inbound message from
// channel:chatID of the given chat type maps to, and returns that session.
func seedChatSession(t *testing.T, al *AgentLoop, channel, chatID, chatType string) (*AgentInstance, string) {
	t.Helper()
	msg := bus.InboundMessage{Context: bus.InboundContext{
		Channel: channel, ChatID: chatID, ChatType: chatType, SenderID: chatID,
	}}
	route, agent, err := al.resolveMessageRoute(msg)
	if err != nil {
		t.Fatalf("resolveMessageRoute() error = %v", err)
	}
	alloc := al.allocateRouteSession(route, msg)
	ensureSessionMetadata(agent.Sessions, alloc.SessionKey, &alloc.Scope, nil)
	if err := agent.Sessions.AddMessage(context.Background(), alloc.SessionKey, "user", "hi"); err != nil {
		t.Fatalf("AddMessage() error = %v", err)
	}
	return agent, alloc.SessionKey
}

func newRecordTestLoop(t *testing.T) (*AgentLoop, *bus.MessageBus) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()
	msgBus := bus.NewMessageBus()
	return NewAgentLoop(cfg, msgBus, &mockProvider{}), msgBus
}

func historyLen(t *testing.T, agent *AgentInstance, key string) int {
	t.Helper()
	history, err := agent.Sessions.GetHistory(context.Background(), key)
	if err != nil {
		t.Fatalf("GetHistory() error = %v", err)
	}
	return len(history)
}

func TestRecordDelivered_AppendsToDestinationConversation(t *testing.T) {
	for _, tt := range []struct{ name, chatID, chatType string }{
		{"direct", "123", "direct"},
		{"group is probed after direct", "-100123", "group"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			al, _ := newRecordTestLoop(t)
			agent, key := seedChatSession(t, al, "telegram", tt.chatID, tt.chatType)

			al.RecordDelivered(context.Background(), "agent:cron-job-1", "telegram", tt.chatID, " time for bed ")

			history, _ := agent.Sessions.GetHistory(context.Background(), key)
			if len(history) != 2 {
				t.Fatalf("history length = %d, want 2", len(history))
			}
			if got := history[1]; got.Role != "assistant" || got.Content != "time for bed" {
				t.Fatalf("recorded message = %+v, want assistant %q", got, "time for bed")
			}
		})
	}
}

func TestRecordDelivered_SkipsProducersOwnConversation(t *testing.T) {
	al, _ := newRecordTestLoop(t)
	agent, key := seedChatSession(t, al, "telegram", "123", "direct")

	al.RecordDelivered(context.Background(), key, "telegram", "123", "already in the turn")

	if n := historyLen(t, agent, key); n != 1 {
		t.Fatalf("history length = %d, want 1", n)
	}
}

func TestRecordDelivered_SkipsChatWithoutConversation(t *testing.T) {
	al, _ := newRecordTestLoop(t)
	agent, key := seedChatSession(t, al, "telegram", "123", "direct")

	al.RecordDelivered(context.Background(), "agent:cron-job-1", "telegram", "999", "hello")
	al.RecordDelivered(context.Background(), "agent:cron-job-1", "cli", "direct", "hello")

	if n := historyLen(t, agent, key); n != 1 {
		t.Fatalf("history length = %d, want 1", n)
	}
	if scopes := al.GetRegistry().GetDefaultAgent().Sessions.ListSessions(); len(scopes) != 1 {
		t.Fatalf("sessions = %v, want only the seeded one", scopes)
	}
}

func TestRecordDelivered_SkipsConversationWithRunningTurn(t *testing.T) {
	al, _ := newRecordTestLoop(t)
	agent, key := seedChatSession(t, al, "telegram", "123", "direct")
	al.activeTurnStates.Store(key, &turnState{})

	al.RecordDelivered(context.Background(), "agent:cron-job-1", "telegram", "123", "mid-turn")

	if n := historyLen(t, agent, key); n != 1 {
		t.Fatalf("history length = %d, want 1", n)
	}
}

func TestPublishResponseIfNeeded_RecordsInDestinationConversation(t *testing.T) {
	al, msgBus := newRecordTestLoop(t)
	agent, key := seedChatSession(t, al, "telegram", "123", "direct")

	al.PublishResponseIfNeeded(context.Background(), "telegram", "123", "agent:cron-job-1", "cron reply")

	select {
	case <-msgBus.OutboundChan():
	case <-time.After(time.Second):
		t.Fatal("expected outbound")
	}
	if n := historyLen(t, agent, key); n != 2 {
		t.Fatalf("history length = %d, want 2", n)
	}
}
