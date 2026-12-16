package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/mcp"
)

const (
	mcpReconnectPath    = "/internal/mcp/reconnect"
	mcpReconnectTimeout = 45 * time.Second
)

// mcpServerReconnector is the subset of the agent loop used by the reconnect
// endpoint. It keeps the handler testable without constructing a full agent.
type mcpServerReconnector interface {
	ReconnectMCPServer(ctx context.Context, name string) error
}

type mcpReconnectRequest struct {
	Server string `json:"server"`
}

func mcpReconnectHandler(reconnector mcpServerReconnector) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if reconnector == nil {
			http.Error(w, "agent runtime unavailable", http.StatusServiceUnavailable)
			return
		}

		body, err := io.ReadAll(io.LimitReader(r.Body, 8<<10))
		if err != nil {
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}
		var request mcpReconnectRequest
		if err := json.Unmarshal(body, &request); err != nil {
			http.Error(w, "invalid JSON body", http.StatusBadRequest)
			return
		}
		serverName := strings.TrimSpace(request.Server)
		if serverName == "" {
			http.Error(w, "server is required", http.StatusBadRequest)
			return
		}

		// The health server uses a short write timeout for its regular
		// endpoints. A cold MCP dial can take longer, so extend only this
		// response instead of raising the timeout for every request.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(mcpReconnectTimeout))

		ctx, cancel := context.WithTimeout(r.Context(), mcpReconnectTimeout)
		defer cancel()
		if err := reconnector.ReconnectMCPServer(ctx, serverName); err != nil {
			switch {
			case errors.Is(err, mcp.ErrUnsupported):
				http.Error(w, err.Error(), http.StatusNotImplemented)
			case errors.Is(err, mcp.ErrServerNotFound):
				http.Error(w, err.Error(), http.StatusNotFound)
			case errors.Is(err, mcp.ErrServerDisabled), errors.Is(err, mcp.ErrServerConnecting):
				http.Error(w, err.Error(), http.StatusConflict)
			default:
				http.Error(w, err.Error(), http.StatusBadGateway)
			}
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
