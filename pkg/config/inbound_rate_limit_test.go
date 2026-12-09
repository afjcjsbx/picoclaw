package config

import (
	"encoding/json"
	"testing"

	"github.com/caarlos0/env/v11"
)

func TestInboundRateLimitConfigDefaults(t *testing.T) {
	cfg := InboundRateLimitConfig{}
	perMinute, burst := cfg.Effective()
	if perMinute != DefaultInboundRateLimitPerMinute || burst != DefaultInboundRateLimitBurst {
		t.Fatalf("Effective() = %d/%d, want %d/%d",
			perMinute, burst,
			DefaultInboundRateLimitPerMinute,
			DefaultInboundRateLimitBurst,
		)
	}
	if DefaultInboundRateLimitPerMinute != 2 || DefaultInboundRateLimitBurst != 2 {
		t.Fatalf("defaults = %d/%d, want 2/2",
			DefaultInboundRateLimitPerMinute,
			DefaultInboundRateLimitBurst,
		)
	}
}

func TestInboundRateLimitConfigEffectiveKeepsExplicitValues(t *testing.T) {
	cfg := InboundRateLimitConfig{MessagesPerMinute: 30, Burst: 7}
	perMinute, burst := cfg.Effective()
	if perMinute != 30 || burst != 7 {
		t.Fatalf("Effective() = %d/%d, want 30/7", perMinute, burst)
	}
}

func TestInboundRateLimitConfigValidate(t *testing.T) {
	for _, tt := range []struct {
		name    string
		cfg     InboundRateLimitConfig
		wantErr bool
	}{
		{"zero defaults", InboundRateLimitConfig{}, false},
		{"negative rate", InboundRateLimitConfig{MessagesPerMinute: -1}, true},
		{"negative burst", InboundRateLimitConfig{Burst: -1}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestChannelInboundRateLimitJSONRoundTrip(t *testing.T) {
	raw := `{
		"enabled": true,
		"type": "telegram",
		"inbound_rate_limit": {
			"enabled": true,
			"messages_per_minute": 12,
			"burst": 4
		}
	}`
	var ch Channel
	if err := json.Unmarshal([]byte(raw), &ch); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got := ch.InboundRateLimit; got != (InboundRateLimitConfig{
		Enabled:           true,
		MessagesPerMinute: 12,
		Burst:             4,
	}) {
		t.Fatalf("InboundRateLimit = %+v", got)
	}

	data, err := json.Marshal(&ch)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("Unmarshal marshaled: %v", err)
	}
	if _, ok := decoded["inbound_rate_limit"]; !ok {
		t.Fatalf("marshaled channel missing inbound_rate_limit: %s", data)
	}
}

func TestChannelInboundRateLimitOmittedWhenUnset(t *testing.T) {
	data, err := json.Marshal(&Channel{Enabled: true, Type: ChannelTelegram})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("Unmarshal marshaled: %v", err)
	}
	if _, ok := decoded["inbound_rate_limit"]; ok {
		t.Fatalf("unset inbound_rate_limit was serialized: %s", data)
	}
}

func TestInitChannelListRejectsNegativeInboundRateLimit(t *testing.T) {
	channels := ChannelsConfig{
		"telegram": {
			Enabled: true,
			Type:    ChannelTelegram,
			InboundRateLimit: InboundRateLimitConfig{
				Enabled:           true,
				MessagesPerMinute: -1,
			},
		},
	}
	if err := InitChannelList(channels); err == nil {
		t.Fatal("InitChannelList accepted a negative inbound rate limit")
	}
}

func TestAgentDefaultsDailyTokenBudgetsFromEnv(t *testing.T) {
	t.Setenv("PICOCLAW_AGENTS_DEFAULTS_DAILY_SESSION_TOKEN_BUDGET", "1000")
	t.Setenv("PICOCLAW_AGENTS_DEFAULTS_DAILY_SENDER_TOKEN_BUDGET", "5000")

	var defaults AgentDefaults
	if err := env.Parse(&defaults); err != nil {
		t.Fatalf("env.Parse: %v", err)
	}
	if defaults.DailySessionTokenBudget != 1000 {
		t.Fatalf("DailySessionTokenBudget = %d, want 1000", defaults.DailySessionTokenBudget)
	}
	if defaults.DailySenderTokenBudget != 5000 {
		t.Fatalf("DailySenderTokenBudget = %d, want 5000", defaults.DailySenderTokenBudget)
	}
}

func TestValidateTokenBudgets(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Agents.Defaults.DailySessionTokenBudget = -1
	if err := cfg.ValidateTokenBudgets(); err == nil {
		t.Fatal("negative session budget accepted")
	}

	cfg = DefaultConfig()
	cfg.Agents.Defaults.DailySenderTokenBudget = -1
	if err := cfg.ValidateTokenBudgets(); err == nil {
		t.Fatal("negative sender budget accepted")
	}

	cfg = DefaultConfig()
	cfg.Agents.Defaults.DailySessionTokenBudget = 1000
	cfg.Agents.Defaults.DailySenderTokenBudget = 5000
	if err := cfg.ValidateTokenBudgets(); err != nil {
		t.Fatalf("ValidateTokenBudgets: %v", err)
	}
}
