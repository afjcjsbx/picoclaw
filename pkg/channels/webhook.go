package channels

import "net/http"

const (
	SharedChannelHeader  = "X-Picoclaw-Channel"
	SharedRemoteIPHeader = "X-Picoclaw-Remote-IP"
	LINEWebhookIPCPath   = "/_ipc/line"
	MaixCamIPCPath       = "/_ipc/maixcam"
)

// sharedHTTPChannel exposes routes keyed by method, path, and channel name.
type sharedHTTPChannel interface {
	SharedHTTPRoutes() map[string]http.Handler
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
