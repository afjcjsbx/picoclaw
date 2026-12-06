//go:build (!custom_channels || channel_weixin) && (windows || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris)

package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"

	"github.com/sipeed/picoclaw/pkg/channels/weixin"
	"github.com/sipeed/picoclaw/pkg/gatewayipc"
	"github.com/sipeed/picoclaw/pkg/health"
	ppid "github.com/sipeed/picoclaw/pkg/pid"
)

func TestWeixinWebViaPrivateGatewayIPC(t *testing.T) {
	h := newWeixinTestHandler(t)
	upstream := syntheticWeixin(t)
	gatewayProcessMatcher = func(int) (bool, bool) { return false, false }
	listener, err := gatewayipc.Listen(globalConfigDir())
	if err != nil {
		t.Fatal(err)
	}
	pidPath := writeTestPidFile(
		t,
		ppid.PidFileData{PID: os.Getpid(), Token: "ipc-fixture-token", Transport: ppid.TransportIPC},
	)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(health.StatusResponse{Status: "ok", PID: os.Getpid()})
	})
	mux.HandleFunc("POST "+weixin.QRProtocolPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ipc-fixture-token" ||
			r.Header.Get("X-PicoClaw-Config-Path") != h.configPath {
			http.Error(w, "missing trusted IPC authorization", http.StatusUnauthorized)
			return
		}
		body, err := io.ReadAll(r.Body)
		var request weixinCoreRequest
		if err != nil || json.Unmarshal(body, &request) != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if request.Action == "info" {
			if len(request.State) != 0 {
				t.Error("read-only driver request included continuation state")
			}
			_, _ = io.WriteString(
				w,
				`{"status":"ok","adapter":{"id":"weixin-ilink","abi":1,"token":"private"},"state":{"code":"private"},"account_id":"private"}`,
			)
			return
		}
		var reply bytes.Buffer
		if err := weixin.ServeQRRequest(
			r.Context(),
			h.configPath,
			bytes.NewReader(body),
			&reply,
			weixin.AuthFlowOpts{BaseURL: upstream},
		); err != nil {
			t.Error(err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		var output weixinCoreReply
		if err := json.Unmarshal(reply.Bytes(), &output); err != nil {
			t.Error(err)
		}
		if output.Status == weixinStatusConfirmed {
			// The synthetic gateway is the test process. Do not ask the launcher to restart it.
			if err := os.Remove(pidPath); err != nil {
				t.Error(err)
			}
		}
		_, _ = reply.WriteTo(w)
	})
	server := &http.Server{Handler: mux}
	t.Cleanup(func() { _ = server.Close() })
	go func() { _ = server.Serve(listener) }()
	expectWeixinAdapter(t, h, http.StatusOK, "weixin-ilink", 1)
	verifyWeixinBrowserFlow(t, h, weixinStatusConfirmed)
}
