package channels

import (
	"context"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

// regTestChannel is a minimal Channel for registry tests.
type regTestChannel struct {
	BaseChannel
}

func (c *regTestChannel) Send(_ context.Context, _ bus.OutboundMessage) ([]string, error) {
	return nil, nil
}
func (c *regTestChannel) Start(_ context.Context) error { return nil }
func (c *regTestChannel) Stop(_ context.Context) error  { return nil }

// regTestSettings is a fake settings type.
type regTestSettings struct{ Value string }

func newRegTestChannel(bc *config.Channel, _ *regTestSettings, b *bus.MessageBus) (*regTestChannel, error) {
	return &regTestChannel{BaseChannel: *NewBaseChannel("regtest", nil, b, bc.AllowFrom)}, nil
}

func makeRegTestConfig(t *testing.T, typ string, settings any) *config.Config {
	t.Helper()
	cfg := config.DefaultConfig()
	bc := &config.Channel{Enabled: true}
	bc.SetName(typ)
	if settings != nil {
		if err := bc.Decode(settings); err != nil {
			t.Fatalf("Decode: %v", err)
		}
	}
	cfg.Channels = config.ChannelsConfig{typ: bc}
	return cfg
}

func TestRegisterSafeFactory_Success(t *testing.T) {
	const typ = "registry_test_rsf_ok"
	RegisterSafeFactory(typ, newRegTestChannel)

	f, ok := getFactory(typ)
	if !ok {
		t.Fatal("factory not registered")
	}
	cfg := makeRegTestConfig(t, typ, &regTestSettings{Value: "hi"})
	ch, err := f(typ, typ, cfg, bus.NewMessageBus())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ch == nil {
		t.Fatal("expected non-nil channel")
	}
}

func TestRegisterSafeFactory_ConfigNotFound(t *testing.T) {
	const typ = "registry_test_rsf_missing"
	RegisterSafeFactory(typ, newRegTestChannel)

	f, _ := getFactory(typ)
	_, err := f(typ, typ, config.DefaultConfig(), bus.NewMessageBus())
	if err == nil {
		t.Fatal("expected error for missing config")
	}
}

func TestRegisterSafeFactory_TypeMismatch(t *testing.T) {
	const typ = "registry_test_rsf_mismatch"
	type otherSettings struct{ X int }
	RegisterSafeFactory(typ, newRegTestChannel) // expects *regTestSettings

	f, _ := getFactory(typ)
	cfg := makeRegTestConfig(t, typ, &otherSettings{X: 1})
	_, err := f(typ, typ, cfg, bus.NewMessageBus())
	if err == nil {
		t.Fatal("expected type-mismatch error")
	}
}

func TestRegisterSafeFactoryFull_PassesConfig(t *testing.T) {
	const typ = "registry_test_rsff_ok"
	var gotWorkspace string

	RegisterSafeFactoryFull(
		typ,
		func(fullCfg *config.Config, bc *config.Channel, s *regTestSettings, b *bus.MessageBus) (*regTestChannel, error) {
			gotWorkspace = fullCfg.WorkspacePath()
			return newRegTestChannel(bc, s, b)
		},
	)

	f, ok := getFactory(typ)
	if !ok {
		t.Fatal("factory not registered")
	}
	cfg := makeRegTestConfig(t, typ, &regTestSettings{})
	ch, err := f(typ, typ, cfg, bus.NewMessageBus())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ch == nil {
		t.Fatal("expected non-nil channel")
	}
	if gotWorkspace == "" {
		t.Error("expected non-empty workspace path from full config")
	}
}

func TestRegisterSafeFactoryFull_ConfigNotFound(t *testing.T) {
	const typ = "registry_test_rsff_missing"
	RegisterSafeFactoryFull(
		typ,
		func(_ *config.Config, bc *config.Channel, _ *regTestSettings, b *bus.MessageBus) (*regTestChannel, error) {
			return newRegTestChannel(bc, nil, b)
		},
	)
	f, _ := getFactory(typ)
	_, err := f(typ, typ, config.DefaultConfig(), bus.NewMessageBus())
	if err == nil {
		t.Fatal("expected error for missing config")
	}
}
