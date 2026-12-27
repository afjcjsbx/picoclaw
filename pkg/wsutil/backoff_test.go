package wsutil

import (
	"context"
	"testing"
	"time"
)

func TestBackoffSequence(t *testing.T) {
	backoff := NewBackoff(time.Second, 5*time.Second)
	backoff.Jitter = 0

	want := []time.Duration{
		time.Second,
		2 * time.Second,
		4 * time.Second,
		5 * time.Second,
		5 * time.Second,
	}
	for i, expected := range want {
		if got := backoff.Next(); got != expected {
			t.Fatalf("Next() call %d = %v, want %v", i+1, got, expected)
		}
	}

	backoff.Reset()
	if got := backoff.Next(); got != time.Second {
		t.Fatalf("Next() after Reset = %v, want 1s", got)
	}
}

func TestBackoffJitterBounds(t *testing.T) {
	backoff := NewBackoff(time.Second, time.Second)
	backoff.Jitter = 0.2

	for i := 0; i < 100; i++ {
		got := backoff.Next()
		if got < 800*time.Millisecond || got > 1200*time.Millisecond {
			t.Fatalf("Next() = %v outside +/-20%% jitter bounds", got)
		}
	}
}

func TestBackoffWithoutInitialDelay(t *testing.T) {
	backoff := NewBackoff(0, time.Minute)
	if got := backoff.Next(); got != 0 {
		t.Fatalf("Next() = %v, want 0", got)
	}
}

func TestBackoffWait(t *testing.T) {
	backoff := NewBackoff(time.Millisecond, time.Millisecond)
	backoff.Jitter = 0

	if !backoff.Wait(context.Background()) {
		t.Fatal("Wait() = false with active context")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if backoff.Wait(ctx) {
		t.Fatal("Wait() = true with canceled context")
	}
}

func TestWait(t *testing.T) {
	if !Wait(context.Background(), 0) {
		t.Fatal("Wait(0) = false with active context")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if Wait(ctx, 0) {
		t.Fatal("Wait(0) = true with canceled context")
	}
	if Wait(ctx, time.Hour) {
		t.Fatal("Wait(1h) = true with canceled context")
	}

	if !Wait(context.Background(), time.Millisecond) {
		t.Fatal("Wait(1ms) = false with active context")
	}
}
