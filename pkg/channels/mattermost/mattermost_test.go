package mattermost

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/media"
)

func testMattermostSettings(baseURL string) *config.MattermostSettings {
	return &config.MattermostSettings{
		BaseURL:  baseURL,
		BotToken: *config.NewSecureString("test-token"),
	}
}

func newTestMattermostChannel(
	t *testing.T,
	baseURL string,
	opts ...func(*config.Channel),
) (*MattermostChannel, *bus.MessageBus) {
	t.Helper()
	bc := &config.Channel{
		Enabled:   true,
		Type:      config.ChannelMattermost,
		AllowFrom: config.FlexibleStringSlice{"*"},
	}
	for _, opt := range opts {
		opt(bc)
	}
	mb := bus.NewMessageBus()
	ch, err := NewMattermostChannel(bc, testMattermostSettings(baseURL), mb)
	require.NoError(t, err)
	ch.SetRunning(true)
	t.Cleanup(func() {
		_ = ch.Stop(context.Background())
		mb.Close()
	})
	return ch, mb
}

func setTestBotIdentity(ch *MattermostChannel, id, username string) {
	ch.botMu.Lock()
	ch.botUserID = id
	ch.botUsername = username
	ch.botMu.Unlock()
}

func makePostedEvent(t *testing.T, post map[string]any, data map[string]any) []byte {
	t.Helper()
	postJSON, err := json.Marshal(post)
	require.NoError(t, err)

	clonedData := make(map[string]any, len(data)+1)
	for key, value := range data {
		clonedData[key] = value
	}
	if _, exists := clonedData["post"]; !exists {
		clonedData["post"] = string(postJSON)
	}
	payload, err := json.Marshal(map[string]any{
		"event": "posted",
		"data":  clonedData,
	})
	require.NoError(t, err)
	return payload
}

func recvInbound(t *testing.T, mb *bus.MessageBus) bus.InboundMessage {
	t.Helper()
	select {
	case msg := <-mb.InboundChan():
		return msg
	case <-time.After(2 * time.Second):
		t.Fatal("expected inbound message")
		return bus.InboundMessage{}
	}
}

func assertNoMattermostInbound(t *testing.T, mb *bus.MessageBus) {
	t.Helper()
	select {
	case msg := <-mb.InboundChan():
		t.Fatalf("unexpected inbound message: %+v", msg)
	default:
	}
}

func TestNewMattermostChannelValidation(t *testing.T) {
	mb := bus.NewMessageBus()
	bc := &config.Channel{Enabled: true, Type: config.ChannelMattermost}

	tests := []struct {
		name      string
		baseURL   string
		token     string
		expectErr string
	}{
		{name: "missing base url", baseURL: " ", token: "tok", expectErr: "base_url is required"},
		{name: "invalid scheme", baseURL: "ftp://chat.example.com", token: "tok", expectErr: "absolute http(s)"},
		{name: "missing host", baseURL: "https://", token: "tok", expectErr: "absolute http(s)"},
		{name: "missing token", baseURL: "https://chat.example.com", token: " ", expectErr: "bot_token is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.MattermostSettings{
				BaseURL:  tt.baseURL,
				BotToken: *config.NewSecureString(tt.token),
			}
			_, err := NewMattermostChannel(bc, cfg, mb)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.expectErr)
		})
	}

	t.Run("normalizes base url and websocket path", func(t *testing.T) {
		cfg := testMattermostSettings("https://chat.example.com/team/api/v4/")
		ch, err := NewMattermostChannel(bc, cfg, mb)
		require.NoError(t, err)
		assert.Equal(t, "https://chat.example.com/team", ch.baseURL)
		assert.Equal(t, "wss://chat.example.com/team/api/v4/websocket", ch.wsURL)
		assert.Equal(t, "test-token", ch.token)
		assert.Equal(t, "Bearer test-token", ch.authValue)
		assert.Equal(t, maxMessageLength, ch.MaxMessageLength())
	})

	t.Run("http becomes ws", func(t *testing.T) {
		ch, err := NewMattermostChannel(bc, testMattermostSettings("http://localhost:8065/"), mb)
		require.NoError(t, err)
		assert.Equal(t, "http://localhost:8065", ch.baseURL)
		assert.Equal(t, "ws://localhost:8065/api/v4/websocket", ch.wsURL)
	})
}

