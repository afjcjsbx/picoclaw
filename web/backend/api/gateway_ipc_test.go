//go:build windows || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/gatewayipc"
	"github.com/afjcjsbx/picoclaw/pkg/health"
	ppid "github.com/afjcjsbx/picoclaw/pkg/pid"
)

func TestLauncherUsesGatewayIPC(t *testing.T) {
	h := newGatewayStartTestHandler(t)
	gatewayProcessMatcher = func(int) (bool, bool) { return false, false }
	gatewayHealthGet = func(string, time.Duration) (*http.Response, error) {
		t.Error("launcher attempted a TCP health probe for an IPC gateway")
		return nil, errors.New("unexpected TCP health probe")
	}
	listener, err := gatewayipc.Listen(globalConfigDir())
	if err != nil {
		t.Fatal(err)
	}

	var reloadMu sync.Mutex
	var reloadStatus health.ReloadStatus
	upstream := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			_ = json.NewEncoder(w).Encode(health.StatusResponse{Status: "ok", PID: os.Getpid()})
		case "/pico/ws":
			if r.Header.Get(protocolKey) != "token.pico-test" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			upgrader := websocket.Upgrader{
				Subprotocols: []string{"token.pico-test"},
				CheckOrigin:  func(*http.Request) bool { return true },
			}
			conn, upgradeErr := upgrader.Upgrade(w, r, nil)
			if upgradeErr == nil {
				defer conn.Close()
				_ = conn.WriteMessage(websocket.TextMessage, []byte("ipc chat"))
			}
		case "/pico/media/fixture":
			if r.Header.Get("Authorization") != "Bearer pico-test" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, "ipc media")
		default:
			if r.Header.Get("Authorization") != "Bearer pid-test" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case gatewayCronJobsPath:
				_, _ = io.WriteString(w, `{"jobs":[{"id":"ipc-job"}]}`)
			case gatewayMCPStatusPath:
				_, _ = io.WriteString(w, `{"runtime_available":true}`)
			case gatewayMCPReconnectPath:
				var request struct {
					Server string `json:"server"`
				}
				if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&request) != nil ||
					request.Server != "ipc-server" {
					http.Error(w, "invalid reconnect request", http.StatusBadRequest)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			case gatewaySubagentsStatusPath:
				_, _ = io.WriteString(w, `{"active":[{"turn_id":"ipc-task"}]}`)
			case "/reload/status":
				reloadMu.Lock()
				defer reloadMu.Unlock()
				_ = json.NewEncoder(w).Encode(reloadStatus)
			case "/reload":
				reloadMu.Lock()
				defer reloadMu.Unlock()
				now := time.Now()
				reloadStatus.Generation++
				reloadStatus.StartedAt = &now
				w.WriteHeader(http.StatusAccepted)
			default:
				http.NotFound(w, r)
			}
		}
	})}
	t.Cleanup(func() { _ = upstream.Close() })
	go func() { _ = upstream.Serve(listener) }()

	pidData := ppid.PidFileData{PID: os.Getpid(), Token: "pid-test", Transport: ppid.TransportIPC}
	writeTestPidFile(t, pidData)
	if status := h.gatewayStatusData()["gateway_status"]; status != "running" {
		t.Fatalf("IPC gateway status = %v", status)
	}
	gateway.mu.Lock()
	priorToken := gateway.picoToken
	gateway.picoToken = "pico-test"
	gateway.mu.Unlock()
	t.Cleanup(func() {
		gateway.mu.Lock()
		gateway.picoToken = priorToken
		gateway.mu.Unlock()
	})

	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	launcher := httptest.NewServer(mux)
	t.Cleanup(launcher.Close)
	for path, expected := range map[string]string{
		"/api/cron/jobs":               "ipc-job",
		"/api/agents/mcp":              `"runtime_available":true`,
		"/api/agents/subagents/active": "ipc-task",
		"/pico/media/fixture":          "ipc media",
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), expected) {
			t.Errorf("%s = %d %s, want %q", path, rec.Code, rec.Body.String(), expected)
		}
	}
	reconnect := httptest.NewRecorder()
	mux.ServeHTTP(reconnect, httptest.NewRequest(
		http.MethodPost, "/api/agents/mcp/reconnect", strings.NewReader(`{"server":"ipc-server"}`),
	))
	if reconnect.Code != http.StatusNoContent {
		t.Fatalf("MCP reconnect over IPC = %d %s", reconnect.Code, reconnect.Body.String())
	}
	if reloadErr := h.reloadGatewayAfterConfigSave(config.DefaultConfig()); reloadErr != nil {
		t.Fatalf("gateway reload over IPC: %v", reloadErr)
	}

	dialer := websocket.Dialer{Subprotocols: []string{"browser-test"}, HandshakeTimeout: 3 * time.Second}
	conn, wsResp, err := dialer.Dial(
		"ws"+strings.TrimPrefix(launcher.URL, "http")+"/pico/ws",
		http.Header{"Origin": {launcher.URL}},
	)
	if wsResp != nil {
		_ = wsResp.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, message, err := conn.ReadMessage()
	if err != nil || string(message) != "ipc chat" || conn.Subprotocol() != "browser-test" {
		t.Fatalf("WebSocket = %q, subprotocol %q, error %v", message, conn.Subprotocol(), err)
	}
}

func TestLauncherRestartPreservesGatewayIPC(t *testing.T) {
	h := newGatewayStartTestHandler(t)
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.ModelName = cfg.ModelList[0].ModelName
	cfg.ModelList[0].SetAPIKey("test-key")
	if err := config.SaveConfig(h.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	h.SetServerBindHost("127.0.0.1", true)
	t.Setenv(config.EnvGatewayHost, "localhost")
	gateway.mu.Lock()
	rememberGatewayPidLocked(&ppid.PidFileData{Transport: ppid.TransportIPC})
	gateway.pidData = nil // The stopped gateway may already have removed its PID file.
	gateway.mu.Unlock()

	stop := errors.New("stop before starting a subprocess")
	var args []string
	var cmd *exec.Cmd
	gatewayExecCommand = func(path string, commandArgs ...string) *exec.Cmd {
		args = commandArgs
		cmd = &exec.Cmd{Err: stop}
		return cmd
	}
	if _, err := h.RestartGateway(); !errors.Is(err, stop) {
		t.Fatalf("RestartGateway = %v, want intercepted subprocess", err)
	}
	if !slices.Contains(args, "--ipc") {
		t.Fatalf("restart args %q lack --ipc", args)
	}
	for _, entry := range cmd.Env {
		name, _, _ := strings.Cut(entry, "=")
		if strings.EqualFold(name, config.EnvGatewayHost) {
			t.Fatalf("restart passed the TCP-only host variable: %q", entry)
		}
	}
}
