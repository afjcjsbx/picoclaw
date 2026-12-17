package channels

import (
	"context"
	"net/http"
)

// gatewayIPCChannel is implemented by channels that normally own a separate
// listener and can instead use the gateway's private local HTTP server.
type gatewayIPCChannel interface {
	StartOnGatewayIPC(ctx context.Context) error
	GatewayIPCRoutes() map[string]http.Handler
}

// WebhookHandler is an optional interface for channels that receive messages
// via HTTP webhooks. Manager discovers channels implementing this interface
// and registers them on the shared HTTP server.
type WebhookHandler interface {
	// WebhookPath returns the path to mount this handler on the shared server.
	// Examples: "/webhook/line", "/webhook/wecom"
	WebhookPath() string
	http.Handler // ServeHTTP(w http.ResponseWriter, r *http.Request)
}
