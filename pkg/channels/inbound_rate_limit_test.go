package channels

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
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

func TestInboundRateLimitExemptClassification(t *testing.T) {
	token := strings.Repeat("a", execApprovalTokenHexLen)

	for _, tt := range []struct {
		content string
		want    bool
	}{
		{"/stop", true},
		{"!stop", true},
		{"/stop@picoclaw_bot", true},
		{"approve " + token, true},
		{"deny " + token, true},
		{"/approve " + token, true},
		{"/deny " + token, true},
		{"@picoclaw_bot approve " + token, true},
		{"approve " + strings.Repeat("a", execApprovalTokenHexLen-1), false},
		{"approve " + strings.Repeat("z", execApprovalTokenHexLen), false},
		{"approve", false},
		{"deny", false},
		{"hello", false},
		{"/stopwatch", false},
	} {
		if got := inboundRateLimitExempt(tt.content); got != tt.want {
			t.Errorf("inboundRateLimitExempt(%q) = %v, want %v", tt.content, got, tt.want)
		}
	}
}

func TestHandleInboundContextExemptsControlPlaneMessages(t *testing.T) {
	msgBus := bus.NewMessageBus()
	defer msgBus.Close()

	ch := NewBaseChannel("telegram", nil, msgBus, nil)
	ch.SetInboundRateLimit(config.InboundRateLimitConfig{
		Enabled:           true,
		MessagesPerMinute: 1,
		Burst:             1,
	})

	sender := bus.SenderInfo{Platform: "telegram", PlatformID: "1", CanonicalID: "telegram:1"}
	send := func(content string) {
		if err := ch.HandleInboundContext(
			context.Background(), "chat-1", content, nil,
			bus.InboundContext{Channel: "telegram", ChatID: "chat-1", SenderID: "telegram:1"},
			sender,
		); err != nil {
			t.Fatalf("HandleInboundContext(%q): %v", content, err)
		}
	}

	// The first message consumes the only token; control-plane messages must
	// still reach the agent.
	send("hello")
	send("/stop")
	send("approve " + strings.Repeat("a", execApprovalTokenHexLen))

	for i := 0; i < 3; i++ {
		select {
		case <-msgBus.InboundChan():
		case <-time.After(time.Second):
			t.Fatalf("received %d messages, want 3", i)
		}
	}
}

func TestHandleInboundContextStillLimitsBareApprovalWord(t *testing.T) {
	msgBus := bus.NewMessageBus()
	defer msgBus.Close()

	ch := NewBaseChannel("telegram", nil, msgBus, nil)
	ch.SetInboundRateLimit(config.InboundRateLimitConfig{
		Enabled:           true,
		MessagesPerMinute: 1,
		Burst:             1,
	})

	sender := bus.SenderInfo{Platform: "telegram", PlatformID: "1", CanonicalID: "telegram:1"}
	for _, content := range []string{"hello", "approve"} {
		if err := ch.HandleInboundContext(
			context.Background(), "chat-1", content, nil,
			bus.InboundContext{Channel: "telegram", ChatID: "chat-1", SenderID: "telegram:1"},
			sender,
		); err != nil {
			t.Fatalf("HandleInboundContext(%q): %v", content, err)
		}
	}

	select {
	case msg := <-msgBus.InboundChan():
		if msg.Content != "hello" {
			t.Fatalf("published %q, want only the first message", msg.Content)
		}
	case <-time.After(time.Second):
		t.Fatal("first message was not published")
	}
	select {
	case msg := <-msgBus.InboundChan():
		t.Fatalf("bare approval word was published despite the limit: %+v", msg)
	default:
	}
}
