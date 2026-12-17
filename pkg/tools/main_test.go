package tools

import (
	"os"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/isolation"
)

// disableIsolationForTests restores the unisolated baseline used by tests that
// exercise shell/tool behavior rather than the isolation runtime itself.
func disableIsolationForTests() {
	cfg := config.DefaultConfig()
	cfg.Isolation.Enabled = false
	isolation.Configure(cfg)
}

func TestMain(m *testing.M) {
	disableIsolationForTests()
	os.Exit(m.Run())
}