func TestParseTarget(t *testing.T) {
	tests := []struct {
		name       string
		raw        string
		wantKind   targetKind
		wantValue  string
		wantThread string
		wantErr    bool
	}{
		{name: "channel prefix", raw: "channel:chan-1", wantKind: targetChannel, wantValue: "chan-1"},
		{name: "channel prefix case insensitive", raw: "CHANNEL:chan-1", wantKind: targetChannel, wantValue: "chan-1"},
		{name: "group prefix", raw: "group:grp-1", wantKind: targetChannel, wantValue: "grp-1"},
		{name: "user prefix", raw: "user:uid-1", wantKind: targetUser, wantValue: "uid-1"},
		{name: "mattermost prefix", raw: "mattermost:uid-1", wantKind: targetUser, wantValue: "uid-1"},
		{name: "username", raw: "@alice", wantKind: targetUsername, wantValue: "alice"},
		{name: "hash channel", raw: "#town-square", wantKind: targetChannel, wantValue: "town-square"},
		{name: "raw channel", raw: "raw-chan", wantKind: targetChannel, wantValue: "raw-chan"},
		{
			name: "thread suffix", raw: "channel:chan-1:thread:root-9",
			wantKind: targetChannel, wantValue: "chan-1", wantThread: "root-9",
		},
		{
			name: "raw with thread", raw: "chan-1:thread:root-9",
			wantKind: targetChannel, wantValue: "chan-1", wantThread: "root-9",
		},
		{name: "empty", raw: " ", wantErr: true},
		{name: "empty channel", raw: "channel:", wantErr: true},
		{name: "empty user", raw: "user:", wantErr: true},
		{name: "empty username", raw: "@", wantErr: true},
		{name: "empty thread", raw: "channel:chan-1:thread:", wantErr: true},
		{name: "thread without target", raw: ":thread:root-9", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseTarget(tt.raw)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantKind, got.kind)
			assert.Equal(t, tt.wantValue, got.value)
			assert.Equal(t, tt.wantThread, got.threadID)
		})
	}
}

func TestResolveOutboundTargetFallbacks(t *testing.T) {
	got, err := resolveOutboundTarget("", &bus.InboundContext{ChatID: "channel:chan-1", TopicID: "root-1"})
	require.NoError(t, err)
	assert.Equal(t, targetChannel, got.kind)
	assert.Equal(t, "chan-1", got.value)
	assert.Equal(t, "root-1", got.threadID)

	got, err = resolveOutboundTarget("channel:chan-1:thread:root-2", &bus.InboundContext{TopicID: "root-1"})
	require.NoError(t, err)
	assert.Equal(t, "root-2", got.threadID)

	_, err = resolveOutboundTarget("", nil)
	require.Error(t, err)
}

func TestPostDedupRingEviction(t *testing.T) {
	var dedup postDedup
	assert.False(t, dedup.seen("post-0"))
	assert.True(t, dedup.seen("post-0"))

	for i := 1; i <= dedupRingSize; i++ {
		assert.False(t, dedup.seen("post-"+strconv.Itoa(i)))
	}
	// The oldest entry was overwritten, so it is accepted again.
	assert.False(t, dedup.seen("post-0"))
}

func TestMentionHelpers(t *testing.T) {
	ch := &MattermostChannel{}
	setTestBotIdentity(ch, "bot-1", "PicoClaw")

	assert.True(t, ch.isBotMentioned("hey @picoclaw help"))
	assert.True(t, ch.isBotMentioned("@PICOCLAW"))
	assert.False(t, ch.isBotMentioned("hey @someone"))
	assert.False(t, ch.isBotMentioned("no mention"))

	assert.Equal(t, "hello", stripMentionFold("@PicoClaw hello", "@picoclaw"))
	assert.Equal(t, "hey  hello  there", stripMentionFold("hey @Picoclaw hello @picoclaw there", "@picoclaw"))
	assert.Equal(t, "unchanged", stripMentionFold("unchanged", "@picoclaw"))
	for _, value := range []struct {
		text   string
		needle string
		want   int
	}{
		{text: "Hello World", needle: "world", want: 6},
		{text: "Hello", needle: "world", want: -1},
		{text: "abc", needle: "", want: -1},
		{text: "ab", needle: "abc", want: -1},
	} {
		assert.Equal(t, value.want, indexFoldASCII(value.text, value.needle))
	}
}

