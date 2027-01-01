package config

import (
	"testing"

	"github.com/caarlos0/env/v11"
)

func TestReadFileToolConfigEnvOverrides(t *testing.T) {
	cfg := DefaultConfig()
	t.Setenv("PICOCLAW_TOOLS_READ_FILE_ENABLED", "false")
	t.Setenv("PICOCLAW_TOOLS_READ_FILE_MODE", "lines")
	t.Setenv("PICOCLAW_TOOLS_READ_FILE_MAX_READ_FILE_SIZE", "12345")
	t.Setenv("PICOCLAW_TOOLS_READ_FILE_MAX_LINES", "321")
	t.Setenv("PICOCLAW_TOOLS_READ_FILE_MAX_LINE_LENGTH", "456")

	if err := env.Parse(cfg); err != nil {
		t.Fatalf("env.Parse: %v", err)
	}
	if cfg.Tools.ReadFile.Enabled {
		t.Fatal("PICOCLAW_TOOLS_READ_FILE_ENABLED=false was ignored")
	}
	if cfg.Tools.IsToolEnabled("read_file") {
		t.Fatal("read_file must be disabled by the environment override")
	}
	if cfg.Tools.ReadFile.Mode != "lines" {
		t.Fatalf("mode = %q, want lines", cfg.Tools.ReadFile.Mode)
	}
	if cfg.Tools.ReadFile.MaxReadFileSize != 12345 {
		t.Fatalf("max_read_file_size = %d, want 12345", cfg.Tools.ReadFile.MaxReadFileSize)
	}
	if cfg.Tools.ReadFile.MaxLines != 321 {
		t.Fatalf("max_lines = %d, want 321", cfg.Tools.ReadFile.MaxLines)
	}
	if cfg.Tools.ReadFile.MaxLineLength != 456 {
		t.Fatalf("max_line_length = %d, want 456", cfg.Tools.ReadFile.MaxLineLength)
	}
}
