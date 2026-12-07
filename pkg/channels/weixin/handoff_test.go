package weixin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/channels/wasmstate"
	"github.com/sipeed/picoclaw/pkg/config"
)

func TestWeixinHandoffUsesLatestModeAcrossRestarts(t *testing.T) {
	t.Setenv("PICOCLAW_HOME", t.TempDir())
	settings := &config.WeixinSettings{AccountID: "fixture-handoff", Token: *config.NewSecureString("fixture-bot")}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	delivery := newWeixinDeliveryState(settings)
	b := bus.NewMessageBus()
	defer b.Close()

	native, requested := fixtureNativePoller(t, settings, b, "native-1", "first-native-text", "native-first-token")
	if err := native.Start(ctx); err != nil {
		t.Fatal(err)
	}
	expectWeixinPollCursor(t, ctx, requested, "")
	expectWeixinInboundText(t, ctx, b, "first-native-text")
	expectWeixinPollCursor(t, ctx, requested, "native-1")
	if err := native.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	store, probeErr := wasmstate.OpenExisting(ctx, delivery.home, config.ChannelWeixin, delivery.account)
	if !errors.Is(probeErr, os.ErrNotExist) {
		if store != nil {
			_ = store.Close()
		}
		t.Fatal("native-only polling unexpectedly created a SQLite database")
	}

	store, openErr := delivery.openWasm(ctx)
	if openErr != nil {
		t.Fatal(openErr)
	}
	expectWeixinStoredState(t, ctx, store, "native-1", "native-first-token")
	cursor, cursorErr := store.Cursor(ctx)
	if cursorErr != nil {
		t.Fatal(cursorErr)
	}
	commitErr := store.CommitPoll(ctx, cursor, "wasm-2", []wasmstate.PollMessage{{
		InboxMessage: wasmstate.InboxMessage{
			ID: "wasm-event", ChatID: "friend",
			Payload: []byte(`{"sender_id":"friend","text":"pending-wasm-text"}`),
		},
		ReplyContext: []byte("wasm-latest-token"),
	}})
	if commitErr != nil {
		t.Fatal(commitErr)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Switch back from a process which stopped with an undelivered Wasm
	// event. Native drains this inbox before making another vendor request.
	native, requested = fixtureNativePoller(t, settings, b, "native-3", "second-native-text", "native-latest-token")
	if err := native.Start(ctx); err != nil {
		t.Fatal(err)
	}
	expectWeixinInboundText(t, ctx, b, "pending-wasm-text")
	expectWeixinPollCursor(t, ctx, requested, "wasm-2")
	expectWeixinInboundText(t, ctx, b, "second-native-text")
	expectWeixinPollCursor(t, ctx, requested, "native-3")
	if err := native.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	store, openErr = delivery.openWasm(ctx)
	if openErr != nil {
		t.Fatal(openErr)
	}
	defer store.Close()
	expectWeixinStoredState(t, ctx, store, "native-3", "native-latest-token")
	reply, err := store.ReplyContext(ctx, "friend", "wasm-event")
	if err != nil || string(reply) != "wasm-latest-token" {
		t.Fatal("switching lost the preceding Wasm message's exact reply")
	}
	pending, err := store.Pending(ctx, 10)
	if err != nil || len(pending) != 0 {
		t.Fatal("the handed-off Wasm inbox was not acknowledged")
	}
}

func TestWeixinHandoffRejectsDuplicateAndWaitsForCanceledPoll(t *testing.T) {
	t.Setenv("PICOCLAW_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	settings := &config.WeixinSettings{AccountID: "fixture-cancel", Token: *config.NewSecureString("fixture-bot")}
	ch, createErr := NewWeixinChannel(&config.Channel{}, settings, bus.NewMessageBus())
	if createErr != nil {
		t.Fatal(createErr)
	}
	requested, unblock := make(chan struct{}), make(chan struct{})
	var once sync.Once
	releaseResponse := func() { once.Do(func() { close(unblock) }) }
	defer releaseResponse()
	ch.api.HttpClient.Transport = wasmRoundTripFunc(func(*http.Request) (*http.Response, error) {
		close(requested)
		// Model a late provider response from a transport which has not yet
		// returned after request cancellation.
		<-unblock
		return fixtureWeixinResponse("must-not-commit", "", "")
	})
	if err := ch.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-requested:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := ch.Start(ctx); err == nil {
		t.Fatal("duplicate Start on an active channel succeeded")
	}
	expired, expire := context.WithCancel(ctx)
	expire()
	if err := ch.Stop(expired); !errors.Is(err, context.Canceled) {
		t.Fatalf("Stop completed before the old poller exited: %v", err)
	}
	duplicate, createErr := NewWeixinChannel(&config.Channel{}, settings, bus.NewMessageBus())
	if createErr != nil {
		t.Fatal(createErr)
	}
	if err := duplicate.Start(ctx); err == nil {
		t.Fatal("a replacement started while the old poller was stopping")
	}
	releaseResponse()
	if err := ch.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	delivery := newWeixinDeliveryState(settings)
	if store, err := delivery.openWasm(expired); err == nil {
		store.Close()
		t.Fatal("a canceled handoff accepted ownership")
	}
	store, openErr := delivery.openWasm(ctx)
	if openErr != nil {
		t.Fatal(openErr)
	}
	expectWeixinStoredState(t, ctx, store, "", "")
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	// A deleted active store must not be replaced by a fresh store or the
	// retired pre-Wasm native checkpoint.
	paths, globErr := filepath.Glob(filepath.Join(delivery.home, "plugin-data", ".channel-state", "*.sqlite3"))
	if globErr != nil || len(paths) != 1 {
		t.Fatal("expected a single synthetic account database")
	}
	if err := os.Rename(paths[0], paths[0]+".fixture-unavailable"); err != nil {
		t.Fatal(err)
	}
	if err := duplicate.Start(ctx); err == nil {
		t.Fatal("native startup accepted a missing active Wasm database")
	}
	if store, err := delivery.openWasm(ctx); err == nil {
		store.Close()
		t.Fatal("Wasm startup silently recreated its active database")
	}
}

func TestWeixinHandoffRetriesIncompleteNativeImport(t *testing.T) {
	t.Setenv("PICOCLAW_HOME", t.TempDir())
	settings := &config.WeixinSettings{AccountID: "fixture-interrupted", Token: *config.NewSecureString("fixture-bot")}
	delivery := newWeixinDeliveryState(settings)
	checkpoint := weixinCheckpoint{
		Mode:     weixinNativeMode,
		Cursor:   "native-authoritative",
		Contexts: map[string]string{"friend": "native-authoritative-reply"},
	}
	if err := delivery.save(checkpoint); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	interrupted, openErr := wasmstate.Open(ctx, delivery.home, config.ChannelWeixin, delivery.account)
	if openErr != nil {
		t.Fatal(openErr)
	}
	// The earlier import reached SQLite, but the process stopped before it
	// changed the owner. Native was able to start and advance in the meantime.
	if err := interrupted.ResumeNative(
		ctx,
		"earlier-native",
		map[string]string{"friend": "earlier-reply"},
	); err != nil {
		t.Fatal(err)
	}
	if err := interrupted.Close(); err != nil {
		t.Fatal(err)
	}
	store, openErr := delivery.openWasm(ctx)
	if openErr != nil {
		t.Fatal(openErr)
	}
	defer store.Close()
	expectWeixinStoredState(t, ctx, store, "native-authoritative", "native-authoritative-reply")
}

func fixtureNativePoller(
	t *testing.T, settings *config.WeixinSettings, b *bus.MessageBus, next, message, reply string,
) (*WeixinChannel, <-chan string) {
	t.Helper()
	bc := &config.Channel{}
	bc.SetName("weixin")
	ch, err := NewWeixinChannel(bc, settings, b)
	if err != nil {
		t.Fatal(err)
	}
	requests := make(chan string, 2)
	started := false
	ch.api.HttpClient.Transport = wasmRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		var poll GetUpdatesReq
		if err := json.NewDecoder(r.Body).Decode(&poll); err != nil {
			return nil, err
		}
		requests <- poll.GetUpdatesBuf
		if started {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		started = true
		return fixtureWeixinResponse(next, message, reply)
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := ch.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
	return ch, requests
}

func fixtureWeixinResponse(next, message, reply string) (*http.Response, error) {
	response := GetUpdatesResp{GetUpdatesBuf: next}
	if message != "" {
		response.Msgs = []WeixinMessage{{
			FromUserID: "friend", ClientID: next, ContextToken: reply,
			ItemList: []MessageItem{{Type: MessageItemTypeText, TextItem: &TextItem{Text: message}}},
		}}
	}
	data, err := json.Marshal(response)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data))}, nil
}

func expectWeixinPollCursor(t *testing.T, ctx context.Context, requested <-chan string, expected string) {
	t.Helper()
	select {
	case actual := <-requested:
		if actual != expected {
			t.Fatalf("provider poll requested %q, want %q", actual, expected)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func expectWeixinInboundText(t *testing.T, ctx context.Context, b *bus.MessageBus, expected string) {
	t.Helper()
	select {
	case actual := <-b.InboundChan():
		if actual.Content != expected || len(actual.Context.ReplyHandles) > 0 ||
			actual.Context.Raw["context_token"] != "" {
			t.Fatalf("missing or private inbound message for fixture text %q", expected)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func expectWeixinStoredState(
	t *testing.T,
	ctx context.Context,
	store *wasmstate.Store,
	expectedCursor, expectedReply string,
) {
	t.Helper()
	cursor, err := store.Cursor(ctx)
	if err != nil || cursor.Value != expectedCursor {
		t.Fatalf("stored cursor = %q, want %q, error %v", cursor.Value, expectedCursor, err)
	}
	reply, err := store.ReplyContext(ctx, "friend", "")
	if err != nil || string(reply) != expectedReply {
		t.Fatal("stored reply context did not match the latest mode")
	}
}
