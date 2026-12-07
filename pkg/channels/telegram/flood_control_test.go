package telegram

import (
	"context"
	"strings"
	"testing"
	"time"

	ta "github.com/mymmrac/telego/telegoapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/channels"
)

func TestTelegramWriteGate_OverlappingRetryAfterCannotShortenDeadline(t *testing.T) {
	now := time.Now()
	gate := newTelegramWriteGate()
	gate.now = func() time.Time { return now }

	gate.observe(10 * time.Minute)
	gate.observe(time.Minute)

	assert.Equal(t, 10*time.Minute, gate.remaining())

	now = now.Add(9 * time.Minute)
	err := gate.check()
	require.ErrorIs(t, err, channels.ErrRateLimit)
	var rateErr *channels.RateLimitError
	require.ErrorAs(t, err, &rateErr)
	assert.Equal(t, time.Minute, rateErr.RetryAfter)

	now = now.Add(time.Minute)
	assert.NoError(t, gate.check())
}

func TestSendRateLimit_PausesOtherWritesUntilDeadline(t *testing.T) {
	caller := &stubCaller{
		callFn: func(_ context.Context, url string, _ *ta.RequestData) (*ta.Response, error) {
			if strings.Contains(url, "sendMessage") {
				return telegramAPIErrorResponse(429, "Too Many Requests: retry after 60", 60), nil
			}
			return successResponse(t), nil
		},
	}
	ch := newTestChannel(t, caller)

	_, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "12345",
		Content: "Hello",
	})
	require.ErrorIs(t, err, channels.ErrRateLimit)
	require.Len(t, caller.calls, 1)
	require.Positive(t, ch.flood.remaining())

	// The edit must fail locally: Telegram would reject it inside the same
	// flood-control window, burning another request.
	err = ch.EditMessage(context.Background(), "12345", "1", "edited")
	require.ErrorIs(t, err, channels.ErrRateLimit)
	require.Len(t, caller.calls, 1)

	// Let the shared deadline expire: writes resume.
	ch.flood.mu.Lock()
	ch.flood.deadline = time.Now().Add(-time.Second)
	ch.flood.mu.Unlock()

	err = ch.EditMessage(context.Background(), "12345", "1", "edited")
	require.NoError(t, err)
	require.Len(t, caller.calls, 2)
}

func TestEditMessageRateLimit_IsTypedAndPausesSends(t *testing.T) {
	caller := &stubCaller{
		callFn: func(_ context.Context, url string, _ *ta.RequestData) (*ta.Response, error) {
			if !strings.Contains(url, "editMessageText") {
				t.Fatalf("unexpected API call: %s", url)
			}
			return telegramAPIErrorResponse(429, "Too Many Requests: retry after 30", 30), nil
		},
	}
	ch := newTestChannel(t, caller)

	err := ch.EditMessage(context.Background(), "12345", "1", "edited")
	require.ErrorIs(t, err, channels.ErrRateLimit)
	var rateErr *channels.RateLimitError
	require.ErrorAs(t, err, &rateErr)
	assert.Equal(t, 30*time.Second, rateErr.RetryAfter)
	require.Len(t, caller.calls, 1)

	_, err = ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "12345",
		Content: "Hello",
	})
	require.ErrorIs(t, err, channels.ErrRateLimit)
	require.Len(t, caller.calls, 1, "send must be blocked locally by the edit's 429")
}

func TestRegisterCommands_HonorsFloodGate(t *testing.T) {
	caller := &stubCaller{
		callFn: func(_ context.Context, url string, _ *ta.RequestData) (*ta.Response, error) {
			t.Fatalf("unexpected API call: %s", url)
			return nil, nil
		},
	}
	ch := newTestChannel(t, caller)
	ch.flood.observe(time.Minute)

	err := ch.RegisterCommands(context.Background(), nil)
	require.ErrorIs(t, err, channels.ErrRateLimit)
	require.Empty(t, caller.calls)
}
