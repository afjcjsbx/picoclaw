package channels

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunTyping(t *testing.T) {
	t.Run("immediate_send", func(t *testing.T) {
		var count atomic.Int32
		stop := RunTyping(context.Background(), time.Hour, 0, func(context.Context) {
			count.Add(1)
		})
		time.Sleep(20 * time.Millisecond)
		stop()
		if count.Load() == 0 {
			t.Fatal("want immediate send, got none")
		}
	})

	t.Run("interval", func(t *testing.T) {
		var count atomic.Int32
		stop := RunTyping(context.Background(), 20*time.Millisecond, 0, func(context.Context) {
			count.Add(1)
		})
		time.Sleep(100 * time.Millisecond)
		stop()
		if n := count.Load(); n < 3 {
			t.Fatalf("want >=3 sends (immediate + >=2 ticks), got %d", n)
		}
	})

	t.Run("max_duration", func(t *testing.T) {
		var count atomic.Int32
		stop := RunTyping(context.Background(), 10*time.Millisecond, 40*time.Millisecond, func(context.Context) {
			count.Add(1)
		})
		// Wait well past maxDuration
		time.Sleep(150 * time.Millisecond)
		stop()
		n1 := count.Load()
		if n1 < 1 {
			t.Fatal("want at least 1 send, got 0")
		}
		// Verify no more sends occur after max_duration has elapsed
		time.Sleep(50 * time.Millisecond)
		if n2 := count.Load(); n2 != n1 {
			t.Fatalf("want no sends after max_duration, got %d extra", n2-n1)
		}
	})

	t.Run("stop_idempotent", func(t *testing.T) {
		stop := RunTyping(context.Background(), time.Hour, 0, func(context.Context) {})
		stop()
		stop()
		stop() // must not panic
	})
}
