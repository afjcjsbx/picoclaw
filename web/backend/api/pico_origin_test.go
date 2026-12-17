package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/afjcjsbx/picoclaw/web/backend/launcherconfig"
	"github.com/afjcjsbx/picoclaw/web/backend/middleware"
)

func TestHandleWebSocketProxyRejectsForeignAndMissingOriginAfterDashboardAuth(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	h := NewHandler(configPath)
	auth := middleware.LauncherDashboardAuth(middleware.LauncherDashboardAuthConfig{
		ExpectedCookie: "valid-session-cookie",
	}, http.HandlerFunc(h.handleWebSocketProxy()))

	for _, tc := range []struct {
		name   string
		origin string
		set    bool
	}{
		{name: "foreign_origin", origin: "http://evil.home.lan:3000", set: true},
		{name: "missing_origin", set: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://launcher.local:18800/pico/ws", nil)
			req.AddCookie(&http.Cookie{
				Name:  middleware.LauncherDashboardCookieName,
				Value: "valid-session-cookie",
			})
			if tc.set {
				req.Header.Set("Origin", tc.origin)
			}
			rec := httptest.NewRecorder()
			auth.ServeHTTP(rec, req)

			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
			}
		})
	}
}

func TestHandleWebSocketProxyRejectsSpoofedForwardedOriginFromUntrustedPeer(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	h := NewHandler(configPath)

	req := httptest.NewRequest(http.MethodGet, "http://internal.local:18800/pico/ws", nil)
	req.RemoteAddr = "192.0.2.10:12345"
	req.Header.Set("Origin", "https://chat.example.com")
	req.Header.Set("X-Forwarded-Host", "chat.example.com")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	h.handleWebSocketProxy()(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
	}
}

func TestValidPicoProxyOriginWildcardStillRejectsMissingOrigin(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	launcherPath := launcherconfig.PathForAppConfig(configPath)
	if err := launcherconfig.Save(launcherPath, launcherconfig.Config{
		Port:           18800,
		AllowedOrigins: []string{"*"},
	}); err != nil {
		t.Fatalf("launcherconfig.Save() error = %v", err)
	}
	h := NewHandler(configPath)

	missing := httptest.NewRequest(http.MethodGet, "http://launcher.local:18800/pico/ws", nil)
	if h.validPicoProxyOrigin(missing) {
		t.Fatal("validPicoProxyOrigin() = true for missing Origin with wildcard allowlist")
	}

	foreign := httptest.NewRequest(http.MethodGet, "http://launcher.local:18800/pico/ws", nil)
	foreign.Header.Set("Origin", "http://evil.home.lan:3000")
	if !h.validPicoProxyOrigin(foreign) {
		t.Fatal("validPicoProxyOrigin() = false for explicit wildcard allowlist")
	}
}
