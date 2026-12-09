package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mymmrac/telego"
	ta "github.com/mymmrac/telego/telegoapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/channels"
	"github.com/sipeed/picoclaw/pkg/config"
)

func countAPICalls(caller *stubCaller, needle string) int {
	count := 0
	for _, call := range caller.calls {
		if strings.Contains(call.URL, needle) {
			count++
		}
	}
	return count
}

func getFileResponse(t *testing.T) *ta.Response {
	t.Helper()
	return &ta.Response{
		Ok:     true,
		Result: []byte(`{"file_id":"f1","file_unique_id":"u1","file_path":"voice/file_1.oga"}`),
	}
}

func TestIsTransientTelegramGetFileError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "real dns i/o timeout",
			err: errors.New(
				"telego: getFile: internal execution: request call: fasthttp do request: lookup api.telegram.org: i/o timeout",
			),
			want: true,
		},
		{name: "connection reset", err: errors.New("read tcp 1.2.3.4: connection reset by peer"), want: true},
		{
			// Go's net package reports DNS/dial timeouts as errors that also match
			// context.DeadlineExceeded; they are exactly the transient failures we
			// must retry, so DeadlineExceeded alone must not disable the retry.
			name: "dns timeout matching deadline exceeded",
			err:  fmt.Errorf("lookup api.telegram.org: i/o timeout: %w", context.DeadlineExceeded),
			want: true,
		},
		{
			name: "telegram api 5xx",
			err:  &ta.Error{ErrorCode: http.StatusInternalServerError, Description: "Internal Server Error"},
			want: true,
		},
		{
			name: "telegram api 5xx wrapped",
			err:  fmt.Errorf("telego: getFile: %w", &ta.Error{ErrorCode: http.StatusBadGateway}),
			want: true,
		},
		{
			name: "telegram api 4xx even if the description mentions a timeout",
			err:  &ta.Error{ErrorCode: http.StatusBadRequest, Description: "Bad Request: timeout"},
			want: false,
		},
		{name: "nil", err: nil, want: false},
		{name: "context canceled", err: context.Canceled, want: false},
		{name: "permanent bad request", err: errors.New(`api: 400 "Bad Request: file not found"`), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, isTransientTelegramGetFileError(tc.err))
		})
	}
}

func TestGetFileWithRetry_RetriesTransientErrors(t *testing.T) {
	calls := 0
	caller := &stubCaller{
		callFn: func(_ context.Context, url string, _ *ta.RequestData) (*ta.Response, error) {
			require.Contains(t, url, "getFile")
			calls++
			if calls < telegramGetFileMaxAttempts {
				return nil, errors.New("telego: getFile: fasthttp do request: lookup api.telegram.org: i/o timeout")
			}
			return getFileResponse(t), nil
		},
	}
	ch := newTestChannel(t, caller)

	file := ch.getFileWithRetry(context.Background(), "f1")

	require.NotNil(t, file)
	require.Equal(t, telegramGetFileMaxAttempts, calls)
}

func TestGetFileWithRetry_DoesNotRetryPermanentError(t *testing.T) {
	calls := 0
	caller := &stubCaller{
		callFn: func(_ context.Context, _ string, _ *ta.RequestData) (*ta.Response, error) {
			calls++
			return nil, errors.New(`api: 400 "Bad Request: file not found"`)
		},
	}
	ch := newTestChannel(t, caller)

	file := ch.getFileWithRetry(context.Background(), "f1")

	require.Nil(t, file)
	require.Equal(t, 1, calls)
}

func TestGetFileWithRetry_StopsOnContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	caller := &stubCaller{
		callFn: func(_ context.Context, _ string, _ *ta.RequestData) (*ta.Response, error) {
			calls++
			cancel()
			return nil, errors.New("lookup api.telegram.org: i/o timeout")
		},
	}
	ch := newTestChannel(t, caller)

	file := ch.getFileWithRetry(ctx, "f1")

	require.Nil(t, file)
	require.Equal(t, 1, calls)
}

// TestGetFileWithRetry_StopsOnParentDeadline ensures that an expired parent
// context stops the retry loop even though the error itself looks transient.
func TestGetFileWithRetry_StopsOnParentDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	calls := 0
	caller := &stubCaller{
		callFn: func(callCtx context.Context, _ string, _ *ta.RequestData) (*ta.Response, error) {
			calls++
			<-callCtx.Done()
			return nil, fmt.Errorf("lookup api.telegram.org: i/o timeout: %w", context.DeadlineExceeded)
		},
	}
	ch := newTestChannel(t, caller)

	file := ch.getFileWithRetry(ctx, "f1")

	require.Nil(t, file)
	require.Equal(t, 1, calls)
}

