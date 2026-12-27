package builtin_test

import (
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	_ "github.com/afjcjsbx/picoclaw/pkg/channels/builtin"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func assertVKFactoryRegistration(t *testing.T, want bool) {
	t.Helper()

	bc := &config.Channel{
		Enabled: true,
		Type:    config.ChannelVK,
	}
	if err := bc.Decode(config.VKSettings{
		Token:   *config.NewSecureString("test-token"),
		GroupID: 123456789,
	}); err != nil {
		t.Fatalf("Decode: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.Channels = config.ChannelsConfig{config.ChannelVK: bc}

	manager, err := channels.NewManager(cfg, bus.NewMessageBus(), nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	_, got := manager.GetChannel(config.ChannelVK)
	if got != want {
		t.Fatalf("vk factory registered = %v, want %v", got, want)
	}
}
