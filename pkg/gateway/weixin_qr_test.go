//go:build !custom_channels || channel_weixin

package gateway

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sipeed/picoclaw/pkg/channels/weixin"
	"github.com/sipeed/picoclaw/pkg/health"
)

func TestWeixinQRIsPrivateToIPC(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	for _, tc := range []struct {
		name, method, token, configPath string
		ipc                             bool
		want                            int
	}{
		{name: "no route on TCP even with valid token", method: http.MethodPost, token: "test-token", want: http.StatusNotFound},
		{name: "no authorization", method: http.MethodPost, ipc: true, want: http.StatusUnauthorized},
		{name: "wrong authorization", method: http.MethodPost, ipc: true, token: "wrong", want: http.StatusUnauthorized},
		{name: "method restriction", method: http.MethodGet, ipc: true, token: "test-token", want: http.StatusMethodNotAllowed},
		{name: "config scope", method: http.MethodPost, ipc: true, token: "test-token", configPath: configPath + ".different", want: http.StatusConflict},
		{name: "authorized reaches protocol", method: http.MethodPost, ipc: true, token: "test-token", configPath: configPath, want: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			server := health.NewHandler("test-token")
			registerWeixinQR(server, configPath, tc.ipc)
			server.RegisterOnMux(mux)
			req := httptest.NewRequest(tc.method, weixin.QRProtocolPath, strings.NewReader(`{"action":"invalid"}`))
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			req.Header.Set("X-PicoClaw-Config-Path", tc.configPath)
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, req)
			if response.Code != tc.want {
				t.Fatalf("status = %d, want %d", response.Code, tc.want)
			}
		})
	}
}
