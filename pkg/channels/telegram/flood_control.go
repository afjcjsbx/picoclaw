package telegram

import (
	"errors"
	"sync"
	"time"

	"github.com/sipeed/picoclaw/pkg/channels"
)

var errTelegramFloodControl = errors.New("telegram flood control window active")

// telegramWriteGate shares Telegram's flood-control deadline across every
// outbound write issued by one bot instance. Telegram's retry_after has no
// chat/global scope, so the gate pauses all writes: sends, edits, drafts,
// typing, deletions, reactions, command registration and media. Reads such as
// getUpdates, getFile and getMyCommands bypass it.
//
// Writes fail locally while the deadline is active instead of issuing a call
// that Telegram will reject anyway. Overlapping 429 responses can only extend
// the deadline, never shorten it.
type telegramWriteGate struct {
	mu       sync.Mutex
	deadline time.Time
	now      func() time.Time
}

func newTelegramWriteGate() *telegramWriteGate {
	return &telegramWriteGate{now: time.Now}
}

func (g *telegramWriteGate) clock() time.Time {
	if g == nil || g.now == nil {
		return time.Now()
	}
	return g.now()
}

// check returns a RateLimitError while the shared deadline is active. It does
// not contact Telegram.
func (g *telegramWriteGate) check() error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	remaining := g.deadline.Sub(g.clock())
	g.mu.Unlock()
	if remaining <= 0 {
		return nil
	}
	return &channels.RateLimitError{
		RetryAfter: remaining,
		Err:        errTelegramFloodControl,
	}
}

// observe records the retry window requested by a 429 response.
func (g *telegramWriteGate) observe(delay time.Duration) {
	if g == nil || delay <= 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if deadline := g.clock().Add(delay); deadline.After(g.deadline) {
		g.deadline = deadline
	}
}

func (g *telegramWriteGate) remaining() time.Duration {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	remaining := g.deadline.Sub(g.clock())
	if remaining < 0 {
		return 0
	}
	return remaining
}

// classifyTelegramWriteError classifies a failed Bot API write and records any
// platform retry window on the shared gate before returning the typed error.
func classifyTelegramWriteError(gate *telegramWriteGate, err error) error {
	classified := classifyTelegramError(err)
	if delay, ok := channels.RateLimitRetryAfter(classified); ok {
		gate.observe(delay)
	}
	return classified
}
