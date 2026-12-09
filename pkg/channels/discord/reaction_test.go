package discord

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func newReactionTestChannel(t *testing.T, handler http.HandlerFunc) (*DiscordChannel, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	origChannels := discordgo.EndpointChannels
	discordgo.EndpointChannels = server.URL + "/channels/"
	t.Cleanup(func() {
		discordgo.EndpointChannels = origChannels
	})

	session, err := discordgo.New("Bot test-token")
	if err != nil {
		t.Fatalf("discordgo.New() error: %v", err)
	}
	session.Client = server.Client()

	return &DiscordChannel{session: session}, server
}

func TestReactToMessage_AddsReactionAndUndoIsIdempotent(t *testing.T) {
	var (
		mu       sync.Mutex
		requests []string
	)

	ch, _ := newReactionTestChannel(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})

	undo, err := ch.ReactToMessage(context.Background(), "chat-1", "msg-1")
	if err != nil {
		t.Fatalf("ReactToMessage() error = %v", err)
	}
	if undo == nil {
		t.Fatal("ReactToMessage() returned nil undo")
	}

	mu.Lock()
	got := append([]string(nil), requests...)
	mu.Unlock()
	want := make([]string, 0, 2)
	want = append(want, "PUT /channels/chat-1/messages/msg-1/reactions/"+discordAckReaction+"/@me")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("requests = %v, want %v", got, want)
	}

	undo()
	undo()

	mu.Lock()
	defer mu.Unlock()
	want = append(want, "DELETE /channels/chat-1/messages/msg-1/reactions/"+discordAckReaction+"/@me")
	if !reflect.DeepEqual(requests, want) {
		t.Fatalf("requests after undo = %v, want %v", requests, want)
	}
}

func TestReactToMessage_APIErrorKeepsUndoNoop(t *testing.T) {
	var (
		mu       sync.Mutex
		requests int
	)

	ch, _ := newReactionTestChannel(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"message":"Bad Request","code":0}`)
	})

	undo, err := ch.ReactToMessage(context.Background(), "chat-1", "msg-1")
	if err == nil {
		t.Fatal("ReactToMessage() expected error")
	}
	if undo == nil {
		t.Fatal("ReactToMessage() returned nil undo")
	}

	undo()

	mu.Lock()
	defer mu.Unlock()
	if requests != 1 {
		t.Fatalf("requests = %d, want 1 (failed setup must not issue undo)", requests)
	}
}

func TestReactToMessage_InvalidTargets(t *testing.T) {
	ch, _ := newReactionTestChannel(t, func(_ http.ResponseWriter, _ *http.Request) {
		t.Fatal("unexpected request")
	})

	if _, err := ch.ReactToMessage(context.Background(), "", "msg-1"); err == nil {
		t.Fatal("ReactToMessage() expected error for empty chat ID")
	}
	if _, err := ch.ReactToMessage(context.Background(), "chat-1", ""); err == nil {
		t.Fatal("ReactToMessage() expected error for empty message ID")
	}

	withoutSession := &DiscordChannel{}
	if _, err := withoutSession.ReactToMessage(context.Background(), "chat-1", "msg-1"); err == nil {
		t.Fatal("ReactToMessage() expected error without a session")
	}
}
