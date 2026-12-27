package wsutil

import (
	"context"
	"math/rand"
	"time"
)

const (
	defaultBackoffFactor = 2.0
	defaultBackoffJitter = 0.2
)

// Backoff generates exponential retry delays with optional jitter. It is not
// safe for concurrent use.
type Backoff struct {
	// Initial is the first delay. It is also the delay after Reset.
	Initial time.Duration
	// Max caps every generated delay. Zero means no cap.
	Max time.Duration
	// Factor multiplies the current delay after each Next call. Values <= 1
	// fall back to 2.
	Factor float64
	// Jitter randomizes each delay by +/- this fraction (0.2 = +/-20%).
	Jitter float64

	current time.Duration
}

// NewBackoff returns a Backoff with a factor of 2 and 20% jitter.
func NewBackoff(initial, maxDelay time.Duration) *Backoff {
	return &Backoff{
		Initial: initial,
		Max:     maxDelay,
		Factor:  defaultBackoffFactor,
		Jitter:  defaultBackoffJitter,
	}
}

// Next returns the next delay and advances the sequence.
func (b *Backoff) Next() time.Duration {
	if b.Initial <= 0 {
		return 0
	}
	if b.current <= 0 {
		b.current = b.Initial
	}

	delay := b.current
	factor := b.Factor
	if factor <= 1 {
		factor = defaultBackoffFactor
	}

	next := time.Duration(float64(delay) * factor)
	if b.Max > 0 && next > b.Max {
		next = b.Max
	}
	b.current = next

	return jitter(delay, b.Jitter)
}

// Reset restarts the sequence from Initial.
func (b *Backoff) Reset() {
	b.current = 0
}

// Wait sleeps for the next delay and reports whether the wait completed
// before ctx was canceled.
func (b *Backoff) Wait(ctx context.Context) bool {
	return Wait(ctx, b.Next())
}

// Wait sleeps for delay and reports whether the wait completed before ctx was
// canceled.
func Wait(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		select {
		case <-ctx.Done():
			return false
		default:
			return true
		}
	}

	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func jitter(delay time.Duration, fraction float64) time.Duration {
	if delay <= 0 || fraction <= 0 {
		return delay
	}
	if fraction > 1 {
		fraction = 1
	}
	delta := float64(delay) * fraction
	return time.Duration(float64(delay) + (rand.Float64()*2-1)*delta)
}