func TestHandlePostedEventDirectMessage(t *testing.T) {
	ch, mb := newTestMattermostChannel(t, "https://chat.example.com")
	setTestBotIdentity(ch, "bot-1", "picoclaw")

	payload := makePostedEvent(t, map[string]any{
		"id":         "p1",
		"user_id":    "user-1",
		"channel_id": "dm-1",
		"message":    "hello",
	}, map[string]any{
		"channel_type": "D",
		"channel_id":   "dm-1",
		"sender_name":  "@alice",
		"team_id":      "team-1",
	})
	ch.handleGatewayMessage(payload)

	msg := recvInbound(t, mb)
	assert.Equal(t, "mattermost", msg.Channel)
	assert.Equal(t, "channel:dm-1", msg.ChatID)
	assert.Equal(t, "user-1", msg.SenderID)
	assert.Equal(t, "mattermost:user-1", msg.Sender.CanonicalID)
	assert.Equal(t, "user-1", msg.Sender.PlatformID)
	assert.Equal(t, "alice", msg.Sender.Username)
	assert.Equal(t, "alice", msg.Sender.DisplayName)
	assert.Equal(t, "hello", msg.Content)
	assert.Equal(t, "p1", msg.MessageID)
	assert.Equal(t, "direct", msg.Context.ChatType)
	assert.Equal(t, "team-1", msg.Context.SpaceID)
	assert.Equal(t, "team", msg.Context.SpaceType)
	assert.Equal(t, "dm-1", msg.Context.Raw["channel_id"])
	assert.Equal(t, "direct", msg.Context.Raw["channel_kind"])
	assert.Equal(t, "true", msg.Context.Raw["is_dm"])
	assert.Equal(t, "false", msg.Context.Raw["is_group"])
	assert.Equal(t, "team-1", msg.Context.Raw["team_id"])
	assert.Empty(t, msg.Context.TopicID)

	// Replayed post IDs are ignored.
	ch.handleGatewayMessage(payload)
	assertNoMattermostInbound(t, mb)

	// Bot's own messages are ignored.
	setTestBotIdentity(ch, "bot-1", "picoclaw")
	own := makePostedEvent(t, map[string]any{
		"id": "p-own", "user_id": "bot-1", "channel_id": "dm-1", "message": "echo",
	}, map[string]any{"channel_type": "D"})
	ch.handleGatewayMessage(own)
	assertNoMattermostInbound(t, mb)

	// System posts are ignored.
	system := makePostedEvent(t, map[string]any{
		"id": "p-system", "user_id": "user-1", "channel_id": "dm-1", "message": "joined", "type": "system_join_channel",
	}, map[string]any{"channel_type": "D"})
	ch.handleGatewayMessage(system)
	assertNoMattermostInbound(t, mb)
}

