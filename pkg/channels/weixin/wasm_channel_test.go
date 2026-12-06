package weixin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/channels"
	"github.com/sipeed/picoclaw/pkg/channels/wasmstate"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/plugins/channelwasm"
)

func TestWasmWeixinPairsPrivateReplyContexts(t *testing.T) {
	channel := newWasmWeixinChannel(
		&config.Channel{AllowFrom: config.FlexibleStringSlice{"friend"}},
		&config.WeixinSettings{}, nil, channelwasm.Package{},
	)
	batch := channelwasm.Batch{
		Messages: []channelwasm.Message{
			{ID: "no-context", ChatID: "friend", SenderID: "friend", Text: "legacy"},
			{ID: "stable", ChatID: "friend", SenderID: "friend", Text: "hello"},
			{ChatID: "friend", SenderID: "friend", Text: "identical"},
			{ChatID: "friend", SenderID: "friend", Text: "identical"},
			{ID: "blocked", ChatID: "stranger", SenderID: "stranger", Text: "blocked"},
			{ID: "group", ChatID: "group", SenderID: "friend", Text: "group"},
		},
		ReplyState: []channelwasm.ReplyState{
			{ChatID: "friend", MessageID: "stable", ContextToken: "private-exact"},
			{ChatID: "friend", ContextToken: "private-first"},
			{ChatID: "friend", ContextToken: "private-second"},
		},
	}
	messages, err := channel.inboxBatch(batch, "cursor")
	if err != nil || len(messages) != 4 {
		t.Fatalf("expected four allowed direct messages, got %d (%v)", len(messages), err)
	}
	for i, want := range []string{"", "private-exact", "private-first", "private-second"} {
		if string(messages[i].ReplyContext) != want || bytes.Contains(messages[i].Payload, []byte("private")) {
			t.Fatalf("message %d had incorrect private/public fields", i)
		}
	}
	replayed, err := channel.inboxBatch(batch, "cursor")
	if err != nil || len(replayed) != len(messages) {
		t.Fatalf("replay failed: %v", err)
	}
	if messages[2].ID == messages[3].ID || messages[2].ID != replayed[2].ID || messages[3].ID != replayed[3].ID {
		t.Fatal("idless replay did not distinguish identical messages")
	}
	batch.ReplyState = batch.ReplyState[:2]
	ambiguous, err := channel.inboxBatch(batch, "cursor")
	if err != nil || len(ambiguous) != 4 {
		t.Fatalf("ambiguous batch could not be retained: %v", err)
	}
	if len(ambiguous[2].ReplyContext) != 0 || len(ambiguous[3].ReplyContext) != 0 {
		t.Fatal("ambiguous unlabelled context was assigned to an arbitrary message")
	}
}

func TestWeixinPollLeaseRejectsAccountAndCredentialDuplicates(t *testing.T) {
	t.Setenv("PICOCLAW_HOME", t.TempDir())
	settings := &config.WeixinSettings{AccountID: "one", Token: *config.NewSecureString("fixture-token")}
	release, err := acquireWeixinPoll(settings)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	for _, duplicate := range []*config.WeixinSettings{
		{AccountID: "one", Token: *config.NewSecureString("rotated-token")},
		{Token: *config.NewSecureString("fixture-token")},
	} {
		unexpected, acquireErr := acquireWeixinPoll(duplicate)
		if acquireErr == nil {
			unexpected()
			t.Fatal("a second poller acquired the same account or credential")
		}
	}
	release()
	release = nil
	replacement, err := acquireWeixinPoll(settings)
	if err != nil {
		t.Fatal(err)
	}
	replacement()
}

