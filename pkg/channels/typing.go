package channels

import (
	"context"
	"sync"
	"time"
)

// RunTyping sends an immediate typing signal then repeats every interval until stopped.
// If maxDuration > 0, the loop also exits after that duration.
// The returned stop function is idempotent.
func RunTyping(ctx context.Context, interval, maxDuration time.Duration, send func(context.Context)) func() {
	typingCtx, cancel := context.WithCancel(ctx)
	var once sync.Once
	stop := func() {
		once.Do(cancel)
	}
	go func() {
		defer cancel()

		runCtx := typingCtx
		var maxCancel context.CancelFunc
		if maxDuration > 0 {
			runCtx, maxCancel = context.WithTimeout(typingCtx, maxDuration)
			defer maxCancel()
		}

		send(runCtx)

		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				send(runCtx)
			}
		}
	}()
	return stop
}
