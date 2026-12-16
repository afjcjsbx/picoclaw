//go:build unix || windows

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/gatewayipc"
	"github.com/afjcjsbx/picoclaw/pkg/health"
	"github.com/afjcjsbx/picoclaw/pkg/pid"
)

func TestGatewayIPCStartsAndReloadsWithoutTCP(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "config.json")
	reservePort := func() int {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })
		return listener.Addr().(*net.TCPAddr).Port
	}
	cfg := gatewayTransportTestConfig(home)
	cfg.Gateway.Port = reservePort()
	cfg.Channels = config.ChannelsConfig{
		config.ChannelPico: {
			Type: config.ChannelPico, Enabled: true,
			Settings: config.RawNode(`{"token":"test-pico-token"}`),
		},
		config.ChannelA2A: {
			Type: config.ChannelA2A, Enabled: true,
			Settings: config.RawNode(fmt.Sprintf(`{"port":%d}`, reservePort())),
		},
	}
	require.NoError(t, config.SaveConfig(path, cfg))
	stop := startGatewayTransportTest(t, home, true)

	transport := gatewayipc.Transport(home)
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
	base := gatewayipc.BaseURL
	waitForGatewayReady(t, client, base)
	record := pid.ReadPidFileWithCheck(home)
	require.NotNil(t, record)
	require.Equal(t, pid.TransportIPC, record.Transport)
	require.NotEmpty(t, record.Token)
	raw, err := os.ReadFile(filepath.Join(home, ".picoclaw.pid"))
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &fields))
	require.NotContains(t, fields, "host")
	require.NotContains(t, fields, "port")

	resp := gatewayTransportRequest(t, client, base, http.MethodGet, "/health", "")
	var status health.StatusResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&status))
	_ = resp.Body.Close()
	require.Equal(t, record.PID, status.PID)
	require.Equal(t, http.StatusUnauthorized, gatewayStatus(t, client, base, http.MethodPost, "/reload", ""))
	require.Equal(t, http.StatusUnauthorized, gatewayStatus(t, client, base, http.MethodGet, "/reload/status", "wrong"))
	require.Equal(t, http.StatusUnauthorized, gatewayStatus(t, client, base, http.MethodGet, mcpStatusPath, "wrong"))
	require.Equal(t, http.StatusOK, gatewayStatus(t, client, base, http.MethodGet, mcpStatusPath, record.Token))
	require.Equal(t, http.StatusOK, gatewayStatus(t, client, base, http.MethodGet, "/.well-known/agent-card.json", ""))

	dialer := websocket.Dialer{NetDialContext: transport.DialContext, HandshakeTimeout: 2 * time.Second}
	wsURL := "ws" + strings.TrimPrefix(base, "http") + "/pico/ws"
	conn, wsResp, err := dialer.Dial(wsURL, http.Header{"Authorization": {"Bearer test-pico-token"}})
	if wsResp != nil {
		_ = wsResp.Body.Close()
	}
	require.NoError(t, err)
	require.NoError(t, conn.Close())

	require.NoError(t, os.WriteFile(path, []byte("{invalid-json"), 0o600))
	failure := reloadGatewayTransportTest(t, client, base, record.Token, 1)
	require.Contains(t, failure.LastError, "error loading config")
	require.Equal(t, http.StatusOK, gatewayStatus(t, client, base, http.MethodGet, "/.well-known/agent-card.json", ""))

	delete(cfg.Channels, config.ChannelA2A)
	cfg.Channels["side-camera"] = &config.Channel{
		Type: config.ChannelMaixCam, Enabled: true,
		Settings: config.RawNode(fmt.Sprintf(`{"host":"127.0.0.1","port":%d}`, reservePort())),
	}
	// A TCP-invalid port stays irrelevant to reload in IPC mode.
	cfg.Gateway.Port = 0
	require.NoError(t, config.SaveConfig(path, cfg))
	require.Empty(t, reloadGatewayTransportTest(t, client, base, record.Token, 2).LastError)
	require.Equal(t, record, pid.ReadPidFileWithCheck(home))
	require.Equal(
		t,
		http.StatusNotFound,
		gatewayStatus(t, client, base, http.MethodGet, "/.well-known/agent-card.json", ""),
	)

	cameraPath := "/_ipc/maixcam/side-camera"
	require.Equal(t, http.StatusUpgradeRequired, gatewayStatus(t, client, base, http.MethodGet, cameraPath, ""))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+cameraPath, nil)
	require.NoError(t, err)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "picoclaw-maixcam")
	upgraded, err := (&http.Client{Transport: transport}).Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = upgraded.Body.Close() })
	require.Equal(t, http.StatusSwitchingProtocols, upgraded.StatusCode)
	stream, ok := upgraded.Body.(io.ReadWriteCloser)
	require.True(t, ok)
	_, err = io.WriteString(stream, `{"type":"heartbeat"}`)
	require.NoError(t, err)

	delete(cfg.Channels, "side-camera")
	require.NoError(t, config.SaveConfig(path, cfg))
	require.Empty(t, reloadGatewayTransportTest(t, client, base, record.Token, 3).LastError)
	require.Equal(t, http.StatusNotFound, gatewayStatus(t, client, base, http.MethodGet, cameraPath, ""))
	closed := make(chan error, 1)
	go func() {
		_, readErr := stream.Read(make([]byte, 1))
		closed <- readErr
	}()
	select {
	case readErr := <-closed:
		require.Error(t, readErr, "reload should close the retired device stream")
	case <-time.After(3 * time.Second):
		t.Fatal("retired MaixCam connection remained open")
	}
	stop()
	require.NoFileExists(t, filepath.Join(home, ".picoclaw.pid"))
	transport.CloseIdleConnections()
	resp, err = client.Get(base + "/health")
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
}

