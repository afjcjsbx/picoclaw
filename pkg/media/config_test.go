package media

import (
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestCleanerConfigFromConfig(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.MediaCleanup.Enabled = true
	cfg.Tools.MediaCleanup.MaxAge = 12
	cfg.Tools.MediaCleanup.Interval = 3

	got := CleanerConfigFromConfig(cfg)
	want := MediaCleanerConfig{
		Enabled:  true,
		MaxAge:   12 * time.Minute,
		Interval: 3 * time.Minute,
	}
	if got != want {
		t.Fatalf("CleanerConfigFromConfig() = %+v, want %+v", got, want)
	}
}

func TestCleanerConfigFromConfigLowPowerScalesInterval(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.MediaCleanup.Enabled = true
	cfg.Tools.MediaCleanup.Interval = 2
	cfg.Power.LowPower = true
	cfg.Power.PollIntervalMultiplier = 7

	got := CleanerConfigFromConfig(cfg)
	if got.Interval != 14*time.Minute {
		t.Fatalf("Interval = %v, want %v", got.Interval, 14*time.Minute)
	}
	if got.MaxAge != time.Duration(cfg.Tools.MediaCleanup.MaxAge)*time.Minute {
		t.Fatalf("MaxAge = %v, want %v", got.MaxAge, time.Duration(cfg.Tools.MediaCleanup.MaxAge)*time.Minute)
	}
}
