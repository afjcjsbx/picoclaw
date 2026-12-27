package channels

import (
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestManagerInjectsInboundRateLimit(t *testing.T) {
	const typ = "registry_test_inbound_rate_limit"
	RegisterSafeFactory(typ, newRegTestChannel)

	t.Run("enabled", func(t *testing.T) {
		cfg := makeRegTestConfig(t, typ, &regTestSettings{})
		cfg.Channels[typ].InboundRateLimit = config.InboundRateLimitConfig{
			Enabled:           true,
			MessagesPerMinute: 2,
			Burst:             2,
		}

		m, err := NewManager(cfg, bus.NewMessageBus(), nil)
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		ch, ok := m.channels[typ].(*regTestChannel)
		if !ok {
			t.Fatalf("channel type = %T, want *regTestChannel", m.channels[typ])
		}
		if ch.inboundRateLimiter == nil {
			t.Fatal("inbound rate limiter was not injected")
		}
		if ch.inboundRateLimiter.perMinute != 2 || ch.inboundRateLimiter.burst != 2 {
			t.Fatalf("limiter = %d/%d, want 2/2",
				ch.inboundRateLimiter.perMinute,
				ch.inboundRateLimiter.burst,
			)
		}
		if ch.inboundRateLimitObserver == nil {
			t.Fatal("inbound rate limit observer was not injected")
		}
	})

	t.Run("disabled", func(t *testing.T) {
		cfg := makeRegTestConfig(t, typ, &regTestSettings{})
		m, err := NewManager(cfg, bus.NewMessageBus(), nil)
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		ch, ok := m.channels[typ].(*regTestChannel)
		if !ok {
			t.Fatalf("channel type = %T, want *regTestChannel", m.channels[typ])
		}
		if ch.inboundRateLimiter != nil {
			t.Fatal("disabled rate limit injected a limiter")
		}
	})
}