func TestHandlePostedEventAllowListAndGroupTrigger(t *testing.T) {
	ch, mb := newTestMattermostChannel(
		t,
		"https://chat.example.com",
		func(bc *config.Channel) {
			bc.AllowFrom = config.FlexibleStringSlice{"user-ok"}
			bc.GroupTrigger = config.GroupTriggerConfig{MentionOnly: true}
		},
	)
	setTestBotIdentity(ch, "bot-1", "picoclaw")

	blocked := makePostedEvent(t, map[string]any{
		"id": "p-blocked", "user_id": "user-other", "channel_id": "dm-1", "message": "hi",
	}, map[string]any{"channel_type": "D", "sender_name": "mallory"})
	ch.handleGatewayMessage(blocked)
	assertNoMattermostInbound(t, mb)

	// Group/channel messages without a mention are ignored in mention_only mode.
	noMention := makePostedEvent(t, map[string]any{
		"id": "p-no-mention", "user_id": "user-ok", "channel_id": "town", "message": "hello all",
	}, map[string]any{"channel_type": "O", "sender_name": "alice"})
	ch.handleGatewayMessage(noMention)
	assertNoMattermostInbound(t, mb)

	// A mention triggers a reply, strips the mention and keeps the thread.
	mentioned := makePostedEvent(t, map[string]any{
		"id":         "p-mentioned",
		"user_id":    "user-ok",
		"channel_id": "town",
		"message":    "@PicoClaw thread reply",
		"root_id":    "root-42",
	}, map[string]any{
		"channel_type": "O",
		"channel_id":   "town",
		"sender_name":  "alice",
		"team_id":      "team-1",
	})
	ch.handleGatewayMessage(mentioned)

	msg := recvInbound(t, mb)
	assert.Equal(t, "channel:town:thread:root-42", msg.ChatID)
	assert.Equal(t, "thread reply", msg.Content)
	assert.Equal(t, "channel", msg.Context.ChatType)
	assert.Equal(t, "root-42", msg.Context.TopicID)
	assert.True(t, msg.Context.Mentioned)
	assert.Equal(t, "root-42", msg.Context.Raw["thread_id"])
	assert.Equal(t, "channel", msg.Context.Raw["channel_kind"])

	// Group DMs are reported as group chat type.
	groupDM := makePostedEvent(t, map[string]any{
		"id": "p-group", "user_id": "user-ok", "channel_id": "grp-1", "message": "hello group",
	}, map[string]any{"channel_type": "G", "sender_name": "alice"})
	ch.handleGatewayMessage(groupDM)
	// Default group trigger is mention-only, so this is dropped until mentioned.
	assertNoMattermostInbound(t, mb)

	groupMention := makePostedEvent(t, map[string]any{
		"id": "p-group-2", "user_id": "user-ok", "channel_id": "grp-1", "message": "hi @picoclaw",
	}, map[string]any{"channel_type": "G", "sender_name": "alice"})
	ch.handleGatewayMessage(groupMention)
	groupMsg := recvInbound(t, mb)
	assert.Equal(t, "group", groupMsg.Context.ChatType)
	assert.Equal(t, "group", groupMsg.Context.Raw["channel_kind"])
	assert.Equal(t, "false", groupMsg.Context.Raw["is_dm"])
	assert.Equal(t, "true", groupMsg.Context.Raw["is_group"])
	assert.Equal(t, "hi", groupMsg.Content)
}

func TestHandlePostedEventPrefixTriggerAndObjectPost(t *testing.T) {
	ch, mb := newTestMattermostChannel(
		t,
		"https://chat.example.com",
		func(bc *config.Channel) {
			bc.GroupTrigger = config.GroupTriggerConfig{Prefixes: []string{"!bot"}}
		},
	)
	setTestBotIdentity(ch, "bot-1", "picoclaw")

	prefix := makePostedEvent(t, map[string]any{
		"id": "p-prefix", "user_id": "user-1", "channel_id": "town", "message": "!bot do this",
	}, map[string]any{"channel_type": "P", "sender_name": "alice"})
	ch.handleGatewayMessage(prefix)
	msg := recvInbound(t, mb)
	assert.Equal(t, "do this", msg.Content)
	assert.False(t, msg.Context.Mentioned)

	// Some proxies/tests may deliver data.post as a JSON object instead of a string.
	objectPost := makePostedEvent(t, map[string]any{
		"id": "p-object", "user_id": "user-1", "channel_id": "town", "message": "!bot object post",
	}, map[string]any{
		"channel_type": "O",
		"post": map[string]any{
			"id": "p-object", "user_id": "user-1", "channel_id": "town", "message": "!bot object post",
		},
	})
	ch.handleGatewayMessage(objectPost)
	msg = recvInbound(t, mb)
	assert.Equal(t, "object post", msg.Content)
	assert.Equal(t, "channel", msg.Context.ChatType)
}

