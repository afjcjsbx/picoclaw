package channels

import (
	"context"
	"testing"
	"time"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/config"
)

func TestInboundRateLimiterBurstAndRefill(t *testing.T) {
	limiter := newInboundRateLimiter(2, 2)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	limiter.now = func() time.Time { return now }

	if !limiter.allow("telegram:1") {
		t.Fatal("first message should pass")
	}
	if !limiter.allow("telegram:1") {
		t.Fatal("second message should pass")
	}
	if limiter.allow("telegram:1") {
		t.Fatal("third message should be rate limited")
	}

	now = now.Add(30 * time.Second)
	if !limiter.allow("telegram:1") {
		t.Fatal("message after refill interval should pass")
	}
}

func TestInboundRateLimiterIsolatesSenders(t *testing.T) {
	limiter := newInboundRateLimiter(2, 1)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	limiter.now = func() time.Time { return now }

	if !limiter.allow("sender-a") {
		t.Fatal("sender-a first message should pass")
	}
	if limiter.allow("sender-a") {
		t.Fatal("sender-a second message should be limited")
	}
	if !limiter.allow("sender-b") {
		t.Fatal("sender-b must not be affected by sender-a")
	}
}

func TestInboundRateLimiterAllowsEmptySender(t *testing.T) {
	limiter := newInboundRateLimiter(1, 1)
	if !limiter.allow("") {
		t.Fatal("empty sender must not be limited")
	}
}

func TestInboundRateLimitDefaults(t *testing.T) {
	msgBus := bus.NewMessageBus()
	defer msgBus.Close()

	ch := NewBaseChannel("telegram", nil, msgBus, nil)
	ch.SetInboundRateLimit(config.InboundRateLimitConfig{Enabled: true})
	if ch.inboundRateLimiter == nil {
		t.Fatal("limiter was not created")
	}
	if ch.inboundRateLimiter.perMinute != 2 || ch.inboundRateLimiter.burst != 2 {
		t.Fatalf("default limiter = %d/%d, want 2/2",
			ch.inboundRateLimiter.perMinute,
			ch.inboundRateLimiter.burst,
		)
	}
}

func TestHandleInboundContextDropsRateLimitedSender(t *testing.T) {
	msgBus := bus.NewMessageBus()
	defer msgBus.Close()

	ch := NewBaseChannel("telegram", nil, msgBus, nil)
	ch.SetInboundRateLimit(config.InboundRateLimitConfig{
		Enabled:           true,
		MessagesPerMinute: 2,
		Burst:             2,
	})

	sender := bus.SenderInfo{Platform: "telegram", PlatformID: "1", CanonicalID: "telegram:1"}
	for i := 0; i < 2; i++ {
		if err := ch.HandleInboundContext(
			context.Background(), "chat-1", "hello", nil,
			bus.InboundContext{Channel: "telegram", ChatID: "chat-1", SenderID: "telegram:1"},
			sender,
		); err != nil {
			t.Fatalf("message %d: %v", i+1, err)
		}
	}

	var seen int
	for seen < 2 {
		select {
		case <-msgBus.InboundChan():
			seen++
		case <-time.After(time.Second):
			t.Fatalf("received %d messages, want 2", seen)
		}
	}

	if err := ch.HandleInboundContext(
		context.Background(), "chat-1", "third", nil,
		bus.InboundContext{Channel: "telegram", ChatID: "chat-1", SenderID: "telegram:1"},
		sender,
	); err != nil {
		t.Fatalf("third message returned error: %v", err)
	}

	select {
	case msg := <-msgBus.InboundChan():
		t.Fatalf("rate limited message was published: %+v", msg)
	default:
	}
}

func TestHandleInboundContextNotifiesRateLimitObserver(t *testing.T) {
	msgBus := bus.NewMessageBus()
	defer msgBus.Close()

	ch := NewBaseChannel("telegram", nil, msgBus, nil)
	ch.SetInboundRateLimit(config.InboundRateLimitConfig{
		Enabled:           true,
		MessagesPerMinute: 1,
		Burst:             1,
	})

	var observed []string
	ch.SetInboundRateLimitObserver(func(senderID string) {
		observed = append(observed, senderID)
	})

	sender := bus.SenderInfo{Platform: "telegram", PlatformID: "1", CanonicalID: "telegram:1"}
	for i := 0; i < 2; i++ {
		_ = ch.HandleInboundContext(
			context.Background(), "chat-1", "hello", nil,
			bus.InboundContext{Channel: "telegram", ChatID: "chat-1", SenderID: "telegram:1"},
			sender,
		)
	}

	if len(observed) != 1 || observed[0] != "telegram:1" {
		t.Fatalf("observer calls = %v, want [telegram:1]", observed)
	}
}

func TestHandleInboundContextRateLimitDisabledByDefault(t *testing.T) {
	msgBus := bus.NewMessageBus()
	defer msgBus.Close()

	ch := NewBaseChannel("telegram", nil, msgBus, nil)
	sender := bus.SenderInfo{Platform: "telegram", PlatformID: "1", CanonicalID: "telegram:1"}
	for i := 0; i < 3; i++ {
		if err := ch.HandleInboundContext(
			context.Background(), "chat-1", "hello", nil,
			bus.InboundContext{Channel: "telegram", ChatID: "chat-1", SenderID: "telegram:1"},
			sender,
		); err != nil {
			t.Fatalf("message %d: %v", i+1, err)
		}
	}

	for i := 0; i < 3; i++ {
		select {
		case <-msgBus.InboundChan():
		case <-time.After(time.Second):
			t.Fatalf("received %d messages, want 3", i)
		}
	}
}
