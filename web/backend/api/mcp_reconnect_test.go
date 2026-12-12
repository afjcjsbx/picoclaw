package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandleReconnectMCPServerProxiesToGateway(t *testing.T) {
	resetGatewayTestState(t)

	var (
		gotPath string
		gotAuth string
		gotBody string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	attachFakeGateway(t, server, "gateway-token")

	h := NewHandler(filepath.Join(t.TempDir(), "config.json"))
	mux := http.NewServeMux()
	h.registerMCPRoutes(mux)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(
		http.MethodPost,
		"/api/agents/mcp/reconnect",
		strings.NewReader(`{"server":"github"}`),
	))

	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	if gotPath != gatewayMCPReconnectPath {
		t.Fatalf("upstream path = %q, want %q", gotPath, gatewayMCPReconnectPath)
	}
	if gotAuth != "Bearer gateway-token" {
		t.Fatalf("upstream Authorization = %q, want %q", gotAuth, "Bearer gateway-token")
	}
	if gotBody != `{"server":"github"}` {
		t.Fatalf("upstream body = %q, want %q", gotBody, `{"server":"github"}`)
	}
}

func TestHandleReconnectMCPServerPropagatesGatewayFailure(t *testing.T) {
	resetGatewayTestState(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "dial failed", http.StatusBadGateway)
	}))
	defer server.Close()
	attachFakeGateway(t, server, "gateway-token")

	h := NewHandler(filepath.Join(t.TempDir(), "config.json"))
	mux := http.NewServeMux()
	h.registerMCPRoutes(mux)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(
		http.MethodPost,
		"/api/agents/mcp/reconnect",
		strings.NewReader(`{"server":"github"}`),
	))

	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadGateway)
	}
	if !strings.Contains(recorder.Body.String(), "dial failed") {
		t.Fatalf("body = %q, want the upstream error", recorder.Body.String())
	}
}

func TestHandleReconnectMCPServerRejectsUnavailableGateway(t *testing.T) {
	resetGatewayTestState(t)

	h := NewHandler(filepath.Join(t.TempDir(), "config.json"))
	mux := http.NewServeMux()
	h.registerMCPRoutes(mux)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(
		http.MethodPost,
		"/api/agents/mcp/reconnect",
		strings.NewReader(`{"server":"github"}`),
	))

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
	}
}

func TestHandleReconnectMCPServerRejectsInvalidBody(t *testing.T) {
	h := NewHandler(filepath.Join(t.TempDir(), "config.json"))
	mux := http.NewServeMux()
	h.registerMCPRoutes(mux)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(
		http.MethodPost,
		"/api/agents/mcp/reconnect",
		strings.NewReader(`{`),
	))

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadRequest)
	}
}
