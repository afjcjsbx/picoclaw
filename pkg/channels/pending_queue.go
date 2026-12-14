// PicoClaw - Ultra-lightweight personal AI agent
// Inspired by and based on nanobot: https://github.com/HKUDS/nanobot
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package channels

import (
	"context"
	"errors"
	"sync"
)

var (
	// errPendingQueueClosed reports that the owning worker is shutting down.
	errPendingQueueClosed = errors.New("channel worker is stopping")

	// errPendingQueueFull reports that a per-destination pending queue reached
	// its capacity. Callers must drop the message instead of blocking the shared
	// outbound dispatcher.
	errPendingQueueFull = errors.New("channel pending queue is full")
)

// pendingQueue is a bounded FIFO buffer between the shared outbound dispatcher
// and a per-channel worker. Pushing never blocks, so a saturated destination
// cannot delay messages for unrelated channels.
type pendingQueue[T any] struct {
	mu     sync.Mutex
	items  []T
	limit  int
	closed bool
	notify chan struct{}
}

func newPendingQueue[T any](limit int) *pendingQueue[T] {
	return &pendingQueue[T]{
		limit:  limit,
		notify: make(chan struct{}, 1),
	}
}

// push appends msg to the queue without blocking. It returns full if the
// capacity has been reached and closed while the worker is shutting down.
func (q *pendingQueue[T]) push(msg T) error {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return errPendingQueueClosed
	}
	if q.limit > 0 && len(q.items) >= q.limit {
		q.mu.Unlock()
		return errPendingQueueFull
	}
	q.items = append(q.items, msg)
	q.mu.Unlock()

	q.signal()
	return nil
}

// popWait returns the oldest queued message, waiting until one is available,
// stop is closed, or ctx ends. It returns false when the queue is closed or
// canceled.
func (q *pendingQueue[T]) popWait(stop <-chan struct{}, done <-chan struct{}) (T, bool) {
	var zero T
	for {
		select {
		case <-stop:
			return zero, false
		case <-done:
			return zero, false
		default:
		}

		q.mu.Lock()
		if len(q.items) > 0 {
			msg := q.items[0]
			q.items[0] = zero
			q.items = q.items[1:]
			if len(q.items) == 0 {
				q.items = nil
			}
			q.mu.Unlock()
			return msg, true
		}
		closed := q.closed
		q.mu.Unlock()
		if closed {
			return zero, false
		}

		select {
		case <-q.notify:
		case <-stop:
			return zero, false
		case <-done:
			return zero, false
		}
	}
}

// close marks the queue closed, removes any pending items, and returns them so
// the caller can report every discarded message.
func (q *pendingQueue[T]) close() []T {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return nil
	}
	q.closed = true
	discarded := q.items
	q.items = nil
	q.mu.Unlock()
	q.signal()
	return discarded
}

func (q *pendingQueue[T]) signal() {
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

// pumpPendingQueue moves messages from a per-channel pending queue into the
// worker's send queue. It may block on out, but only for its own channel. Any
// message already popped from the queue when the pump stops is passed to
// onDrop so the caller can report the discard.
func pumpPendingQueue[M any](
	ctx context.Context,
	q *pendingQueue[M],
	out chan<- M,
	stop <-chan struct{},
	onDrop func(M, error),
) {
	for {
		msg, ok := q.popWait(stop, ctx.Done())
		if !ok {
			return
		}

		select {
		case out <- msg:
		case <-stop:
			if onDrop != nil {
				onDrop(msg, errPendingQueueClosed)
			}
			return
		case <-ctx.Done():
			if onDrop != nil {
				onDrop(msg, errPendingQueueClosed)
			}
			return
		}
	}
}