func TestHandlePostedEventDownloadsAttachments(t *testing.T) {
	var authHeader atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v4/files/f1" {
			http.NotFound(w, r)
			return
		}
		authHeader.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Disposition", `attachment; filename="photo.png"`)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("png-bytes"))
	}))
	t.Cleanup(server.Close)

	ch, mb := newTestMattermostChannel(t, server.URL)
	setTestBotIdentity(ch, "bot-1", "picoclaw")
	store := media.NewFileMediaStore()
	ch.SetMediaStore(store)
	t.Cleanup(func() {
		_ = store.ReleaseAll(channels.BuildMediaScope("mattermost", "channel:dm-1", "p-file"))
	})

	payload := makePostedEvent(t, map[string]any{
		"id": "p-file", "user_id": "user-1", "channel_id": "dm-1",
		"message": "look", "file_ids": []string{"f1"},
	}, map[string]any{"channel_type": "D", "sender_name": "alice"})
	ch.handleGatewayMessage(payload)

	msg := recvInbound(t, mb)
	assert.Equal(t, "look\n[image: photo.png]", msg.Content)
	require.Len(t, msg.Media, 1)
	assert.True(t, strings.HasPrefix(msg.Media[0], "media://"))
	assert.Equal(t, "Bearer test-token", authHeader.Load())

	localPath, meta, err := store.ResolveWithMeta(msg.Media[0])
	require.NoError(t, err)
	assert.Equal(t, "photo.png", meta.Filename)
	assert.Equal(t, "image/png", meta.ContentType)
	data, err := os.ReadFile(localPath)
	require.NoError(t, err)
	assert.Equal(t, "png-bytes", string(data))
}

