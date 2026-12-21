package internal

import (
	"os"
	"path/filepath"

	"github.com/afjcjsbx/picoclaw/pkg"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

const Logo = pkg.Logo

// GetPicoclawHome returns the picoclaw home directory.
// Priority: $PICOCLAW_HOME > ~/.picoclaw
func GetPicoclawHome() string {
	return config.GetHome()
}

func GetConfigPath() string {
	if configPath := os.Getenv(config.EnvConfig); configPath != "" {
		return configPath
	}
	return filepath.Join(GetPicoclawHome(), "config.json")
}

func LoadConfig() (*config.Config, error) {
	configPath := GetConfigPath()
	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		return nil, err
	}
	if syncErr := config.SyncBuildInfo(configPath); syncErr != nil {
		logger.WarnF(
			"Failed to refresh build_info in config file: "+syncErr.Error(),
			map[string]any{"path": configPath},
		)
	}
	logger.SetLevelFromString(cfg.Gateway.LogLevel)
	return cfg, nil
}
