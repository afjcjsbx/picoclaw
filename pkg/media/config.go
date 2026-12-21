package media

import (
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

// CleanerConfigFromConfig derives the background cleaner settings from the
// application config, scaling the interval for low-power operation.
func CleanerConfigFromConfig(cfg *config.Config) MediaCleanerConfig {
	return MediaCleanerConfig{
		Enabled:  cfg.Tools.MediaCleanup.Enabled,
		MaxAge:   time.Duration(cfg.Tools.MediaCleanup.MaxAge) * time.Minute,
		Interval: cfg.Power.ScalePollInterval(time.Duration(cfg.Tools.MediaCleanup.Interval) * time.Minute),
	}
}

// NewFileMediaStoreFromConfig creates a FileMediaStore configured from cfg.
// Callers are responsible for starting and stopping the background cleaner.
func NewFileMediaStoreFromConfig(cfg *config.Config) *FileMediaStore {
	return NewFileMediaStoreWithCleanup(CleanerConfigFromConfig(cfg))
}