func TestWasmWeixinLostReceiptRemainsUnknownAfterRestart(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	store, openErr := wasmstate.Open(ctx, home, "weixin", "fixture")
	if openErr != nil {
		t.Fatal(openErr)
	}
	defer func() { _ = store.Close() }()
	cursor, cursorErr := store.Cursor(ctx)
	if cursorErr != nil {
		t.Fatal(cursorErr)
	}
	commitErr := store.CommitPoll(ctx, cursor, "next", []wasmstate.PollMessage{
		{
			InboxMessage: wasmstate.InboxMessage{ID: "first", ChatID: "friend", Payload: []byte(`{}`)},
			ReplyContext: []byte("private-first"),
		},
		{
			InboxMessage: wasmstate.InboxMessage{ID: "last", ChatID: "friend", Payload: []byte(`{}`)},
			ReplyContext: []byte("private-latest"),
		},
	})
	if commitErr != nil {
		t.Fatal(commitErr)
	}

	const base = "https://ilinkai.weixin.qq.com/"
	attempts := 0
	protocol := &wasmProtocol{
		baseURL: base, token: "fixture-account",
		client: &http.Client{Transport: wasmRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			attempts++
			var outbound SendMessageReq
			if err := json.NewDecoder(req.Body).
				Decode(&outbound); err != nil ||
				outbound.Msg.ContextToken != "private-first" {
				t.Fatal("send did not choose the exact inbound reply context")
			}
			return nil, io.ErrUnexpectedEOF
		})},
		guest: stepFunc(func(_ context.Context, req channelwasm.Request) (channelwasm.Response, error) {
			if req.Phase == channelwasm.Respond {
				return channelwasm.Response{Kind: "sent", Data: json.RawMessage(`{}`)}, nil
			}
			var input map[string]string
			if err := json.Unmarshal(req.Data, &input); err != nil {
				return channelwasm.Response{}, err
			}
			body, err := json.Marshal(SendMessageReq{Msg: WeixinMessage{
				ToUserID: input["chat_id"], ClientID: input["client_message_id"], ContextToken: input["context_token"],
				ItemList: []MessageItem{{Type: MessageItemTypeText, TextItem: &TextItem{Text: input["text"]}}},
			}})
			if err != nil {
				return channelwasm.Response{}, err
			}
			spec, err := json.Marshal(
				channelwasm.HTTP{Method: "POST", URL: base + "ilink/bot/sendmessage", BodyText: string(body)},
			)
			return channelwasm.Response{Kind: "http", Data: spec}, err
		}),
	}
	channel := newWasmWeixinChannel(&config.Channel{}, &config.WeixinSettings{}, nil, channelwasm.Package{})
	channel.run = &wasmWeixinRun{
		accountID: "fixture", ctx: ctx, protocol: protocol, store: store, sendSlot: make(chan struct{}, 1),
	}
	channel.SetRunning(true)
	msg := bus.OutboundMessage{
		ChatID: "friend", Content: "answer", DeliveryID: "stable-delivery",
		Context: bus.InboundContext{MessageID: "first"}, ReplyToMessageID: "last",
	}
	for i := 0; i < 2; i++ {
		if _, err := channel.Send(ctx, msg); !errors.Is(err, channels.ErrSendFailed) {
			t.Fatalf("delivery %d did not report an unknown receipt: %v", i, err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, openErr = wasmstate.Open(ctx, home, "weixin", "fixture")
	if openErr != nil {
		t.Fatal(openErr)
	}
	channel.run.store = store
	if _, err := channel.Send(ctx, msg); !errors.Is(err, channels.ErrSendFailed) || attempts != 1 {
		t.Fatalf("restarted sender retried an ambiguous operation: attempts=%d error=%v", attempts, err)
	}
	msg.DeliveryID = "unknown-inbound"
	msg.Context.MessageID = "unrecognized"
	if _, err := channel.Send(ctx, msg); !errors.Is(err, channels.ErrSendFailed) || attempts != 1 {
		t.Fatalf("unknown inbound ID was allowed to use another reply context: attempts=%d error=%v", attempts, err)
	}
	msg.DeliveryID = "unknown-explicit"
	msg.Context.MessageID = "first"
	msg.ReplyToMessageID = "unrecognized"
	if _, err := channel.Send(ctx, msg); !errors.Is(err, channels.ErrSendFailed) || attempts != 1 {
		t.Fatalf("unknown explicit ID was allowed to use another reply context: attempts=%d error=%v", attempts, err)
	}
}
