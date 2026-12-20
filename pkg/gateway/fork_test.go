package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	proto "github.com/afjcjsbx/picoclaw/pkg/a2a"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/fork"
)

func TestApplyForkChildConfig(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()
	cfg.Gateway.Host = "0.0.0.0"
	cfg.Gateway.Port = 18790
	cfg.Gateway.HotReload = true
	cfg.Heartbeat.Enabled = true
	cfg.Devices.Enabled = true

	parentA2A := &config.A2ASettings{
		Host:          "0.0.0.0",
		Port:          9900,
		URL:           "https://parent.example",
		Name:          "Parent",
		Tokens:        config.SimpleSecureStrings("parent-token"),
		MaxConcurrent: 7,
		MaxTasks:      42,
	}
	bc := &config.Channel{Enabled: true, Type: config.ChannelA2A}
	require.NoError(t, bc.Decode(parentA2A))
	bc.SetName(config.ChannelA2A)
	cfg.Channels = config.ChannelsConfig{
		config.ChannelA2A:      bc,
		config.ChannelTelegram: {Enabled: true, Type: config.ChannelTelegram},
	}

	modelCount := len(cfg.ModelList)
	child := &fork.ChildOptions{
		ID:          "abc123",
		Name:        "worker",
		Description: "test child",
		Token:       "child-token",
		A2APort:     19900,
		GatewayPort: 19901,
	}
	require.NoError(t, applyForkChildConfig(cfg, child))

	// Only the child's A2A channel remains.
	require.Len(t, cfg.Channels, 1)
	childBC := cfg.Channels[config.ChannelA2A]
	require.NotNil(t, childBC)
	assert.True(t, childBC.Enabled)
	assert.Equal(t, config.ChannelA2A, childBC.Type)
	decoded, err := childBC.GetDecoded()
	require.NoError(t, err)
	settings, ok := decoded.(*config.A2ASettings)
	require.True(t, ok)
	assert.Equal(t, "127.0.0.1", settings.Host)
	assert.Equal(t, 19900, settings.Port)
	assert.Equal(t, "", settings.URL)
	assert.Equal(t, "worker", settings.Name)
	assert.Equal(t, "test child", settings.Description)
	assert.Equal(t, []string{"child-token"}, settings.Tokens.Values())
	// Parent tuning is preserved.
	assert.Equal(t, 7, settings.MaxConcurrent)
	assert.Equal(t, 42, settings.MaxTasks)

	// Gateway listener is isolated and hot reload is off; shared-workspace
	// background services are disabled.
	assert.Equal(t, "127.0.0.1", cfg.Gateway.Host)
	assert.Equal(t, 19901, cfg.Gateway.Port)
	assert.False(t, cfg.Gateway.HotReload)
	assert.False(t, cfg.Heartbeat.Enabled)
	assert.False(t, cfg.Devices.Enabled)
	// Everything else stays the same.
	assert.Len(t, cfg.ModelList, modelCount)
	assert.NotEmpty(t, cfg.Agents.Defaults.Workspace)
}

func freeGatewayPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestRunForkChildExposesA2AWithChildToken(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(home, "workspace")
	require.NoError(t, os.MkdirAll(workspace, 0o755))
	configPath := filepath.Join(home, "config.json")
	raw := map[string]any{
		"version": 3,
		"agents": map[string]any{
			"defaults": map[string]any{
				"workspace": workspace,
			},
		},
		"model_list":   []any{},
		"channel_list": map[string]any{},
	}
	data, err := json.Marshal(raw)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(configPath, data, 0o600))

	child := &fork.ChildOptions{
		ID:          "childtest",
		Name:        "worker",
		Description: "forked test child",
		Token:       "secret-token",
		A2APort:     freeGatewayPort(t),
		GatewayPort: freeGatewayPort(t),
	}

	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() {
		runErr <- RunWithOptions(ctx, false, home, configPath, true, RunOptions{ForkChild: child})
	}()

	baseURL := fmt.Sprintf("http://127.0.0.1:%d", child.A2APort)
	client := &proto.Client{}
	client.BaseURL = baseURL
	client.Token = child.Token

	require.Eventually(t, func() bool {
		card, err := client.Card(context.Background())
		return err == nil && card.Name == "worker"
	}, 10*time.Second, 100*time.Millisecond)

	card, cardErr := client.Card(context.Background())
	require.NoError(t, cardErr)
	assert.Equal(t, "worker", card.Name)
	assert.Equal(t, "forked test child", card.Description)
	require.Len(t, card.SupportedInterfaces, 1)
	assert.Equal(t, baseURL+proto.RPCPath, card.SupportedInterfaces[0].URL)
	assert.Contains(t, card.SecuritySchemes, "bearerAuth")

	// The generated token is accepted and a wrong token is refused.
	require.Eventually(t, func() bool {
		return client.Call(context.Background(), "ListTasks", map[string]any{}, nil) == nil
	}, 5*time.Second, 100*time.Millisecond)
	bad := &proto.Client{HTTP: &http.Client{Timeout: 2 * time.Second}, BaseURL: baseURL, Token: "wrong"}
	assert.Error(t, bad.Call(context.Background(), "ListTasks", map[string]any{}, nil))

	// No parent PID file is written and child logs go to the per-child dir.
	_, statErr := os.Stat(filepath.Join(home, ".picoclaw.pid"))
	assert.True(t, os.IsNotExist(statErr))
	_, logErr := os.Stat(filepath.Join(fork.RuntimeDir(home, child.ID), "gateway.log"))
	assert.NoError(t, logErr)

	cancel()
	select {
	case err := <-runErr:
		require.NoError(t, err)
	case <-time.After(15 * time.Second):
		t.Fatal("fork child gateway did not stop")
	}
}
