package cliprovider

import (
	"os"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/isolation"
)

func TestMain(m *testing.M) {
	cfg := config.DefaultConfig()
	cfg.Isolation.Enabled = false
	isolation.Configure(cfg)
	os.Exit(m.Run())
}
