// PicoClaw - Ultra-lightweight personal AI agent
// Inspired by and based on nanobot: https://github.com/HKUDS/nanobot
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package channels

import (
	"errors"
	"testing"
	"time"
)

func TestPendingQueueFIFOAndCapacity(t *testing.T) {
	q := newPendingQueue[int](2)

	if err := q.push(1); err != nil {
		t.Fatalf("push(1) error = %v", err)
	}
	if err := q.push(2); err != nil {
		t.Fatalf("push(2) error = %v", err)
	}
	if err := q.push(3); !errors.Is(err, errPendingQueueFull) {
		t.Fatalf("push(3) error = %v, want errPendingQueueFull", err)
	}

	for _, want := range []int{1, 2} {
		got, ok := q.popWait(nil, nil)
		if !ok || got != want {
			t.Fatalf("popWait() = (%d, %v), want (%d, true)", got, ok, want)
		}
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		q.close()
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("close did not return")
	}

	if err := q.push(4); !errors.Is(err, errPendingQueueClosed) {
		t.Fatalf("push after close error = %v, want errPendingQueueClosed", err)
	}
	if _, ok := q.popWait(nil, nil); ok {
		t.Fatal("popWait() on closed queue returned a message")
	}
}

func TestPendingQueuePopWaitExitsOnStop(t *testing.T) {
	q := newPendingQueue[int](1)
	stop := make(chan struct{})

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, ok := q.popWait(stop, nil); ok {
			t.Error("popWait() returned a message after stop")
		}
	}()

	close(stop)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("popWait did not exit after stop closed")
	}
}