// TestDownloadFile_RetriesTransientGetFileFailure exercises the full downloadFile
// path against a local Telegram-compatible server: the first getFile call fails
// with a transient error and the retry must succeed.
func TestDownloadFile_RetriesTransientGetFileFailure(t *testing.T) {
	var getFileCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getFile") {
			getFileCalls++
			w.Header().Set("Content-Type", "application/json")
			if getFileCalls == 1 {
				_, _ = w.Write([]byte(`{"ok":false,"error_code":500,"description":"Internal Server Error"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"result": map[string]any{
					"file_id":        "voice-file",
					"file_unique_id": "uniq",
					"file_path":      "voice/file_1.oga",
				},
			})
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("audio-bytes"))
	}))
	defer server.Close()

	ch, err := NewTelegramChannel(
		&config.Channel{Type: config.ChannelTelegram, Enabled: true},
		&config.TelegramSettings{
			Token:   *config.NewSecureString(testToken),
			BaseURL: server.URL,
		},
		nil,
	)
	require.NoError(t, err)

	path := ch.downloadFile(context.Background(), "voice-file", ".ogg")
	require.NotEmpty(t, path, "download should recover after a transient getFile failure")
	t.Cleanup(func() { _ = os.Remove(path) })
	require.GreaterOrEqual(t, getFileCalls, 2)
}

// TestDownloadFile_RoutesAttachmentThroughConfiguredProxy ensures the channel
// proxy applies to the file download as well as the Bot API calls. A separate
// client is used for attachments, so forgetting to forward the proxy makes
// getFile succeed while the media request connects directly.
func TestDownloadFile_RoutesAttachmentThroughConfiguredProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("http_proxy", "")
	t.Setenv("https_proxy", "")
	t.Setenv("ALL_PROXY", "")
	t.Setenv("all_proxy", "")

	const attachment = "audio-bytes"
	var directDownloads atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/file/bot") {
			directDownloads.Add(1)
			_, _ = w.Write([]byte(attachment))
			return
		}
		t.Errorf("unexpected origin request: %s", r.URL.String())
		w.WriteHeader(http.StatusNotFound)
	}))
	defer origin.Close()

	var proxyDownloads atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"result": map[string]any{
					"id":         123456,
					"is_bot":     true,
					"first_name": "Test",
					"username":   "test_bot",
				},
			})
		case strings.HasSuffix(r.URL.Path, "/getFile"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"result": map[string]any{
					"file_id":        "voice-file",
					"file_unique_id": "uniq",
					"file_path":      "voice/file_1.oga",
				},
			})
		case strings.Contains(r.URL.Path, "/file/bot"):
			proxyDownloads.Add(1)
			_, _ = w.Write([]byte(attachment))
		default:
			t.Errorf("unexpected proxy request: %s", r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer proxy.Close()

	ch, err := NewTelegramChannel(
		&config.Channel{Type: config.ChannelTelegram, Enabled: true},
		&config.TelegramSettings{
			Token:   *config.NewSecureString(testToken),
			BaseURL: origin.URL,
			Proxy:   proxy.URL,
		},
		nil,
	)
	require.NoError(t, err)

	path := ch.downloadFile(context.Background(), "voice-file", ".ogg")
	require.NotEmpty(t, path)
	t.Cleanup(func() { _ = os.Remove(path) })

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, attachment, string(content))
	require.Equal(t, int32(1), proxyDownloads.Load(), "attachment must use the channel proxy")
	require.Zero(t, directDownloads.Load(), "attachment must not connect directly to the origin")
}

// TestHandleMessage_NotifiesUserWhenVoiceDownloadFails pins the silent-drop bug:
// when a voice message cannot be downloaded, the user must receive a visible
// notice instead of the message being ignored.
func TestHandleMessage_NotifiesUserWhenVoiceDownloadFails(t *testing.T) {
	caller := &stubCaller{
		callFn: func(_ context.Context, url string, _ *ta.RequestData) (*ta.Response, error) {
			switch {
			case strings.Contains(url, "getFile"):
				return nil, errors.New("telego: getFile: lookup api.telegram.org: i/o timeout")
			case strings.Contains(url, "sendMessage"):
				return successResponse(t), nil
			default:
				t.Fatalf("unexpected API call: %s", url)
				return nil, nil
			}
		},
	}
	ch := newTestChannel(t, caller)
	ch.ctx = context.Background()

	msg := &telego.Message{
		MessageID: 7,
		Chat:      telego.Chat{ID: 42, Type: "private"},
		From:      &telego.User{ID: 99, FirstName: "Alice"},
		Voice:     &telego.Voice{FileID: "voice-file"},
	}

	require.NoError(t, ch.handleMessage(context.Background(), msg))

	require.Equal(t, telegramGetFileMaxAttempts, countAPICalls(caller, "getFile"))
	require.Equal(t, 1, countAPICalls(caller, "sendMessage"), "user must be told the audio was dropped")
}

// TestHandleMessage_GroupDownloadFailureRespectsGroupTrigger ensures the failure
// notice is subject to the group trigger filter: a mention-only bot must stay
// silent in a group when it was not addressed, even if the download failed.
func TestHandleMessage_GroupDownloadFailureRespectsGroupTrigger(t *testing.T) {
	tests := []struct {
		name        string
		mentionOnly bool
		wantNotices int
	}{
		{name: "mention-only group stays silent", mentionOnly: true, wantNotices: 0},
		{name: "permissive group is notified", mentionOnly: false, wantNotices: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			caller := &stubCaller{
				callFn: func(_ context.Context, url string, _ *ta.RequestData) (*ta.Response, error) {
					switch {
					case strings.Contains(url, "getChatAdministrators"):
						return successChatAdministratorsResponse(t), nil
					case strings.Contains(url, "getFile"):
						return nil, errors.New(`api: 400 "Bad Request: file not found"`)
					case strings.Contains(url, "sendMessage"):
						return successResponse(t), nil
					default:
						t.Fatalf("unexpected API call: %s", url)
						return nil, nil
					}
				},
			}
			ch := newTestChannel(t, caller)
			ch.ctx = context.Background()
			ch.BaseChannel = channels.NewBaseChannel("telegram", nil, nil, nil,
				channels.WithMaxMessageLength(4000),
				channels.WithGroupTrigger(config.GroupTriggerConfig{MentionOnly: tc.mentionOnly}),
			)
			ch.SetRunning(true)

			msg := &telego.Message{
				MessageID: 7,
				Chat:      telego.Chat{ID: -42, Type: "supergroup"},
				From:      &telego.User{ID: 99, FirstName: "Alice"},
				Voice:     &telego.Voice{FileID: "voice-file"},
			}

			require.NoError(t, ch.handleMessage(context.Background(), msg))

			require.Equal(t, tc.wantNotices, countAPICalls(caller, "sendMessage"))
		})
	}
}

// TestHandleMessage_GroupIgnoredMessageSkipsMediaDownload pins the privacy and
// bandwidth fix: when the group trigger filter rejects a message, its
// attachments must never be downloaded. Previously the download ran before the
// filter, so media the bot was never meant to process still hit the network and
// disk only to be discarded afterwards.
func TestHandleMessage_GroupIgnoredMessageSkipsMediaDownload(t *testing.T) {
	tests := []struct {
		name         string
		groupTrigger config.GroupTriggerConfig
		message      *telego.Message
	}{
		{
			name:         "mention-only group without mention",
			groupTrigger: config.GroupTriggerConfig{MentionOnly: true},
			message: &telego.Message{
				MessageID: 7,
				Chat:      telego.Chat{ID: -42, Type: "supergroup"},
				From:      &telego.User{ID: 99, FirstName: "Alice"},
				Voice:     &telego.Voice{FileID: "voice-file"},
			},
		},
		{
			name:         "prefix trigger group without matching prefix",
			groupTrigger: config.GroupTriggerConfig{Prefixes: []string{"!ask"}},
			message: &telego.Message{
				MessageID: 7,
				Chat:      telego.Chat{ID: -42, Type: "supergroup"},
				From:      &telego.User{ID: 99, FirstName: "Alice"},
				Caption:   "look at this",
				Voice:     &telego.Voice{FileID: "voice-file"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			caller := &stubCaller{
				callFn: func(_ context.Context, url string, _ *ta.RequestData) (*ta.Response, error) {
					if strings.HasSuffix(url, "/getMe") {
						return successUserResponse(t, &telego.User{ID: 1, IsBot: true, Username: "testbot"}), nil
					}
					t.Fatalf("unexpected API call for an ignored group message: %s", url)
					return nil, nil
				},
			}
			ch := newTestChannel(t, caller)
			ch.ctx = context.Background()
			messageBus := bus.NewMessageBus()
			ch.BaseChannel = channels.NewBaseChannel("telegram", nil, messageBus, nil,
				channels.WithMaxMessageLength(4000),
				channels.WithGroupTrigger(tc.groupTrigger),
			)
			ch.SetRunning(true)

			require.NoError(t, ch.handleMessage(context.Background(), tc.message))

			require.Zero(t, countAPICalls(caller, "getFile"), "ignored group media must not be downloaded")
			require.Zero(t, countAPICalls(caller, "sendMessage"), "ignored group message must not trigger notices")
			select {
			case inbound := <-messageBus.InboundChan():
				t.Fatalf("ignored group message must not be forwarded: %+v", inbound)
			default:
			}
		})
	}
}

// TestHandleMessage_GroupAddressedMessageDownloadsMedia guards the other side of
// the early filter: an addressed media message in a mention-only group must
// still download its attachment and reach the agent.
func TestHandleMessage_GroupAddressedMessageDownloadsMedia(t *testing.T) {
	caller := &stubCaller{
		callFn: func(_ context.Context, url string, _ *ta.RequestData) (*ta.Response, error) {
			switch {
			case strings.HasSuffix(url, "/getMe"):
				return successUserResponse(t, &telego.User{ID: 1, IsBot: true, Username: "testbot"}), nil
			case strings.Contains(url, "getChatAdministrators"):
				return successChatAdministratorsResponse(t), nil
			case strings.Contains(url, "getFile"):
				return nil, errors.New(`api: 400 "Bad Request: file not found"`)
			case strings.Contains(url, "sendMessage"):
				return successResponse(t), nil
			default:
				t.Fatalf("unexpected API call: %s", url)
				return nil, nil
			}
		},
	}
	ch := newTestChannel(t, caller)
	ch.ctx = context.Background()
	messageBus := bus.NewMessageBus()
	ch.BaseChannel = channels.NewBaseChannel("telegram", nil, messageBus, nil,
		channels.WithMaxMessageLength(4000),
		channels.WithGroupTrigger(config.GroupTriggerConfig{MentionOnly: true}),
	)
	ch.SetRunning(true)

	msg := &telego.Message{
		MessageID: 7,
		Chat:      telego.Chat{ID: -42, Type: "supergroup"},
		From:      &telego.User{ID: 99, FirstName: "Alice"},
		Caption:   "@testbot listen",
		CaptionEntities: []telego.MessageEntity{{
			Type:   telego.EntityTypeMention,
			Offset: 0,
			Length: len([]rune("@testbot")),
		}},
		Voice: &telego.Voice{FileID: "voice-file"},
	}

	require.NoError(t, ch.handleMessage(context.Background(), msg))

	require.Equal(t, 1, countAPICalls(caller, "getFile"), "addressed group media must still be downloaded")
	select {
	case inbound := <-messageBus.InboundChan():
		assert.Equal(t, "listen", inbound.Content)
	case <-time.After(time.Second):
		t.Fatal("addressed group message must be forwarded")
	}
}

func TestTelegramMediaDownloadFailureText(t *testing.T) {
	single := telegramMediaDownloadFailureText([]string{"audio", "audio"})
	assert.Contains(t, single, "the attachment (audio)")
	assert.Contains(t, single, "20 MB", "must not suggest a plain retry fixes an oversized file")

	multi := telegramMediaDownloadFailureText([]string{"voice", "photo", "voice"})
	assert.Contains(t, multi, "the attachments (voice, photo)")
}

// TestHandleMessage_NotifiesUserWhenQuotedVoiceDownloadFails ensures a failed
// download of a quoted attachment is reported just like a direct one, while the
// user's own text message is still forwarded to the agent.
func TestHandleMessage_NotifiesUserWhenQuotedVoiceDownloadFails(t *testing.T) {
	caller := &stubCaller{
		callFn: func(_ context.Context, url string, _ *ta.RequestData) (*ta.Response, error) {
			switch {
			case strings.Contains(url, "getFile"):
				return nil, errors.New(`api: 400 "Bad Request: file not found"`)
			case strings.Contains(url, "sendMessage"):
				return successResponse(t), nil
			default:
				t.Fatalf("unexpected API call: %s", url)
				return nil, nil
			}
		},
	}
	ch := newTestChannel(t, caller)
	ch.ctx = context.Background()
	messageBus := bus.NewMessageBus()
	ch.BaseChannel = channels.NewBaseChannel("telegram", nil, messageBus, nil, channels.WithMaxMessageLength(4000))
	ch.SetRunning(true)

	msg := &telego.Message{
		MessageID: 7,
		Chat:      telego.Chat{ID: 42, Type: "private"},
		From:      &telego.User{ID: 99, FirstName: "Alice"},
		Text:      "what did he say?",
		ReplyToMessage: &telego.Message{
			MessageID: 5,
			Chat:      telego.Chat{ID: 42, Type: "private"},
			Voice:     &telego.Voice{FileID: "voice-file"},
		},
	}

	require.NoError(t, ch.handleMessage(context.Background(), msg))

	require.Equal(t, 1, countAPICalls(caller, "sendMessage"), "user must be told the quoted audio was dropped")
	select {
	case inbound := <-messageBus.InboundChan():
		assert.Contains(t, inbound.Content, "what did he say?")
	case <-time.After(time.Second):
		t.Fatal("the user's own message must still reach the agent")
	}
}
