package voicerealtime

import (
	"context"
	_ "embed"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
	"github.com/afjcjsbx/picoclaw/pkg/wsutil"
)

const (
	maxSessions = 4
	wsReadLimit = 2 << 20
)

//go:embed static/index.html
var indexHTML []byte

// ToolExecutor is implemented by the agent loop and lets a realtime voice
// session list and execute PicoClaw tools through the normal policy pipeline.
type ToolExecutor interface {
	RealtimeToolDefinitions(agentID string) []providers.ToolDefinition
	ExecuteRealtimeTool(
		ctx context.Context,
		agentID string,
		channel string,
		chatID string,
		sessionKey string,
		toolName string,
		args map[string]any,
	) *toolshared.ToolResult
}

// Channel serves the /voice/ browser client and bridges its WebSocket audio to
// a speech-to-speech Realtime API session.
type Channel struct {
	*channels.BaseChannel
	cfg      *config.Config
	settings *config.VoiceRealtimeSettings
	bus      *bus.MessageBus
	upgrader websocket.Upgrader

	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.RWMutex
	executor ToolExecutor
	sessions map[string]*voiceSession
}

// New creates a realtime voice channel.
func New(
	cfg *config.Config,
	bc *config.Channel,
	settings *config.VoiceRealtimeSettings,
	messageBus *bus.MessageBus,
) (*Channel, error) {
	if settings == nil {
		settings = &config.VoiceRealtimeSettings{}
	}
	if settings.Token.String() == "" {
		return nil, fmt.Errorf("voice_realtime token is required")
	}
	if bc == nil {
		bc = &config.Channel{Type: config.ChannelVoiceRealtime, Enabled: true}
	}
	ch := &Channel{
		BaseChannel: channels.NewBaseChannel(config.ChannelVoiceRealtime, settings, messageBus, bc.AllowFrom),
		cfg:         cfg,
		settings:    settings,
		bus:         messageBus,
		sessions:    make(map[string]*voiceSession),
	}
	ch.upgrader = websocket.Upgrader{
		CheckOrigin:     ch.checkOrigin,
		ReadBufferSize:  4096,
		WriteBufferSize: 4096,
	}
	return ch, nil
}

// SetToolExecutor wires the agent loop used to list and execute tools.
func (c *Channel) SetToolExecutor(executor ToolExecutor) {
	c.mu.Lock()
	c.executor = executor
	c.mu.Unlock()
}

func (c *Channel) toolExecutor() ToolExecutor {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.executor
}

// Start implements channels.Channel.
func (c *Channel) Start(ctx context.Context) error {
	if _, err := resolveRealtimeModel(c.cfg, c.settings); err != nil {
		return err
	}
	c.ctx, c.cancel = context.WithCancel(ctx)
	c.SetRunning(true)
	logger.InfoCF("voice-realtime", "Realtime voice channel started", map[string]any{"path": "/voice/"})
	return nil
}

// Stop implements channels.Channel.
func (c *Channel) Stop(_ context.Context) error {
	c.SetRunning(false)
	if c.cancel != nil {
		c.cancel()
	}
	c.mu.Lock()
	sessions := make([]*voiceSession, 0, len(c.sessions))
	for _, session := range c.sessions {
		sessions = append(sessions, session)
	}
	c.sessions = make(map[string]*voiceSession)
	c.mu.Unlock()
	for _, session := range sessions {
		session.close()
	}
	return nil
}

// WebhookPath implements channels.WebhookHandler.
func (c *Channel) WebhookPath() string { return "/voice/" }

// ServeHTTP serves the browser client and the voice WebSocket endpoint.
func (c *Channel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch strings.TrimPrefix(r.URL.Path, "/voice") {
	case "":
		http.Redirect(w, r, "/voice/", http.StatusMovedPermanently)
	case "/", "/index.html":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set(
			"Content-Security-Policy",
			"default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline' blob:; connect-src 'self' ws: wss:; worker-src blob:; media-src blob:",
		)
		if r.Method == http.MethodGet {
			_, _ = w.Write(indexHTML)
		}
	case "/ws", "/ws/":
		c.handleWebSocket(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (c *Channel) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	if !c.IsRunning() {
		http.Error(w, "channel not running", http.StatusServiceUnavailable)
		return
	}
	if !c.authenticate(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var responseHeader http.Header
	if proto := c.matchedSubprotocol(r); proto != "" {
		responseHeader = http.Header{"Sec-WebSocket-Protocol": {proto}}
	}
	conn, err := c.upgrader.Upgrade(w, r, responseHeader)
	if err != nil {
		logger.WarnCF("voice-realtime", "WebSocket upgrade failed", map[string]any{"error": err.Error()})
		return
	}

	sessionID := sanitizeSessionID(r.URL.Query().Get("session_id"))
	c.mu.Lock()
	if len(c.sessions) >= maxSessions {
		c.mu.Unlock()
		_ = conn.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseTryAgainLater, "too many sessions"),
			time.Now().Add(2*time.Second),
		)
		_ = conn.Close()
		return
	}
	if sessionID == "" {
		sessionID = uuid.NewString()
	} else if _, exists := c.sessions[sessionID]; exists {
		sessionID = uuid.NewString()
	}
	parent := c.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	client := wsutil.New(conn)
	client.SetReadLimit(wsReadLimit)
	client.SetWriteTimeout(15 * time.Second)
	session := &voiceSession{
		channel: c,
		id:      sessionID,
		chatID:  "voice:" + sessionID,
		client:  client,
		ctx:     ctx,
		cancel:  cancel,
	}
	c.sessions[sessionID] = session
	c.mu.Unlock()
	go session.run()
}

func sanitizeSessionID(raw string) string {
	if raw == "" || len(raw) > 64 {
		return ""
	}
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return ""
	}
	return raw
}

func (c *Channel) removeSession(id string) {
	c.mu.Lock()
	delete(c.sessions, id)
	c.mu.Unlock()
}

// Send implements channels.Channel. It forwards text notices (for example
// approval prompts) to the matching browser session.
func (c *Channel) Send(_ context.Context, msg bus.OutboundMessage) ([]string, error) {
	if !c.IsRunning() {
		return nil, channels.ErrNotRunning
	}
	id := strings.TrimPrefix(strings.TrimSpace(msg.ChatID), "voice:")
	c.mu.RLock()
	session := c.sessions[id]
	c.mu.RUnlock()
	if session == nil {
		return nil, fmt.Errorf("voice session %q not found", msg.ChatID)
	}
	if err := session.sendClient(map[string]any{"type": "message", "content": msg.Content}); err != nil {
		return nil, err
	}
	return []string{msg.ChatID}, nil
}

func (c *Channel) authenticate(r *http.Request) bool {
	token := c.settings.Token.String()
	if token == "" {
		return false
	}
	if auth := r.Header.Get("Authorization"); auth == "Bearer "+token {
		return true
	}
	return c.matchedSubprotocol(r) != ""
}

func (c *Channel) matchedSubprotocol(r *http.Request) string {
	token := c.settings.Token.String()
	for _, proto := range websocket.Subprotocols(r) {
		if after, ok := strings.CutPrefix(proto, "token."); ok && after == token {
			return proto
		}
	}
	return ""
}

func (c *Channel) checkOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) != 1 || strings.TrimSpace(origins[0]) == "" {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(origins[0]))
	if err != nil || u.Scheme == "" || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return strings.EqualFold(u.Scheme, scheme) && strings.EqualFold(u.Host, r.Host)
}