func TestGatewayDefaultStartsTCP(t *testing.T) {
	home := t.TempDir()
	cfg := gatewayTransportTestConfig(home)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	cfg.Gateway.Port = listener.Addr().(*net.TCPAddr).Port
	require.NoError(t, listener.Close())
	require.NoError(t, config.SaveConfig(filepath.Join(home, "config.json"), cfg))
	stop := startGatewayTransportTest(t, home, false)
	base := fmt.Sprintf("http://127.0.0.1:%d", cfg.Gateway.Port)
	waitForGatewayReady(t, &http.Client{Timeout: 500 * time.Millisecond}, base)
	record := pid.ReadPidFileWithCheck(home)
	require.NotNil(t, record)
	require.Empty(t, record.Transport)
	require.Equal(t, cfg.Gateway.Port, record.Port)
	require.Equal(t, "127.0.0.1", record.Host)
	pipeClient := &http.Client{Transport: gatewayipc.Transport(home), Timeout: 150 * time.Millisecond}
	resp, err := pipeClient.Get(gatewayipc.BaseURL + "/health")
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
	stop()
}

func gatewayTransportTestConfig(home string) *config.Config {
	cfg := config.DefaultConfig()
	cfg.ModelList = nil
	cfg.Agents.Defaults.ModelName = ""
	cfg.Agents.Defaults.Workspace = filepath.Join(home, "workspace")
	cfg.Gateway.Host = "127.0.0.1"
	cfg.Gateway.HotReload = false
	cfg.Heartbeat.Enabled = false
	cfg.Devices.Enabled = false
	cfg.Channels = config.ChannelsConfig{}
	return cfg
}

func waitForGatewayReady(t *testing.T, client *http.Client, base string) {
	t.Helper()
	require.Eventually(t, func() bool {
		resp, err := client.Get(base + "/ready")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 10*time.Second, 40*time.Millisecond)
}

func gatewayStatus(t *testing.T, client *http.Client, base, method, route, token string) int {
	t.Helper()
	resp := gatewayTransportRequest(t, client, base, method, route, token)
	defer resp.Body.Close()
	return resp.StatusCode
}

func gatewayTransportRequest(t *testing.T, client *http.Client, base, method, route, token string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, base+route, nil)
	require.NoError(t, err)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	require.NoError(t, err)
	return resp
}

func reloadGatewayTransportTest(
	t *testing.T,
	client *http.Client,
	base, token string,
	generation uint64,
) health.ReloadStatus {
	t.Helper()
	require.Equal(t, http.StatusAccepted, gatewayStatus(t, client, base, http.MethodPost, "/reload", token))
	var status health.ReloadStatus
	require.Eventually(t, func() bool {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/reload/status", nil)
		if err != nil {
			return false
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		err = json.NewDecoder(resp.Body).Decode(&status)
		return err == nil && resp.StatusCode == http.StatusOK && status.Generation == generation && !status.InProgress
	}, 10*time.Second, 30*time.Millisecond)
	return status
}

func startGatewayTransportTest(t *testing.T, home string, ipc bool) func() {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestGatewayTransportHelper$")
	cmd.Env = append(os.Environ(), "PICOCLAW_HOME="+home, "PICO_TEST_TRANSPORT_HOME="+home,
		fmt.Sprintf("PICO_TEST_TRANSPORT_IPC=%t", ipc))
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	var logs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logs, &logs
	require.NoError(t, cmd.Start())
	result := make(chan error, 1)
	go func() { result <- cmd.Wait() }()
	stopped := false
	stop := func() {
		t.Helper()
		if stopped {
			return
		}
		stopped = true
		_ = stdin.Close()
		select {
		case err := <-result:
			require.NoError(t, err, "%s", logs.String())
			if t.Failed() {
				t.Log(logs.String())
			}
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			<-result
			t.Fatalf("gateway failed to stop:\n%s", logs.String())
		}
	}
	t.Cleanup(stop)
	return stop
}

func TestGatewayTransportHelper(t *testing.T) {
	home := os.Getenv("PICO_TEST_TRANSPORT_HOME")
	if home == "" {
		return
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		cancel()
	}()
	opts := RunOptions{IPC: os.Getenv("PICO_TEST_TRANSPORT_IPC") == "true"}
	require.NoError(t, run(ctx, false, home, filepath.Join(home, "config.json"), true, opts))
}
