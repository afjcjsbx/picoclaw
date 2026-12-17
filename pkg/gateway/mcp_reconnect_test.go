package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/mcp"
)

type fakeMCPReconnector struct {
	err  error
	name string
}

func (f *fakeMCPReconnector) ReconnectMCPServer(_ context.Context, name string) error {
	f.name = name
	return f.err
}

func TestMCPReconnectHandler(t *testing.T) {
	tests := []struct {
		name        string
		method      string
		body        string
		reconnector *fakeMCPReconnector
		nilHandler  bool
		wantStatus  int
		wantName    string
	}{
		{
			name:        "reconnects named server",
			method:      http.MethodPost,
			body:        `{"server":"github"}`,
			reconnector: &fakeMCPReconnector{},
			wantStatus:  http.StatusNoContent,
			wantName:    "github",
		},
		{
			name:        "rejects non-post",
			method:      http.MethodGet,
			body:        `{"server":"github"}`,
			reconnector: &fakeMCPReconnector{},
			wantStatus:  http.StatusMethodNotAllowed,
		},
		{
			name:        "rejects invalid json",
			method:      http.MethodPost,
			body:        `{`,
			reconnector: &fakeMCPReconnector{},
			wantStatus:  http.StatusBadRequest,
		},
		{
			name:        "rejects missing server",
			method:      http.MethodPost,
			body:        `{"server":"  "}`,
			reconnector: &fakeMCPReconnector{},
			wantStatus:  http.StatusBadRequest,
		},
		{
			name:        "maps unknown server",
			method:      http.MethodPost,
			body:        `{"server":"missing"}`,
			reconnector: &fakeMCPReconnector{err: mcp.ErrServerNotFound},
			wantStatus:  http.StatusNotFound,
			wantName:    "missing",
		},
		{
			name:        "maps disabled server",
			method:      http.MethodPost,
			body:        `{"server":"disabled"}`,
			reconnector: &fakeMCPReconnector{err: mcp.ErrServerDisabled},
			wantStatus:  http.StatusConflict,
			wantName:    "disabled",
		},
		{
			name:        "maps connecting server",
			method:      http.MethodPost,
			body:        `{"server":"connecting"}`,
			reconnector: &fakeMCPReconnector{err: mcp.ErrServerConnecting},
			wantStatus:  http.StatusConflict,
			wantName:    "connecting",
		},
		{
			name:        "maps dial failure",
			method:      http.MethodPost,
			body:        `{"server":"broken"}`,
			reconnector: &fakeMCPReconnector{err: errors.New("dial failed")},
			wantStatus:  http.StatusBadGateway,
			wantName:    "broken",
		},
		{
			name:        "maps unsupported build",
			method:      http.MethodPost,
			body:        `{"server":"github"}`,
			reconnector: &fakeMCPReconnector{err: mcp.ErrUnsupported},
			wantStatus:  http.StatusNotImplemented,
			wantName:    "github",
		},
		{
			name:       "rejects missing runtime",
			method:     http.MethodPost,
			body:       `{"server":"github"}`,
			nilHandler: true,
			wantStatus: http.StatusServiceUnavailable,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var handler http.Handler
			if tt.nilHandler {
				handler = mcpReconnectHandler(nil)
			} else {
				handler = mcpReconnectHandler(tt.reconnector)
			}
			request := httptest.NewRequest(tt.method, mcpReconnectPath, strings.NewReader(tt.body))
			recorder := httptest.NewRecorder()

			handler.ServeHTTP(recorder, request)

			if recorder.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body=%q)", recorder.Code, tt.wantStatus, recorder.Body.String())
			}
			if tt.reconnector != nil && tt.reconnector.name != tt.wantName {
				t.Fatalf("reconnector name = %q, want %q", tt.reconnector.name, tt.wantName)
			}
		})
	}
}