func TestStartWebSocketReceivesPostAndTyping(t *testing.T) {
	var authReceived atomic.Value
	posted := makePostedEvent(t, map[string]any{
		"id": "p-ws", "user_id": "user-1", "channel_id": "dm-ws", "message": "from websocket",
	}, map[string]any{"channel_type": "D", "sender_name": "alice"})

	var typingCalls atomic.Int32
	typingCh := make(chan typingRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/users/me":
			assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
			_, _ = w.Write([]byte(`{"id":"bot-1","username":"picoclaw"}`))
		case "/api/v4/websocket":
			upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			var auth wsAuthRequest
			if err := conn.ReadJSON(&auth); err != nil {
				return
			}
			authReceived.Store(auth)
			if err := conn.WriteMessage(websocket.TextMessage, posted); err != nil {
				return
			}
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		case "/api/v4/users/me/typing":
			typingCalls.Add(1)
			var body typingRequest
			_ = json.NewDecoder(r.Body).Decode(&body)
			select {
			case typingCh <- body:
			default:
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	mb := bus.NewMessageBus()
	t.Cleanup(mb.Close)
	ch, err := NewMattermostChannel(&config.Channel{
		Enabled: true, Type: config.ChannelMattermost,
	}, testMattermostSettings(server.URL), mb)
	require.NoError(t, err)

	require.NoError(t, ch.Start(context.Background()))
	assert.True(t, ch.IsRunning())

	msg := recvInbound(t, mb)
	assert.Equal(t, "from websocket", msg.Content)
	assert.Equal(t, "channel:dm-ws", msg.ChatID)

	auth, ok := authReceived.Load().(wsAuthRequest)
	require.True(t, ok)
	assert.Equal(t, "authentication_challenge", auth.Action)
	assert.Equal(t, uint64(1), auth.Seq)
	assert.Equal(t, "test-token", auth.Data.Token)

	stop, err := ch.StartTyping(context.Background(), "channel:dm-ws:thread:root-9")
	require.NoError(t, err)
	require.NotNil(t, stop)
	select {
	case body := <-typingCh:
		assert.Equal(t, "dm-ws", body.ChannelID)
		assert.Equal(t, "root-9", body.ParentID)
	case <-time.After(2 * time.Second):
		t.Fatal("expected typing request")
	}
	stop()
	stop()
	assert.GreaterOrEqual(t, typingCalls.Load(), int32(1))

	require.NoError(t, ch.Stop(context.Background()))
	assert.False(t, ch.IsRunning())
}

func TestStartFailsWhenUsersMeFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"invalid token"}`, http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)

	mb := bus.NewMessageBus()
	t.Cleanup(mb.Close)
	ch, err := NewMattermostChannel(&config.Channel{
		Enabled: true, Type: config.ChannelMattermost,
	}, testMattermostSettings(server.URL), mb)
	require.NoError(t, err)
	require.Error(t, ch.Start(context.Background()))
	assert.False(t, ch.IsRunning())
}

func TestSendPostsToChannelAndThread(t *testing.T) {
	type recordedPost struct {
		auth string
		body createPostRequest
	}
	var mu sync.Mutex
	var posts []recordedPost
	var nextID int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v4/posts" {
			http.NotFound(w, r)
			return
		}
		var body createPostRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		mu.Lock()
		nextID++
		id := "post-" + string(rune('0'+nextID))
		posts = append(posts, recordedPost{auth: r.Header.Get("Authorization"), body: body})
		mu.Unlock()
		_, _ = w.Write([]byte(`{"id":"` + id + `"}`))
	}))
	t.Cleanup(server.Close)

	ch, _ := newTestMattermostChannel(t, server.URL)

	ids, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "channel:chan-1:thread:root-9",
		Content: "  hello  ",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"post-1"}, ids)

	ids, err = ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "raw-chan",
		Context: bus.InboundContext{TopicID: "root-5"},
		Content: "thread via context",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"post-2"}, ids)

	ids, err = ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "channel:chan-1",
		Content: "   ",
	})
	require.NoError(t, err)
	assert.Nil(t, ids)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, posts, 2)
	assert.Equal(t, "Bearer test-token", posts[0].auth)
	assert.Equal(t, createPostRequest{ChannelID: "chan-1", Message: "hello", RootID: "root-9"}, posts[0].body)
	assert.Equal(
		t,
		createPostRequest{ChannelID: "raw-chan", Message: "thread via context", RootID: "root-5"},
		posts[1].body,
	)
}

func TestSendResolvesUserAndUsernameTargets(t *testing.T) {
	var mu sync.Mutex
	var directBodies [][2]string
	var postedChannelIDs []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/users/me":
			_, _ = w.Write([]byte(`{"id":"bot-1","username":"picoclaw"}`))
		case "/api/v4/users/username/alice":
			_, _ = w.Write([]byte(`{"id":"user-2"}`))
		case "/api/v4/channels/direct":
			var body []string
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			mu.Lock()
			directBodies = append(directBodies, [2]string{body[0], body[1]})
			channelID := "dm-" + body[1]
			mu.Unlock()
			_, _ = w.Write([]byte(`{"id":"` + channelID + `"}`))
		case "/api/v4/posts":
			var body createPostRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			mu.Lock()
			postedChannelIDs = append(postedChannelIDs, body.ChannelID)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"id":"p-sent"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	ch, _ := newTestMattermostChannel(t, server.URL)

	ids, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID: "user:user-2", Content: "direct message",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"p-sent"}, ids)

	ids, err = ch.Send(context.Background(), bus.OutboundMessage{
		ChatID: "@alice", Context: bus.InboundContext{TopicID: "root-1"}, Content: "by username",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"p-sent"}, ids)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, [][2]string{{"bot-1", "user-2"}, {"bot-1", "user-2"}}, directBodies)
	assert.Equal(t, []string{"dm-user-2", "dm-user-2"}, postedChannelIDs)
}

func TestSendResolvesUnknownUsernameFailsPermanently(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/users/me":
			_, _ = w.Write([]byte(`{"id":"bot-1","username":"picoclaw"}`))
		case "/api/v4/users/username/missing":
			http.Error(w, `{"message":"user not found"}`, http.StatusNotFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	ch, _ := newTestMattermostChannel(t, server.URL)
	_, err := ch.Send(context.Background(), bus.OutboundMessage{ChatID: "@missing", Content: "hello"})
	require.Error(t, err)
	assert.ErrorIs(t, err, channels.ErrSendFailed)
}

func TestSendSplitsLongMessages(t *testing.T) {
	var mu sync.Mutex
	var count int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v4/posts" {
			http.NotFound(w, r)
			return
		}
		var body createPostRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		assert.LessOrEqual(t, len([]rune(body.Message)), maxMessageLength)
		mu.Lock()
		count++
		id := "post-" + string(rune('0'+count))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"id":"` + id + `"}`))
	}))
	t.Cleanup(server.Close)

	ch, _ := newTestMattermostChannel(t, server.URL)
	long := strings.Repeat("word ", 1200)
	ids, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID: "chan-1", Content: long,
	})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(ids), 2)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, len(ids), count)
}

