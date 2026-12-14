package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/sipeed/picoclaw/pkg/gatewayipc"
	"github.com/sipeed/picoclaw/web/backend/middleware"
)

func TestPicoWebSocketProxyLocalWorkbenchProvenance(t *testing.T) {
	type requestOrigin struct {
		Marker string `json:"marker"`
		Local  bool   `json:"local"`
	}
	echoOrigin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(requestOrigin{
			Marker: r.Header.Get(gatewayipc.LocalWorkbenchHeader),
			Local:  gatewayipc.IsLocalWorkbenchRequest(r),
		})
	})

	home := t.TempDir()
	listener, err := gatewayipc.Listen(home)
	if err != nil {
		t.Fatal(err)
	}
	ipcServer := &http.Server{Handler: echoOrigin, BaseContext: gatewayipc.HTTPBaseContext}
	go func() { _ = ipcServer.Serve(listener) }()
	t.Cleanup(func() {
		_ = ipcServer.Close()
		_ = listener.Close()
	})
	ipcURL, err := url.Parse(gatewayipc.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	ipcTransport := gatewayipc.Transport(home)
	t.Cleanup(ipcTransport.CloseIdleConnections)
	localEndpoint := gatewayEndpoint{url: ipcURL, transport: ipcTransport, ipc: true}

	tcpServer := httptest.NewServer(echoOrigin)
	t.Cleanup(tcpServer.Close)
	tcpURL, err := url.Parse(tcpServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	tcpEndpoint := gatewayEndpoint{url: tcpURL}

	for _, tc := range []struct {
		name       string
		endpoint   gatewayEndpoint
		forwarded  bool
		wantOrigin requestOrigin
	}{
		{name: "authenticated loopback to IPC", endpoint: localEndpoint, wantOrigin: requestOrigin{Marker: "1", Local: true}},
		{name: "proxied loopback to IPC", endpoint: localEndpoint, forwarded: true},
		{name: "authenticated loopback to TCP", endpoint: tcpEndpoint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy, err := middleware.LocalWorkbenchPolicy(nil)
			if err != nil {
				t.Fatal(err)
			}
			const session = "test-dashboard-session"
			mux := http.NewServeMux()
			handler := new(Handler).createWsProxy(tc.endpoint, "", "")
			mux.Handle("GET /pico/ws", handler)
			server := httptest.NewServer(middleware.LauncherDashboardAuth(middleware.LauncherDashboardAuthConfig{
				ExpectedCookie: session,
				LocalWorkbench: policy,
			}, mux))
			t.Cleanup(server.Close)

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/pico/ws", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(&http.Cookie{Name: middleware.LauncherDashboardCookieName, Value: session})
			req.Header.Set("Origin", server.URL)
			req.Header.Set(gatewayipc.LocalWorkbenchHeader, "1")
			if tc.forwarded {
				req.Header.Set("Forwarded", "for=192.0.2.1")
			}

			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
			}
			var got requestOrigin
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if got != tc.wantOrigin {
				t.Errorf("origin = %+v, want %+v", got, tc.wantOrigin)
			}
		})
	}
}
