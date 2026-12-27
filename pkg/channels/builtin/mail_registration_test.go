package builtin_test

import (
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	_ "github.com/afjcjsbx/picoclaw/pkg/channels/builtin"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func assertMailFactoryRegistration(t *testing.T, want bool) {
	t.Helper()

	cfg := config.DefaultConfig()
	bc := &config.Channel{
		Enabled:   true,
		Type:      config.ChannelMail,
		AllowFrom: config.FlexibleStringSlice{"*"},
	}
	bc.SetName(config.ChannelMail)
	bc.Settings = config.RawNode(
		`{"imap_host":"127.0.0.1","smtp_host":"127.0.0.1","username":"bot@example.com"}`,
	)
	cfg.Channels = config.ChannelsConfig{config.ChannelMail: bc}

	m, err := channels.NewManager(cfg, bus.NewMessageBus(), nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	_, got := m.GetChannel(config.ChannelMail)
	if got != want {
		t.Fatalf("mail factory registered = %v, want %v", got, want)
	}
}
