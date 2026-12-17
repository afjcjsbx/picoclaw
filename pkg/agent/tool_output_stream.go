// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/afjcjsbx/picoclaw/pkg/textutil"
)

const (
	// toolOutputStreamInterval bounds how often a running tool may push a new
	// output snapshot to the UI. Output is deduplicated, so a quiet command
	// sends nothing.
	toolOutputStreamInterval = 250 * time.Millisecond
	// maxLiveToolOutputRunes caps one live snapshot. The final tool result
	// still carries the full bounded output; the live view only needs the most
	// recent tail to make progress visible.
	maxLiveToolOutputRunes = 4000
)

// toolOutputStreamRelay publishes throttled snapshots of a running tool's
// output. The tool registers a snapshot function through
// toolshared.ToolOutputStreamer; the relay polls it and publishes only when the
// view changed, so a slow UI write never blocks the tool's own pipe reader.
type toolOutputStreamRelay struct {
	publish  func(text string)
	interval time.Duration

	stopCh    chan struct{}
	done      chan struct{}
	closeOnce sync.Once

	mu       sync.Mutex
	snapshot func() string
	started  bool
	last     string
}

func newToolOutputStreamRelay(
	publish func(text string),
	interval time.Duration,
) *toolOutputStreamRelay {
	if interval <= 0 {
		interval = toolOutputStreamInterval
	}
	return &toolOutputStreamRelay{
		publish:  publish,
		interval: interval,
		stopCh:   make(chan struct{}),
		done:     make(chan struct{}),
	}
}

// attach is passed to the tool as its ToolOutputStreamer. It starts one
// publisher goroutine on the first registration and ignores later ones.
func (r *toolOutputStreamRelay) attach(snapshot func() string) {
	if r == nil || snapshot == nil {
		return
	}
	r.mu.Lock()
	if r.snapshot == nil {
		r.snapshot = snapshot
	}
	start := !r.started
	r.started = true
	r.mu.Unlock()
	if start {
		go r.run()
	}
}

func (r *toolOutputStreamRelay) run() {
	defer close(r.done)
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()

	for {
		select {
		case <-r.stopCh:
			return
		case <-ticker.C:
			r.publishSnapshot()
		}
	}
}

func (r *toolOutputStreamRelay) publishSnapshot() {
	r.mu.Lock()
	snapshot := r.snapshot
	r.mu.Unlock()
	if snapshot == nil {
		return
	}

	view := liveToolOutputView(snapshot())
	if view == "" {
		return
	}

	r.mu.Lock()
	if view == r.last {
		r.mu.Unlock()
		return
	}
	r.last = view
	r.mu.Unlock()

	r.publish(view)
}

// close stops the publisher and waits for an in-flight snapshot, so the final
// tool result is always published after the last live update.
func (r *toolOutputStreamRelay) close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	started := r.started
	r.mu.Unlock()
	r.closeOnce.Do(func() { close(r.stopCh) })
	if started {
		<-r.done
	}
}

// liveToolOutputView keeps a live snapshot bounded to the newest runes. The
// collector already bounds the whole stream; this further trims what is sent
// on every update.
func liveToolOutputView(text string) string {
	if text == "" {
		return ""
	}
	if utf8.RuneCountInString(text) <= maxLiveToolOutputRunes {
		return text
	}
	tail := textutil.RuneSuffix(text, maxLiveToolOutputRunes)
	if tail == "" {
		return ""
	}
	return "…\n" + strings.TrimRight(tail, "\n")
}