func TestSendNotRunningAndInvalidTarget(t *testing.T) {
	mb := bus.NewMessageBus()
	t.Cleanup(mb.Close)
	ch, err := NewMattermostChannel(&config.Channel{
		Enabled: true, Type: config.ChannelMattermost,
	}, testMattermostSettings("https://chat.example.com"), mb)
	require.NoError(t, err)

	_, err = ch.Send(context.Background(), bus.OutboundMessage{ChatID: "chan-1", Content: "hi"})
	require.Error(t, err)
	assert.ErrorIs(t, err, channels.ErrNotRunning)

	ch.SetRunning(true)
	_, err = ch.Send(context.Background(), bus.OutboundMessage{ChatID: "channel:", Content: "hi"})
	require.Error(t, err)
	assert.ErrorIs(t, err, channels.ErrSendFailed)
}

func TestSendErrorClassification(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		retryAfter string
		body       string
		wantErr    error
		wantRetry  time.Duration
	}{
		{
			name:       "rate limit",
			status:     http.StatusTooManyRequests,
			retryAfter: "2",
			body:       `{"message":"slow down"}`,
			wantErr:    channels.ErrRateLimit,
		},
		{
			name:    "server error",
			status:  http.StatusInternalServerError,
			body:    `{"message":"oops"}`,
			wantErr: channels.ErrTemporary,
		},
		{
			name:    "bad request",
			status:  http.StatusBadRequest,
			body:    `{"message":"bad channel"}`,
			wantErr: channels.ErrSendFailed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.retryAfter != "" {
					w.Header().Set("Retry-After", tt.retryAfter)
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			t.Cleanup(server.Close)

			ch, _ := newTestMattermostChannel(t, server.URL)
			_, err := ch.Send(context.Background(), bus.OutboundMessage{ChatID: "chan-1", Content: "hello"})
			require.Error(t, err)
			assert.ErrorIs(t, err, tt.wantErr)
			if tt.wantErr == channels.ErrRateLimit {
				retry, ok := channels.RateLimitRetryAfter(err)
				assert.True(t, ok)
				assert.Equal(t, 2*time.Second, retry)
			}
		})
	}

	t.Run("network error is temporary", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		url := server.URL
		server.Close()

		ch, _ := newTestMattermostChannel(t, url)
		_, err := ch.Send(context.Background(), bus.OutboundMessage{ChatID: "chan-1", Content: "hello"})
		require.Error(t, err)
		assert.ErrorIs(t, err, channels.ErrTemporary)
	})
}

func TestSendContextCancellation(t *testing.T) {
	ch, _ := newTestMattermostChannel(t, "https://chat.example.com")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := ch.Send(ctx, bus.OutboundMessage{ChatID: "chan-1", Content: "hello"})
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestMattermostImplementsOptionalInterfaces(t *testing.T) {
	var ch any = &MattermostChannel{}
	_, ok := ch.(channels.TypingCapable)
	assert.True(t, ok)
	_, ok = ch.(channels.MessageLengthProvider)
	assert.True(t, ok)
}

func TestDownloadAttachmentTooLargeIsRejected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="big.bin"`)
		_, _ = w.Write(make([]byte, maxAttachmentBytes+1))
	}))
	t.Cleanup(server.Close)

	ch, _ := newTestMattermostChannel(t, server.URL)
	path, _, _, err := ch.downloadAttachment(context.Background(), "big")
	require.Error(t, err)
	assert.Empty(t, path)
}

func TestDoJSONIgnoresOversizedResponseTail(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", maxResponseBodyBytes+1024)))
	}))
	t.Cleanup(server.Close)

	ch, _ := newTestMattermostChannel(t, server.URL)
	var out map[string]any
	err := ch.doJSON(context.Background(), http.MethodGet, "/api/v4/users/me", nil, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "decode response")
}

func TestAttachmentTag(t *testing.T) {
	assert.Equal(t, "[image: a.png]", attachmentTag("image/png", "a.png"))
	assert.Equal(t, "[audio: a.ogg]", attachmentTag("application/ogg", "a.ogg"))
	assert.Equal(t, "[video: a.mp4]", attachmentTag("", "a.mp4"))
	assert.Equal(t, "[file: a.txt]", attachmentTag("text/plain", "a.txt"))
	assert.Equal(t, "file", sanitizeFilename("../../"))
	assert.Equal(t, "note.txt", sanitizeFilename("dir/note.txt"))
}
