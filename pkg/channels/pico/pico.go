package pico

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/identity"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	mediastore "github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/textutil"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
	"github.com/afjcjsbx/picoclaw/pkg/wsutil"
)

// allSessionsSessionID identifies observer connections that receive
// lightweight activity events for every session.
const allSessionsSessionID = "*"

// picoConn represents a single WebSocket connection.
type picoConn struct {
	id        string
	conn      *wsutil.Conn
	sessionID string
	closed    atomic.Bool
	cancel    context.CancelFunc // cancels per-connection goroutines (e.g. pingLoop)
}

var allowedInlineImageMIMETypes = map[string]struct{}{
	"image/jpeg": {},
	"image/png":  {},
	"image/gif":  {},
	"image/webp": {},
	"image/bmp":  {},
}

const allowedInlinePDFMIMEType = "application/pdf"

var allowedInlineTextMIMETypes = map[string]struct{}{
	"text/plain": {}, "text/markdown": {}, "application/yaml": {}, "application/json": {},
	"text/csv": {}, "text/tab-separated-values": {}, "application/xml": {}, "text/html": {},
	"application/toml": {}, "text/javascript": {}, "text/typescript": {}, "text/x-python": {},
	"text/x-go": {}, "text/x-shellscript": {}, "application/sql": {}, "text/css": {},
	"text/x-c": {}, "text/x-c++src": {}, "text/x-java-source": {}, "text/x-rust": {},
	"text/x-ruby": {}, "text/x-php": {},
}

var allowedInlineAudioMIMETypes = map[string]struct{}{
	"audio/webm":  {},
	"audio/ogg":   {},
	"audio/mp4":   {},
	"audio/mpeg":  {},
	"audio/wav":   {},
	"audio/x-wav": {},
	"audio/flac":  {},
	"audio/aac":   {},
	"audio/x-m4a": {},
}

type picoUploadedFile struct {
	Filename string `json:"filename"`
	Path     string `json:"path"`
	Type     string `json:"type"`
}

type picoInlineAudioAttachment struct {
	DataURL     string
	Filename    string
	ContentType string
}

func outboundMessageIsThought(msg bus.OutboundMessage) bool {
	if len(msg.Context.Raw) == 0 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(msg.Context.Raw["message_kind"]), MessageKindThought)
}

func outboundMessageIsToolCalls(msg bus.OutboundMessage) bool {
	if len(msg.Context.Raw) == 0 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(msg.Context.Raw["message_kind"]), MessageKindToolCalls)
}

func outboundMessageIsToolResult(msg bus.OutboundMessage) bool {
	if len(msg.Context.Raw) == 0 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(msg.Context.Raw["message_kind"]), MessageKindToolResult)
}

func outboundMessageIsApproval(msg bus.OutboundMessage) bool {
	if len(msg.Context.Raw) == 0 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(msg.Context.Raw["message_kind"]), MessageKindApproval)
}

func outboundMessageIsApprovalNotice(msg bus.OutboundMessage) bool {
	if len(msg.Context.Raw) == 0 {
		return false
	}
	return strings.EqualFold(
		strings.TrimSpace(msg.Context.Raw["message_kind"]),
		MessageKindApprovalNotice,
	)
}

func outboundMessageIsModelFailover(msg bus.OutboundMessage) bool {
	if len(msg.Context.Raw) == 0 {
		return false
	}
	return strings.EqualFold(
		strings.TrimSpace(msg.Context.Raw["message_kind"]),
		MessageKindModelFailover,
	)
}

func picoModelFailoverPayload(msg bus.OutboundMessage) (map[string]any, bool) {
	raw := ""
	if len(msg.Context.Raw) > 0 {
		raw = strings.TrimSpace(msg.Context.Raw[PayloadKeyModelFailover])
	}
	if raw == "" {
		return nil, false
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return nil, false
	}
	return payload, true
}

func picoApprovalPayload(msg bus.OutboundMessage) map[string]any {
	raw := msg.Context.Raw
	if len(raw) == 0 {
		return nil
	}

	approval := make(map[string]any, 4)
	if token := strings.TrimSpace(raw["approval_token"]); token != "" {
		approval[ApprovalKeyToken] = token
	}
	if command := raw["approval_command"]; command != "" {
		approval[ApprovalKeyCommand] = command
	}
	if reason := raw["approval_reason"]; reason != "" {
		approval[ApprovalKeyReason] = reason
	}
	if expires := strings.TrimSpace(raw["approval_expires_at"]); expires != "" {
		if expiresAt, err := strconv.ParseInt(expires, 10, 64); err == nil {
			approval[ApprovalKeyExpiresAt] = expiresAt
		}
	}
	if len(approval) == 0 {
		return nil
	}
	return approval
}

func outboundMessageFinalizesTrackedToolFeedback(msg bus.OutboundMessage) bool {
	return !bus.OutboundMessageIsToolFeedback(msg) &&
		!outboundMessageIsThought(msg) &&
		!outboundMessageIsToolCalls(msg) &&
		!outboundMessageIsApproval(msg) &&
		!outboundMessageIsApprovalNotice(msg) &&
		!outboundMessageIsModelFailover(msg)
}

// outboundMessageIsToolCard reports whether an outbound message is a tool
// activity card or progress update rather than user-facing content.
func outboundMessageIsToolCard(msg bus.OutboundMessage) bool {
	return bus.OutboundMessageIsToolFeedback(msg) ||
		outboundMessageIsToolCalls(msg) ||
		outboundMessageIsToolResult(msg)
}

// picoMessageIsActivityOnly reports whether a Pico protocol message is a
// transient UI update that is meaningless without a live connection.
func picoMessageIsActivityOnly(msg PicoMessage) bool {
	switch msg.Type {
	case TypeContextUsage, TypeSessionCompaction, TypeTypingStart, TypeTypingStop:
		return true
	}
	kind, _ := msg.Payload[PayloadKeyKind].(string)
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case MessageKindThought,
		MessageKindToolCalls,
		MessageKindToolResult,
		MessageKindToolFeedback,
		MessageKindApprovalNotice,
		MessageKindModelFailover:
		return true
	default:
		return false
	}
}

// hasSessionConnections reports whether at least one WebSocket client is
// attached to the session addressed by chatID.
func (c *PicoChannel) hasSessionConnections(chatID string) bool {
	return len(c.sessionConnectionsSnapshot(picoSessionID(chatID))) > 0
}

// outboundMessageIsFinal reports whether the agent marked this message as the
// final response for the turn.
func outboundMessageIsFinal(msg bus.OutboundMessage) bool {
	if len(msg.Context.Raw) == 0 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(msg.Context.Raw["outbound_kind"]), "final")
}

// writeJSON sends a JSON message to the connection with write locking.
func (pc *picoConn) writeJSON(v any) error {
	if pc.closed.Load() {
		return fmt.Errorf("connection closed")
	}
	if pc.conn == nil {
		return fmt.Errorf("connection not established")
	}
	return pc.conn.WriteJSON(v)
}

// close closes the connection.
func (pc *picoConn) close() {
	if !pc.closed.CompareAndSwap(false, true) {
		return
	}
	if pc.cancel != nil {
		pc.cancel()
	}
	if pc.conn != nil {
		_ = pc.conn.Close()
	}
}

// PicoChannel implements the native Pico Protocol WebSocket channel.
// It serves as the reference implementation for all optional capability interfaces.
type PicoChannel struct {
	*channels.BaseChannel
	channels.ToolFeedbackTracker
	bc                 *config.Channel
	config             *config.PicoSettings
	workspace          string
	upgrader           websocket.Upgrader
	connections        map[string]*picoConn            // connID -> *picoConn
	sessionConnections map[string]map[string]*picoConn // sessionID -> connID -> *picoConn
	connsMu            sync.RWMutex
	ctx                context.Context
	cancel             context.CancelFunc
	deleteMessageFn    func(context.Context, string, string) error
	// typingStartedAt tracks active turns per session so a refreshed Web UI can
	// restore the "Working for…" indicator instead of losing it.
	typingMu        sync.Mutex
	typingStartedAt map[string]int64
	// broadcastFn lets tests intercept outbound broadcasts. nil → broadcastToSession.
	broadcastFn func(chatID string, msg PicoMessage) error
}

// NewPicoChannel creates a new Pico Protocol channel.
func NewPicoChannel(
	bc *config.Channel,
	cfg *config.PicoSettings,
	messageBus *bus.MessageBus,
) (*PicoChannel, error) {
	if cfg.Token.String() == "" {
		return nil, fmt.Errorf("pico token is required")
	}

	base := channels.NewBaseChannel("pico", cfg, messageBus, bc.AllowFrom)

	allowOrigins := cfg.AllowOrigins
	checkOrigin := func(r *http.Request) bool {
		origins := r.Header.Values("Origin")
		if len(origins) == 0 {
			// Non-browser clients do not send Origin and still must authenticate
			// with the channel token.
			return true
		}
		if len(origins) != 1 {
			return false
		}
		origin := strings.TrimSpace(origins[0])
		if origin == "" || len(allowOrigins) == 0 {
			// Fail closed: browser origins require an explicit allow_origins entry.
			return false
		}
		for _, allowed := range allowOrigins {
			allowed = strings.TrimSpace(allowed)
			if allowed == "*" || allowed == origin {
				return true
			}
		}
		return false
	}

	ch := &PicoChannel{
		BaseChannel: base,
		bc:          bc,
		config:      cfg,
		upgrader: websocket.Upgrader{
			CheckOrigin:     checkOrigin,
			ReadBufferSize:  1024,
			WriteBufferSize: 1024,
		},
		connections:        make(map[string]*picoConn),
		sessionConnections: make(map[string]map[string]*picoConn),
		typingStartedAt:    make(map[string]int64),
	}
	ch.deleteMessageFn = ch.DeleteMessage
	ch.ToolFeedbackTracker = channels.NewToolFeedbackTracker(
		channels.NewToolFeedbackAnimator(ch.EditMessage),
		nil, // dismiss path is handled by the per-channel DismissToolFeedbackMessage override
	)
	return ch, nil
}

// createAndAddConnection checks MaxConnections and registers a connection atomically.
func (c *PicoChannel) createAndAddConnection(conn *websocket.Conn, sessionID string, maxConns int) (*picoConn, error) {
	c.connsMu.Lock()
	defer c.connsMu.Unlock()
	if len(c.connections) >= maxConns {
		return nil, channels.ErrTemporary
	}

	var connID string
	for {
		connID = uuid.New().String()
		if _, exists := c.connections[connID]; !exists {
			break
		}
	}

	var wrapped *wsutil.Conn
	if conn != nil {
		wrapped = wsutil.New(conn)
		// Large inline media payloads can take longer than the shared default.
		wrapped.SetWriteTimeout(0)
	}
	pc := &picoConn{
		id:        connID,
		conn:      wrapped,
		sessionID: sessionID,
	}

	c.connections[pc.id] = pc
	bySession, ok := c.sessionConnections[pc.sessionID]
	if !ok {
		bySession = make(map[string]*picoConn)
		c.sessionConnections[pc.sessionID] = bySession
	}
	bySession[pc.id] = pc

	return pc, nil
}

// removeConnection deletes a connection from indexes and returns it when found.
func (c *PicoChannel) removeConnection(connID string) *picoConn {
	c.connsMu.Lock()
	defer c.connsMu.Unlock()

	pc, ok := c.connections[connID]
	if !ok {
		return nil
	}

	delete(c.connections, connID)
	if bySession, ok := c.sessionConnections[pc.sessionID]; ok {
		delete(bySession, connID)
		if len(bySession) == 0 {
			delete(c.sessionConnections, pc.sessionID)
		}
	}

	return pc
}

// takeAllConnections snapshots and clears all connection indexes.
func (c *PicoChannel) takeAllConnections() []*picoConn {
	c.connsMu.Lock()
	defer c.connsMu.Unlock()

	all := make([]*picoConn, 0, len(c.connections))
	for _, pc := range c.connections {
		all = append(all, pc)
	}
	clear(c.connections)
	clear(c.sessionConnections)

	return all
}

// sessionConnectionsSnapshot returns all active connections for a session.
func (c *PicoChannel) sessionConnectionsSnapshot(sessionID string) []*picoConn {
	c.connsMu.RLock()
	defer c.connsMu.RUnlock()

	bySession, ok := c.sessionConnections[sessionID]
	if !ok || len(bySession) == 0 {
		return nil
	}

	conns := make([]*picoConn, 0, len(bySession))
	for _, pc := range bySession {
		conns = append(conns, pc)
	}
	return conns
}

// currentConnCount returns a lock-protected snapshot of active connection count.
func (c *PicoChannel) currentConnCount() int {
	c.connsMu.RLock()
	defer c.connsMu.RUnlock()
	return len(c.connections)
}

// Start implements Channel.
func (c *PicoChannel) Start(ctx context.Context) error {
	logger.InfoC("pico", "Starting Pico Protocol channel")
	c.ctx, c.cancel = context.WithCancel(ctx)
	c.SetRunning(true)
	logger.InfoC("pico", "Pico Protocol channel started")
	return nil
}

// Stop implements Channel.
func (c *PicoChannel) Stop(ctx context.Context) error {
	logger.InfoC("pico", "Stopping Pico Protocol channel")
	c.SetRunning(false)

	// Close all connections
	for _, pc := range c.takeAllConnections() {
		pc.close()
	}

	c.typingMu.Lock()
	clear(c.typingStartedAt)
	c.typingMu.Unlock()

	if c.cancel != nil {
		c.cancel()
	}
	if c.Progress != nil {
		c.Progress.StopAll()
	}

	logger.InfoC("pico", "Pico Protocol channel stopped")
	return nil
}

// WebhookPath implements channels.WebhookHandler.
func (c *PicoChannel) WebhookPath() string { return "/pico/" }

// ServeHTTP implements http.Handler for the shared HTTP server.
func (c *PicoChannel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/pico")

	switch path {
	case "/ws", "/ws/":
		c.handleWebSocket(w, r)
	default:
		if strings.HasPrefix(path, "/media/") {
			c.handleMediaDownload(w, r)
			return
		}
		http.NotFound(w, r)
	}
}

// Send implements Channel — sends a message to the appropriate WebSocket connection.
func (c *PicoChannel) Send(ctx context.Context, msg bus.OutboundMessage) ([]string, error) {
	if !c.IsRunning() {
		return nil, channels.ErrNotRunning
	}
	isThought := outboundMessageIsThought(msg)
	isToolFeedback := bus.OutboundMessageIsToolFeedback(msg)
	isToolCalls := outboundMessageIsToolCalls(msg)
	isToolResult := outboundMessageIsToolResult(msg)
	isApproval := outboundMessageIsApproval(msg)
	isApprovalNotice := outboundMessageIsApprovalNotice(msg)
	isModelFailover := outboundMessageIsModelFailover(msg)
	if outboundMessageIsToolCard(msg) && !c.hasSessionConnections(msg.ChatID) {
		// Tool cards only exist to update a live WebUI. With no WebSocket
		// attached there is nothing to update and no reason to fail the turn
		// (or flood logs with Send failed for every tool call).
		return []string{uuid.New().String()}, nil
	}
	if isToolFeedback {
		if msgID, handled, err := c.Progress.Update(ctx, msg.ChatID, msg.Content); handled {
			if err != nil {
				return nil, err
			}
			return []string{msgID}, nil
		}
	}
	trackedMsgID, hasTrackedMsg := c.currentToolFeedbackMessage(msg.ChatID)
	if outboundMessageFinalizesTrackedToolFeedback(msg) {
		if msgIDs, handled := c.FinalizeToolFeedbackMessage(ctx, msg); handled {
			return msgIDs, nil
		}
	}

	content := msg.Content
	if isToolFeedback {
		content = channels.InitialAnimatedToolFeedbackContent(msg.Content)
	}
	msgID := uuid.New().String()

	payload := map[string]any{
		PayloadKeyContent: content,
		"message_id":      msgID,
	}
	if modelName := strings.TrimSpace(msg.Context.Raw[PayloadKeyModelName]); modelName != "" {
		payload[PayloadKeyModelName] = modelName
	}
	switch {
	case isApproval:
		payload[PayloadKeyKind] = MessageKindApproval
		if approval := picoApprovalPayload(msg); approval != nil {
			payload[PayloadKeyApproval] = approval
		}

	case isApprovalNotice:
		payload[PayloadKeyKind] = MessageKindApprovalNotice

	case isToolFeedback:
		payload[PayloadKeyKind] = MessageKindToolFeedback

	case isThought:
		payload[PayloadKeyKind] = MessageKindThought

		// This field is kept solely for compatibility with legacy pico clients that
		// do not yet support the newer "kind" field.
		// DO NOT use it for any purpose other than legacy client compatibility.
		payload[PayloadKeyThought] = true

	case isToolCalls:
		payload[PayloadKeyKind] = MessageKindToolCalls
		if toolCalls, ok := picoToolCallsPayload(msg); ok {
			payload[PayloadKeyToolCalls] = toolCalls
		}

	case isToolResult:
		payload[PayloadKeyKind] = MessageKindToolResult
		if toolCallID := strings.TrimSpace(msg.Context.Raw[PayloadKeyToolCallID]); toolCallID != "" {
			payload[PayloadKeyToolCallID] = toolCallID
		}

	case isModelFailover:
		payload[PayloadKeyKind] = MessageKindModelFailover
		if failover, ok := picoModelFailoverPayload(msg); ok {
			payload[PayloadKeyModelFailover] = failover
		}
	}
	if outboundMessageIsFinal(msg) {
		payload[PayloadKeyFinal] = true
	}
	setContextUsagePayload(payload, msg.ContextUsage)
	setTokenUsagePayload(payload, msg.Usage)
	outMsg := newMessage(TypeMessageCreate, payload)

	if err := c.broadcastToSession(msg.ChatID, outMsg); err != nil {
		return nil, err
	}
	if isToolFeedback {
		if c.hasSessionConnections(msg.ChatID) {
			c.RecordToolFeedbackMessage(msg.ChatID, msgID, msg.Content)
		}
	} else if hasTrackedMsg && outboundMessageFinalizesTrackedToolFeedback(msg) {
		c.dismissTrackedToolFeedbackMessage(ctx, msg.ChatID, trackedMsgID)
	}
	return []string{msgID}, nil
}

// EditMessage implements channels.MessageEditor.
func (c *PicoChannel) EditMessage(ctx context.Context, chatID string, messageID string, content string) error {
	return c.editMessage(ctx, chatID, messageID, content, nil)
}

func (c *PicoChannel) EditMessageWithPayload(
	ctx context.Context,
	chatID string,
	messageID string,
	payload map[string]any,
) error {
	return c.editMessagePayload(ctx, chatID, messageID, payload, nil)
}

// DeleteMessage implements channels.MessageDeleter.
func (c *PicoChannel) DeleteMessage(ctx context.Context, chatID string, messageID string) error {
	outMsg := newMessage(TypeMessageDelete, map[string]any{
		"message_id": messageID,
	})
	return c.broadcastToSession(chatID, outMsg)
}

func (c *PicoChannel) currentToolFeedbackMessage(chatID string) (string, bool) {
	return c.CurrentToolFeedbackMessage(chatID)
}

// DismissToolFeedbackMessage overrides the promoted ToolFeedbackTracker method
// to use the pico-specific deleteMessageFn which supports test injection.
func (c *PicoChannel) DismissToolFeedbackMessage(ctx context.Context, chatID string) {
	msgID, ok := c.CurrentToolFeedbackMessage(chatID)
	if !ok {
		return
	}
	c.dismissTrackedToolFeedbackMessage(ctx, chatID, msgID)
}

func (c *PicoChannel) dismissTrackedToolFeedbackMessage(ctx context.Context, chatID, messageID string) {
	if strings.TrimSpace(chatID) == "" || strings.TrimSpace(messageID) == "" {
		return
	}
	c.ClearToolFeedbackMessage(chatID)
	deleteFn := c.deleteMessageFn
	if deleteFn == nil {
		deleteFn = c.DeleteMessage
	}
	_ = deleteFn(ctx, chatID, messageID)
}

func (c *PicoChannel) finalizeTrackedToolFeedbackMessage(
	ctx context.Context,
	chatID string,
	content string,
	editFn func(context.Context, string, string, map[string]any, *bus.ContextUsage) error,
	payload map[string]any,
	contextUsage *bus.ContextUsage,
) ([]string, bool) {
	msgID, baseContent, ok := c.TakeToolFeedbackMessage(chatID)
	if !ok || editFn == nil {
		return nil, false
	}
	if payload == nil {
		payload = map[string]any{
			PayloadKeyContent: content,
		}
	}
	if _, ok := payload[PayloadKeyContent]; !ok {
		payload[PayloadKeyContent] = content
	}
	if err := editFn(ctx, chatID, msgID, payload, contextUsage); err != nil {
		c.RecordToolFeedbackMessage(chatID, msgID, baseContent)
		return nil, false
	}
	return []string{msgID}, true
}

func (c *PicoChannel) FinalizeToolFeedbackMessage(ctx context.Context, msg bus.OutboundMessage) ([]string, bool) {
	if !outboundMessageFinalizesTrackedToolFeedback(msg) {
		return nil, false
	}
	payload := map[string]any{
		PayloadKeyContent: msg.Content,
	}
	if modelName := strings.TrimSpace(msg.Context.Raw[PayloadKeyModelName]); modelName != "" {
		payload[PayloadKeyModelName] = modelName
	}
	if outboundMessageIsFinal(msg) {
		payload[PayloadKeyFinal] = true
	}
	return c.finalizeTrackedToolFeedbackMessage(
		ctx,
		msg.ChatID,
		msg.Content,
		c.editMessagePayload,
		payload,
		msg.ContextUsage,
	)
}

// StartTyping implements channels.TypingCapable.
//
// The activity event is sent even when no client is attached to this session,
// so the sidebar can show a running indicator for background conversations.
// The returned stop function is always registered and emits the matching
// activity event when the turn ends.
func (c *PicoChannel) StartTyping(ctx context.Context, chatID string) (func(), error) {
	sessionID := picoSessionID(chatID)
	startedAt := time.Now().UnixMilli()
	c.recordTypingStart(sessionID, startedAt)

	startMsg := newMessage(TypeTypingStart, map[string]any{
		PayloadKeyStartedAt: startedAt,
	})
	// No session client is not an error: the all-sessions observer still needs
	// the start event.
	_ = c.broadcastToSession(chatID, startMsg)
	return func() {
		c.clearTypingStart(sessionID, startedAt)
		stopMsg := newMessage(TypeTypingStop, nil)
		c.broadcastToSession(chatID, stopMsg)
	}, nil
}

// picoSessionID extracts the Pico session ID from a channel chat ID.
func picoSessionID(chatID string) string {
	return strings.TrimPrefix(chatID, "pico:")
}

func (c *PicoChannel) recordTypingStart(sessionID string, startedAt int64) {
	if sessionID == "" || sessionID == allSessionsSessionID {
		return
	}
	c.typingMu.Lock()
	if c.typingStartedAt == nil {
		c.typingStartedAt = make(map[string]int64)
	}
	c.typingStartedAt[sessionID] = startedAt
	c.typingMu.Unlock()
}

func (c *PicoChannel) clearTypingStart(sessionID string, startedAt int64) {
	if sessionID == "" || sessionID == allSessionsSessionID {
		return
	}
	c.typingMu.Lock()
	if c.typingStartedAt[sessionID] == startedAt {
		delete(c.typingStartedAt, sessionID)
	}
	c.typingMu.Unlock()
}

func (c *PicoChannel) typingSnapshot() map[string]int64 {
	c.typingMu.Lock()
	defer c.typingMu.Unlock()
	if len(c.typingStartedAt) == 0 {
		return nil
	}
	snapshot := make(map[string]int64, len(c.typingStartedAt))
	for sessionID, startedAt := range c.typingStartedAt {
		snapshot[sessionID] = startedAt
	}
	return snapshot
}

// sendTypingSnapshot replays active turn state to a newly connected client so
// the Web UI keeps showing "Working for…" after a page refresh.
func (c *PicoChannel) sendTypingSnapshot(pc *picoConn) {
	if pc == nil {
		return
	}
	if pc.sessionID == allSessionsSessionID {
		for sessionID, startedAt := range c.typingSnapshot() {
			activity := newMessage(TypeSessionActivity, map[string]any{
				PayloadKeyEvent:     TypeTypingStart,
				PayloadKeyStartedAt: startedAt,
			})
			activity.SessionID = sessionID
			_ = pc.writeJSON(activity)
		}
		return
	}
	if pc.sessionID == "" {
		return
	}
	if startedAt, ok := c.typingSnapshot()[pc.sessionID]; ok {
		snapshot := newMessage(TypeTypingStart, map[string]any{
			PayloadKeyStartedAt: startedAt,
		})
		snapshot.SessionID = pc.sessionID
		_ = pc.writeJSON(snapshot)
	}
}

// SetCompactionState implements channels.CompactionStateCapable. It broadcasts
// an ephemeral session-scoped state update so the Web UI can render a
// "Compacting..." divider while context summarization is running and a
// "Context compacted" marker once it finishes.
func (c *PicoChannel) SetCompactionState(ctx context.Context, chatID string, state channels.CompactionState) error {
	msg := newMessage(TypeSessionCompaction, map[string]any{
		PayloadKeyCompactionPhase: string(state),
	})
	msg.ID = uuid.New().String()
	return c.broadcast(chatID, msg)
}

// SetContextUsage implements channels.ContextUsageCapable. It broadcasts an
// ephemeral session-scoped snapshot so the Web UI context ring can grow with
// the turn instead of waiting for the final message.
func (c *PicoChannel) SetContextUsage(_ context.Context, chatID string, usage *bus.ContextUsage) error {
	if usage == nil {
		return nil
	}
	payload := make(map[string]any, 1)
	setContextUsagePayload(payload, usage)
	return c.broadcast(chatID, newMessage(TypeContextUsage, payload))
}

// SendPlaceholder implements channels.PlaceholderCapable.
// It sends a placeholder message via the Pico Protocol that will later be
// edited to the actual response via EditMessage (channels.MessageEditor).
func (c *PicoChannel) SendPlaceholder(ctx context.Context, chatID string) (string, error) {
	if !c.bc.Placeholder.Enabled {
		return "", nil
	}

	text := c.bc.Placeholder.GetRandomText()

	msgID := uuid.New().String()
	outMsg := newMessage(TypeMessageCreate, map[string]any{
		PayloadKeyContent:     text,
		PayloadKeyPlaceholder: true,
		"message_id":          msgID,
	})

	if err := c.broadcastToSession(chatID, outMsg); err != nil {
		return "", err
	}

	return msgID, nil
}

// BeginStream implements channels.StreamingCapable for Pico WebUI.
func (c *PicoChannel) BeginStream(ctx context.Context, chatID string) (channels.Streamer, error) {
	if c == nil || c.config == nil || !c.config.Streaming.Enabled {
		return nil, fmt.Errorf("streaming disabled in config")
	}
	if !c.IsRunning() {
		return nil, channels.ErrNotRunning
	}
	streamCfg := c.config.Streaming.WithDefaults(0, 1)
	return &picoStreamer{
		channel:          c,
		chatID:           chatID,
		throttleInterval: time.Duration(streamCfg.ThrottleSeconds) * time.Second,
		minGrowth:        streamCfg.MinGrowthChars,
	}, nil
}

type picoStreamer struct {
	channel          *PicoChannel
	chatID           string
	modelName        string
	turnUsage        *bus.TokenUsage
	messageID        string
	reasoningID      string
	throttleInterval time.Duration
	minGrowth        int
	lastLen          int
	lastAt           time.Time
	lastContent      string
	reasoningLastLen int
	reasoningLastAt  time.Time
	reasoningContent string
	mu               sync.Mutex
}

func (s *picoStreamer) SetModelName(modelName string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.modelName = strings.TrimSpace(modelName)
}

// SetTurnUsage records the real per-turn LLM token usage to emit on finalize.
func (s *picoStreamer) SetTurnUsage(usage bus.TokenUsage) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u := usage
	s.turnUsage = &u
}

func (s *picoStreamer) Update(ctx context.Context, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updateLocked(ctx, content, false, nil, false)
}

func (s *picoStreamer) Finalize(ctx context.Context, content string) error {
	return s.FinalizeWithContext(ctx, content, nil)
}

func (s *picoStreamer) FinalizeWithContext(ctx context.Context, content string, contextUsage *bus.ContextUsage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updateLocked(ctx, content, true, contextUsage, true)
}

func (s *picoStreamer) UpdateReasoning(ctx context.Context, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updateReasoningLocked(ctx, content, false)
}

func (s *picoStreamer) FinalizeReasoning(ctx context.Context, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updateReasoningLocked(ctx, content, true)
}

func (s *picoStreamer) Cancel(ctx context.Context) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.channel == nil || s.messageID == "" {
		if s.channel != nil && s.reasoningID != "" {
			_ = s.channel.DeleteMessage(ctx, s.chatID, s.reasoningID)
			s.reasoningID = ""
		}
		return
	}
	_ = s.channel.DeleteMessage(ctx, s.chatID, s.messageID)
	s.messageID = ""
	if s.reasoningID != "" {
		_ = s.channel.DeleteMessage(ctx, s.chatID, s.reasoningID)
		s.reasoningID = ""
	}
}

func (s *picoStreamer) updateLocked(
	ctx context.Context,
	content string,
	force bool,
	contextUsage *bus.ContextUsage,
	final bool,
) error {
	if s == nil || s.channel == nil {
		return fmt.Errorf("streamer is not initialized")
	}
	if strings.TrimSpace(content) == "" && s.messageID == "" {
		return nil
	}

	now := time.Now()
	contentLen := len([]rune(content))
	if s.messageID != "" && !force {
		growth := contentLen - s.lastLen
		if now.Sub(s.lastAt) < s.throttleInterval || growth < s.minGrowth {
			return nil
		}
	}

	return s.sendLocked(ctx, content, contextUsage, final)
}

func (s *picoStreamer) updateReasoningLocked(ctx context.Context, content string, force bool) error {
	if s == nil || s.channel == nil {
		return fmt.Errorf("streamer is not initialized")
	}
	if strings.TrimSpace(content) == "" && s.reasoningID == "" {
		return nil
	}

	now := time.Now()
	contentLen := len([]rune(content))
	if s.reasoningID != "" && !force {
		growth := contentLen - s.reasoningLastLen
		if now.Sub(s.reasoningLastAt) < s.throttleInterval || growth < s.minGrowth {
			return nil
		}
	}

	return s.sendReasoningLocked(ctx, content)
}

func (s *picoStreamer) sendLocked(
	ctx context.Context,
	content string,
	contextUsage *bus.ContextUsage,
	final bool,
) error {
	now := time.Now()
	contentLen := len([]rune(content))

	if s.messageID == "" {
		s.messageID = uuid.New().String()
		payload := map[string]any{
			PayloadKeyContent: content,
			"message_id":      s.messageID,
		}
		if s.modelName != "" {
			payload[PayloadKeyModelName] = s.modelName
		}
		if final {
			payload[PayloadKeyFinal] = true
		}
		setContextUsagePayload(payload, contextUsage)
		setTokenUsagePayload(payload, s.turnUsage)
		outMsg := newMessage(TypeMessageCreate, payload)
		if err := s.channel.broadcast(s.chatID, outMsg); err != nil {
			return err
		}
	} else if content != s.lastContent || contextUsage != nil {
		payload := map[string]any{
			PayloadKeyContent: content,
			"message_id":      s.messageID,
		}
		if s.modelName != "" {
			payload[PayloadKeyModelName] = s.modelName
		}
		if final {
			payload[PayloadKeyFinal] = true
		}
		setTokenUsagePayload(payload, s.turnUsage)
		if err := s.channel.editMessagePayload(ctx, s.chatID, s.messageID, payload, contextUsage); err != nil {
			return err
		}
	}

	s.lastContent = content
	s.lastLen = contentLen
	s.lastAt = now
	return nil
}

func (s *picoStreamer) sendReasoningLocked(ctx context.Context, content string) error {
	now := time.Now()
	contentLen := len([]rune(content))

	if s.reasoningID == "" {
		s.reasoningID = uuid.New().String()
		payload := map[string]any{
			PayloadKeyContent: content,
			"message_id":      s.reasoningID,
			PayloadKeyKind:    MessageKindThought,
			PayloadKeyThought: true,
		}
		if s.modelName != "" {
			payload[PayloadKeyModelName] = s.modelName
		}
		outMsg := newMessage(TypeMessageCreate, payload)
		if err := s.channel.broadcastToSession(s.chatID, outMsg); err != nil {
			return err
		}
	} else if content != s.reasoningContent {
		payload := map[string]any{
			PayloadKeyContent: content,
			"message_id":      s.reasoningID,
			PayloadKeyKind:    MessageKindThought,
			PayloadKeyThought: true,
		}
		if s.modelName != "" {
			payload[PayloadKeyModelName] = s.modelName
		}
		outMsg := newMessage(TypeMessageUpdate, payload)
		if err := s.channel.broadcastToSession(s.chatID, outMsg); err != nil {
			return err
		}
	}

	s.reasoningContent = content
	s.reasoningLastLen = contentLen
	s.reasoningLastAt = now
	return nil
}

// SendMedia implements channels.MediaSender for the Pico web UI.
// Media is delivered as a normal assistant message carrying structured
// attachments plus an authenticated same-origin download URL.
func (c *PicoChannel) SendMedia(ctx context.Context, msg bus.OutboundMediaMessage) ([]string, error) {
	if !c.IsRunning() {
		return nil, channels.ErrNotRunning
	}
	trackedMsgID, hasTrackedMsg := c.currentToolFeedbackMessage(msg.ChatID)

	store := c.GetMediaStore()
	if store == nil {
		return nil, fmt.Errorf("no media store available: %w", channels.ErrSendFailed)
	}

	attachments := make([]map[string]any, 0, len(msg.Parts))
	caption := ""

	for _, part := range msg.Parts {
		localPath, meta, err := store.ResolveWithMeta(part.Ref)
		if err != nil {
			logger.ErrorCF("pico", "Failed to resolve media ref", map[string]any{
				"ref":   part.Ref,
				"error": err.Error(),
			})
			continue
		}

		filename := strings.TrimSpace(part.Filename)
		if filename == "" {
			filename = strings.TrimSpace(meta.Filename)
		}
		if filename == "" {
			filename = filepath.Base(localPath)
		}

		contentType := strings.TrimSpace(part.ContentType)
		if contentType == "" {
			contentType = strings.TrimSpace(meta.ContentType)
		}
		if contentType == "" {
			contentType = "application/octet-stream"
		}

		attachmentType := strings.TrimSpace(part.Type)
		if attachmentType == "" {
			attachmentType = picoInferAttachmentType(filename, contentType)
		}

		attachmentURL, err := picoDownloadURLForRef(part.Ref)
		if err != nil {
			logger.ErrorCF("pico", "Failed to build media download URL", map[string]any{
				"ref":   part.Ref,
				"error": err.Error(),
			})
			continue
		}

		attachments = append(attachments, map[string]any{
			"type":         attachmentType,
			"url":          attachmentURL,
			"filename":     filename,
			"content_type": contentType,
		})

		if caption == "" && strings.TrimSpace(part.Caption) != "" {
			caption = strings.TrimSpace(part.Caption)
		}
	}

	if len(attachments) == 0 {
		return nil, fmt.Errorf("no deliverable media parts: %w", channels.ErrSendFailed)
	}

	msgID := uuid.New().String()
	outMsg := newMessage(TypeMessageCreate, map[string]any{
		PayloadKeyContent: caption,
		"attachments":     attachments,
		"message_id":      msgID,
	})
	if modelName := strings.TrimSpace(msg.Context.Raw[PayloadKeyModelName]); modelName != "" {
		outMsg.Payload[PayloadKeyModelName] = modelName
	}

	if err := c.broadcastToSession(msg.ChatID, outMsg); err != nil {
		return nil, err
	}
	if hasTrackedMsg {
		c.dismissTrackedToolFeedbackMessage(ctx, msg.ChatID, trackedMsgID)
	}

	return []string{msgID}, nil
}

func picoDownloadURLForRef(ref string) (string, error) {
	refID, err := picoMediaRefID(ref)
	if err != nil {
		return "", err
	}
	return "/pico/media/" + url.PathEscape(refID), nil
}

func picoMediaRefID(ref string) (string, error) {
	refID := strings.TrimSpace(strings.TrimPrefix(ref, "media://"))
	if refID == "" || strings.Contains(refID, "/") {
		return "", fmt.Errorf("invalid media ref %q", ref)
	}
	return refID, nil
}

func picoInferAttachmentType(filename, contentType string) string {
	contentType = strings.ToLower(strings.TrimSpace(contentType))
	filename = strings.ToLower(strings.TrimSpace(filename))

	switch {
	case strings.HasPrefix(contentType, "image/"):
		return "image"
	case strings.HasPrefix(contentType, "audio/"):
		return "audio"
	case strings.HasPrefix(contentType, "video/"):
		return "video"
	}

	switch ext := filepath.Ext(filename); ext {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp", ".svg":
		return "image"
	case ".mp3", ".wav", ".ogg", ".m4a", ".flac", ".aac", ".wma", ".opus":
		return "audio"
	case ".mp4", ".avi", ".mov", ".webm", ".mkv":
		return "video"
	default:
		return "file"
	}
}

func picoAllowsInlineDisplay(filename, contentType string) bool {
	contentType = strings.ToLower(strings.TrimSpace(contentType))
	filename = strings.ToLower(strings.TrimSpace(filename))

	if strings.Contains(contentType, "svg") || filepath.Ext(filename) == ".svg" {
		return false
	}

	return picoInferAttachmentType(filename, contentType) == "image"
}

func (c *PicoChannel) handleMediaDownload(w http.ResponseWriter, r *http.Request) {
	if !c.IsRunning() {
		http.Error(w, "channel not running", http.StatusServiceUnavailable)
		return
	}
	if !c.authenticate(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	refID := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/pico/media/"), "/"))
	if refID == "" {
		http.NotFound(w, r)
		return
	}

	store := c.GetMediaStore()
	if store == nil {
		http.Error(w, "media store unavailable", http.StatusServiceUnavailable)
		return
	}

	localPath, meta, err := store.ResolveWithMeta("media://" + refID)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	file, err := os.Open(localPath)
	if err != nil {
		http.Error(w, "failed to open media", http.StatusInternalServerError)
		return
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		http.Error(w, "failed to stat media", http.StatusInternalServerError)
		return
	}

	filename := strings.TrimSpace(meta.Filename)
	if filename == "" {
		filename = filepath.Base(localPath)
	}
	contentType := strings.TrimSpace(meta.ContentType)
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	dispositionType := "attachment"
	if picoAllowsInlineDisplay(filename, contentType) {
		dispositionType = "inline"
	}

	if cd := mime.FormatMediaType(dispositionType, map[string]string{"filename": filename}); cd != "" {
		w.Header().Set("Content-Disposition", cd)
	}
	w.Header().Set("Content-Type", contentType)
	http.ServeContent(w, r, filename, info.ModTime(), file)
}

// broadcast routes through broadcastFn when set (tests), else broadcastToSession.
func (c *PicoChannel) broadcast(chatID string, msg PicoMessage) error {
	if c.broadcastFn != nil {
		return c.broadcastFn(chatID, msg)
	}
	return c.broadcastToSession(chatID, msg)
}

// broadcastSessionActivity sends a lightweight activity event to all-sessions
// observer connections. Session-specific messages are still delivered only to
// clients connected to that session.
func (c *PicoChannel) broadcastSessionActivity(sessionID string, msg PicoMessage) {
	if sessionID == "" || sessionID == allSessionsSessionID {
		return
	}

	// Context-window snapshots are UI state, not turn lifecycle signals.
	if msg.Type == TypeContextUsage {
		return
	}

	// Tool cards are content updates, not turn lifecycle signals. Plugin hooks
	// can publish them after the final response, so forwarding them as generic
	// message activity would incorrectly mark a completed session as running.
	kind, _ := msg.Payload[PayloadKeyKind].(string)
	if strings.EqualFold(strings.TrimSpace(kind), MessageKindToolCalls) ||
		strings.EqualFold(strings.TrimSpace(kind), MessageKindToolResult) {
		return
	}

	payload := map[string]any{
		PayloadKeyEvent: msg.Type,
	}
	if final, _ := msg.Payload[PayloadKeyFinal].(bool); final {
		payload[PayloadKeyFinal] = true
	}
	if startedAt, ok := msg.Payload[PayloadKeyStartedAt]; ok {
		payload[PayloadKeyStartedAt] = startedAt
	}
	activity := newMessage(TypeSessionActivity, payload)
	activity.SessionID = sessionID

	for _, pc := range c.sessionConnectionsSnapshot(allSessionsSessionID) {
		if err := pc.writeJSON(activity); err != nil {
			logger.DebugCF("pico", "Write session activity failed", map[string]any{
				"conn_id": pc.id,
				"error":   err.Error(),
			})
		}
	}
}

// broadcastToSession sends a message to all connections with a matching session.
func (c *PicoChannel) broadcastToSession(chatID string, msg PicoMessage) error {
	// chatID format: "pico:<sessionID>"
	sessionID := strings.TrimPrefix(chatID, "pico:")
	msg.SessionID = sessionID

	var sent bool
	for _, pc := range c.sessionConnectionsSnapshot(sessionID) {
		if err := pc.writeJSON(msg); err != nil {
			logger.DebugCF("pico", "Write to connection failed", map[string]any{
				"conn_id": pc.id,
				"error":   err.Error(),
			})
		} else {
			sent = true
		}
	}

	// Activity is observer-only: it never carries message content and is sent
	// even when no client is attached to this specific session.
	c.broadcastSessionActivity(sessionID, msg)

	if !sent {
		// Ephemeral UI activity (tool cards, thoughts, compaction/typing state)
		// has no recipient when nobody is connected; ignoring it is not a send
		// failure. User-facing content still reports the disconnected session so
		// callers like cron can queue it for later delivery.
		if picoMessageIsActivityOnly(msg) {
			return nil
		}
		return fmt.Errorf(
			"no active connections for session %s: %w: %w",
			sessionID,
			channels.ErrSendFailed,
			channels.ErrRecipientUnavailable,
		)
	}
	return nil
}

// handleWebSocket upgrades the HTTP connection and manages the WebSocket lifecycle.
func (c *PicoChannel) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	if !c.IsRunning() {
		http.Error(w, "channel not running", http.StatusServiceUnavailable)
		return
	}

	// Authenticate
	if !c.authenticate(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// Check connection limit
	maxConns := c.config.MaxConnections
	if maxConns <= 0 {
		maxConns = 100
	}
	if c.currentConnCount() >= maxConns {
		http.Error(w, "too many connections", http.StatusServiceUnavailable)
		return
	}

	// Determine session ID from query param or generate one. The all_sessions
	// observer connection is indexed under a reserved ID and only receives
	// lightweight session.activity events.
	sessionID := strings.TrimSpace(r.URL.Query().Get("session_id"))
	allSessions := r.URL.Query().Get("all_sessions")
	if allSessions == "1" || strings.EqualFold(allSessions, "true") {
		sessionID = allSessionsSessionID
	} else if sessionID == allSessionsSessionID {
		http.Error(w, "invalid session_id", http.StatusBadRequest)
		return
	} else if sessionID == "" {
		sessionID = uuid.New().String()
	}

	// Echo the matched subprotocol back so the browser accepts the upgrade.
	var responseHeader http.Header
	if proto := c.matchedSubprotocol(r); proto != "" {
		responseHeader = http.Header{"Sec-WebSocket-Protocol": {proto}}
	}

	conn, err := c.upgrader.Upgrade(w, r, responseHeader)
	if err != nil {
		logger.ErrorCF("pico", "WebSocket upgrade failed", map[string]any{
			"error": err.Error(),
		})
		return
	}

	pc, err := c.createAndAddConnection(conn, sessionID, maxConns)
	if err != nil {
		_ = conn.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseTryAgainLater, "too many connections"),
			time.Now().Add(2*time.Second),
		)
		_ = conn.Close()
		return
	}

	logger.InfoCF("pico", "WebSocket client connected", map[string]any{
		"conn_id":    pc.id,
		"session_id": sessionID,
	})

	c.sendTypingSnapshot(pc)

	go c.readLoop(pc)
}

// authenticate checks the request for a valid token:
//  1. Authorization: Bearer <token> header
//  2. Sec-WebSocket-Protocol "token.<value>" (for browsers that can't set headers)
//  3. Query parameter "token" (only when AllowTokenQuery is on)
func (c *PicoChannel) authenticate(r *http.Request) bool {
	token := c.config.Token.String()
	if token == "" {
		return false
	}

	// Check Authorization header
	auth := r.Header.Get("Authorization")
	if after, ok := strings.CutPrefix(auth, "Bearer "); ok {
		if after == token {
			return true
		}
	}

	// Check Sec-WebSocket-Protocol subprotocol ("token.<value>")
	if c.matchedSubprotocol(r) != "" {
		return true
	}

	// Check query parameter only when explicitly allowed
	if c.config.AllowTokenQuery {
		if r.URL.Query().Get("token") == token {
			return true
		}
	}

	return false
}

// matchedSubprotocol returns the "token.<value>" subprotocol that matches
// the configured token, or "" if none do.
func (c *PicoChannel) matchedSubprotocol(r *http.Request) string {
	token := c.config.Token.String()
	for _, proto := range websocket.Subprotocols(r) {
		if after, ok := strings.CutPrefix(proto, "token."); ok && after == token {
			return proto
		}
	}
	return ""
}

// readLoop reads messages from a WebSocket connection.
func (c *PicoChannel) readLoop(pc *picoConn) {
	defer func() {
		pc.close()
		if removed := c.removeConnection(pc.id); removed != nil {
			logger.InfoCF("pico", "WebSocket client disconnected", map[string]any{
				"conn_id":    removed.id,
				"session_id": removed.sessionID,
			})
		}
	}()

	readTimeout := time.Duration(c.config.ReadTimeout) * time.Second
	if readTimeout <= 0 {
		readTimeout = 60 * time.Second
	}

	_ = pc.conn.SetReadDeadline(time.Now().Add(readTimeout))
	pc.conn.SetPongHandler(func(appData string) error {
		_ = pc.conn.SetReadDeadline(time.Now().Add(readTimeout))
		return nil
	})

	// Start ping ticker
	pingInterval := time.Duration(c.config.PingInterval) * time.Second
	if pingInterval <= 0 {
		pingInterval = 30 * time.Second
	}
	go c.pingLoop(pc, pingInterval)

	for {
		select {
		case <-c.ctx.Done():
			return
		default:
		}

		_, rawMsg, err := pc.conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseNormalClosure) {
				logger.DebugCF("pico", "WebSocket read error", map[string]any{
					"conn_id": pc.id,
					"error":   err.Error(),
				})
			}
			return
		}

		_ = pc.conn.SetReadDeadline(time.Now().Add(readTimeout))

		var msg PicoMessage
		if err := json.Unmarshal(rawMsg, &msg); err != nil {
			errMsg := newError("invalid_message", "failed to parse message")
			pc.writeJSON(errMsg)
			continue
		}

		c.handleMessage(pc, msg)
	}
}

// pingLoop sends periodic ping frames to keep the connection alive.
func (c *PicoChannel) pingLoop(pc *picoConn, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-c.ctx.Done():
			return
		case <-ticker.C:
			if pc.closed.Load() {
				return
			}
			err := pc.conn.WriteMessage(websocket.PingMessage, nil)
			if err != nil {
				return
			}
		}
	}
}

// handleMessage processes an inbound Pico Protocol message.
func (c *PicoChannel) handleMessage(pc *picoConn, msg PicoMessage) {
	switch msg.Type {
	case TypePing:
		pong := newMessage(TypePong, nil)
		pong.ID = msg.ID
		pc.writeJSON(pong)

	case TypeMessageSend:
		c.handleMessageSend(pc, msg)

	case TypeMediaSend:
		c.handleMessageSend(pc, msg)

	default:
		errMsg := newError("unknown_type", fmt.Sprintf("unknown message type: %s", msg.Type))
		pc.writeJSON(errMsg)
	}
}

// handleMessageSend processes an inbound message.send from a client.
func (c *PicoChannel) handleMessageSend(pc *picoConn, msg PicoMessage) {
	if pc.sessionID == allSessionsSessionID {
		pc.writeJSON(newError("read_only", "all-sessions connections are read-only"))
		return
	}

	content, _ := msg.Payload["content"].(string)
	media, err := parseInlineImageMedia(msg.Payload)
	if err != nil {
		errMsg := newErrorWithPayload("invalid_media", err.Error(), map[string]any{
			"request_id": msg.ID,
		})
		pc.writeJSON(errMsg)
		return
	}
	audioAttachments, err := parseInlineAudioAttachments(msg.Payload["attachments"])
	if err != nil {
		pc.writeJSON(newErrorWithPayload("invalid_media", err.Error(), map[string]any{
			"request_id": msg.ID,
		}))
		return
	}
	attachmentsToStore, err := picoAttachmentsToStore(msg.Payload["attachments"], media)
	if err != nil {
		pc.writeJSON(newErrorWithPayload("invalid_media", err.Error(), map[string]any{
			"request_id": msg.ID,
		}))
		return
	}

	sessionID := msg.SessionID
	if sessionID == "" {
		sessionID = pc.sessionID
	}

	chatID := "pico:" + sessionID

	// Voice notes are registered with the media store so the agent can
	// transcribe them before the turn starts, like other channels do.
	audioMedia, err := c.storeInlineAudioAttachments(
		channels.BuildMediaScope("pico", chatID, msg.ID),
		audioAttachments,
	)
	if err != nil {
		pc.writeJSON(newErrorWithPayload("upload_failed", err.Error(), map[string]any{
			"request_id": msg.ID,
		}))
		return
	}
	content = appendAudioAnnotations(content, audioAttachments)
	media = append(media, audioMedia...)

	// Persisting uploads needs a workspace to write into. When none is
	// configured, fall back to forwarding the inline media as-is instead of
	// rejecting the message.
	if strings.TrimSpace(c.workspace) != "" {
		uploadedFiles, storeErr := c.storeInlineAttachments(attachmentsToStore)
		if storeErr != nil {
			pc.writeJSON(newErrorWithPayload("upload_failed", storeErr.Error(), map[string]any{
				"request_id": msg.ID,
			}))
			return
		}
		if len(uploadedFiles) > 0 {
			media = audioMedia
			content = appendUploadedFiles(content, uploadedFiles)
		}
	}

	if strings.TrimSpace(content) == "" && len(media) == 0 {
		errMsg := newErrorWithPayload("empty_content", "message content is empty", map[string]any{
			"request_id": msg.ID,
		})
		pc.writeJSON(errMsg)
		return
	}

	senderID := "pico-user"

	metadata := map[string]string{
		"platform":   "pico",
		"session_id": sessionID,
		"conn_id":    pc.id,
	}

	logger.DebugCF("pico", "Received message", map[string]any{
		"session_id": sessionID,
		"preview":    textutil.TruncateRunes(content, 50),
		"media":      len(media),
	})

	sender := bus.SenderInfo{
		Platform:    "pico",
		PlatformID:  senderID,
		CanonicalID: identity.BuildCanonicalID("pico", senderID),
	}

	if !c.IsAllowedSender(sender) {
		return
	}

	inboundCtx := bus.InboundContext{
		Channel:   "pico",
		ChatID:    chatID,
		ChatType:  "direct",
		SenderID:  senderID,
		MessageID: msg.ID,
		Raw:       metadata,
	}

	c.HandleInboundContext(c.ctx, chatID, content, media, inboundCtx, sender)
}

func picoAttachmentsToStore(raw any, mediaURLs []string) ([]any, error) {
	attachments := make([]any, 0, len(mediaURLs))
	seenURLs := make(map[string]struct{}, len(mediaURLs))
	if values, ok := raw.([]any); ok {
		for _, value := range values {
			attachment, ok := value.(map[string]any)
			if !ok {
				continue
			}
			kind, _ := attachment["type"].(string)
			kind = strings.ToLower(strings.TrimSpace(kind))
			if kind != "image" && kind != "file" {
				continue
			}
			dataURL, err := inlineImageValue(attachment)
			if err != nil {
				return nil, err
			}
			seenURLs[dataURL] = struct{}{}
			attachments = append(attachments, attachment)
		}
	}

	for i, dataURL := range mediaURLs {
		if _, exists := seenURLs[dataURL]; exists {
			continue
		}
		header, _, _ := strings.Cut(dataURL, ",")
		mediaType, _, _ := strings.Cut(strings.TrimPrefix(header, "data:"), ";")
		kind := "file"
		if _, isImage := allowedInlineImageMIMETypes[mediaType]; isImage {
			kind = "image"
		}
		filename := fmt.Sprintf("attachment-%d", i+1)
		if extensions, _ := mime.ExtensionsByType(mediaType); len(extensions) > 0 {
			filename += extensions[0]
		}
		attachments = append(attachments, map[string]any{
			"type":     kind,
			"filename": filename,
			"url":      dataURL,
		})
	}
	return attachments, nil
}

func appendUploadedFiles(content string, files []picoUploadedFile) string {
	paths := make([]picoUploadedFile, 0, len(files))
	for _, file := range files {
		paths = append(paths, picoUploadedFile{Filename: file.Filename, Path: file.Path, Type: file.Type})
	}
	serialized, _ := json.Marshal(paths)
	return content + "\n\n<uploaded_files>\n" + string(serialized) + "\n</uploaded_files>"
}

// parseInlineAudioAttachments extracts voice-note attachments carried as
// base64 data URLs. Audio is registered with the media store instead of the
// workspace so the agent can transcribe it before running the turn.
func parseInlineAudioAttachments(raw any) ([]picoInlineAudioAttachment, error) {
	if raw == nil {
		return nil, nil
	}

	values, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("attachments must be an array")
	}

	attachments := make([]picoInlineAudioAttachment, 0, len(values))
	for i, item := range values {
		attachment, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("attachments[%d]: attachment must be an object", i)
		}

		attachmentType, _ := attachment["type"].(string)
		attachmentType = strings.ToLower(strings.TrimSpace(attachmentType))
		if attachmentType != "audio" {
			continue
		}

		dataURL, err := inlineImageValue(attachment)
		if err != nil {
			return nil, fmt.Errorf("attachments[%d]: %w", i, err)
		}
		contentType, _, err := decodeInlineAttachmentDataURL(dataURL)
		if err != nil {
			return nil, fmt.Errorf("attachments[%d]: %w", i, err)
		}
		if _, allowed := allowedInlineAudioMIMETypes[contentType]; !allowed {
			return nil, fmt.Errorf("attachments[%d]: unsupported audio format: %s", i, contentType)
		}

		filename, _ := attachment["filename"].(string)
		attachments = append(attachments, picoInlineAudioAttachment{
			DataURL:     dataURL,
			Filename:    picoAudioFilename(filename, contentType),
			ContentType: contentType,
		})
	}

	return attachments, nil
}

func appendAudioAnnotations(content string, attachments []picoInlineAudioAttachment) string {
	if len(attachments) == 0 {
		return content
	}

	tags := make([]string, 0, len(attachments))
	for _, attachment := range attachments {
		tags = append(tags, fmt.Sprintf("[audio: %s]", attachment.Filename))
	}
	tagLine := strings.Join(tags, " ")

	if strings.TrimSpace(content) == "" {
		return tagLine
	}
	return strings.TrimRight(content, " \t\r\n") + "\n" + tagLine
}

func picoAudioFilename(raw, contentType string) string {
	name := filepath.Base(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"))
	// Keep the name from breaking the [audio: ...] annotation that the agent
	// scans for when replacing voice notes with transcriptions.
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '[' || r == ']' {
			return '_'
		}
		return r
	}, name)
	if name == "" || name == "." || name == ".." || name == string(filepath.Separator) {
		name = "voice"
	}
	name = strings.TrimSuffix(name, filepath.Ext(name))
	if name == "" {
		name = "voice"
	}
	return name + picoAudioExtension(contentType)
}

func picoAudioExtension(contentType string) string {
	switch strings.ToLower(strings.TrimSpace(contentType)) {
	case "audio/webm":
		return ".webm"
	case "audio/ogg":
		return ".ogg"
	case "audio/mp4", "audio/x-m4a":
		return ".m4a"
	case "audio/mpeg":
		return ".mp3"
	case "audio/wav", "audio/x-wav":
		return ".wav"
	case "audio/flac":
		return ".flac"
	case "audio/aac":
		return ".aac"
	}
	if extensions, err := mime.ExtensionsByType(contentType); err == nil && len(extensions) > 0 {
		return extensions[0]
	}
	return ".bin"
}

func (c *PicoChannel) storeInlineAudioAttachments(
	scope string,
	attachments []picoInlineAudioAttachment,
) ([]string, error) {
	if len(attachments) == 0 {
		return nil, nil
	}

	store := c.GetMediaStore()
	if store == nil {
		// Without a media store there is no transcription pipeline; forward the
		// inline audio payload as-is rather than dropping the user's message.
		refs := make([]string, 0, len(attachments))
		for _, attachment := range attachments {
			refs = append(refs, attachment.DataURL)
		}
		return refs, nil
	}

	audioDir := filepath.Join(mediastore.TempDir(), "pico-audio")
	if err := os.MkdirAll(audioDir, 0o700); err != nil {
		return nil, fmt.Errorf("create audio directory: %w", err)
	}

	refs := make([]string, 0, len(attachments))
	for i, attachment := range attachments {
		_, data, err := decodeInlineAttachmentDataURL(attachment.DataURL)
		if err != nil {
			return nil, fmt.Errorf("attachments[%d]: %w", i, err)
		}
		localPath := filepath.Join(audioDir, uuid.NewString()+picoAudioExtension(attachment.ContentType))
		if writeErr := os.WriteFile(localPath, data, 0o600); writeErr != nil {
			return nil, fmt.Errorf("save audio attachment: %w", writeErr)
		}
		ref, err := store.Store(localPath, mediastore.MediaMeta{
			Filename:      attachment.Filename,
			ContentType:   attachment.ContentType,
			Source:        "pico",
			CleanupPolicy: mediastore.CleanupPolicyDeleteOnCleanup,
		}, scope)
		if err != nil {
			_ = os.Remove(localPath)
			return nil, fmt.Errorf("store audio attachment: %w", err)
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

func (c *PicoChannel) storeInlineAttachments(raw any) (files []picoUploadedFile, err error) {
	if raw == nil {
		return nil, nil
	}
	values, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("attachments must be an array")
	}
	if len(values) == 0 {
		return nil, nil
	}
	if strings.TrimSpace(c.workspace) == "" {
		return nil, fmt.Errorf("workspace is unavailable for saving uploaded files")
	}

	// ponytail: uploads persist so their workspace paths stay readable in later turns; add retention if storage growth becomes a concern.
	createdDirs := make([]string, 0, len(values))
	defer func() {
		if err != nil {
			for _, dir := range createdDirs {
				_ = os.RemoveAll(dir)
			}
		}
	}()

	workspace, err := filepath.Abs(c.workspace)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace: %w", err)
	}
	workspace, err = filepath.EvalSymlinks(workspace)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace: %w", err)
	}
	artifactDir := filepath.Join(workspace, ".artifacts")
	if err = os.Mkdir(artifactDir, 0o700); err != nil && !os.IsExist(err) {
		return nil, fmt.Errorf("create artifact directory: %w", err)
	}
	artifactDir, err = filepath.EvalSymlinks(artifactDir)
	if err != nil {
		return nil, fmt.Errorf("resolve artifact directory: %w", err)
	}
	if relative, relErr := filepath.Rel(workspace, artifactDir); relErr != nil || !filepath.IsLocal(relative) {
		return nil, fmt.Errorf("artifact directory is outside the workspace")
	}
	uploadDir := filepath.Join(artifactDir, "uploads")
	if err = os.Mkdir(uploadDir, 0o700); err != nil && !os.IsExist(err) {
		return nil, fmt.Errorf("create upload directory: %w", err)
	}
	uploadDir, err = filepath.EvalSymlinks(uploadDir)
	if err != nil {
		return nil, fmt.Errorf("resolve upload directory: %w", err)
	}
	if relative, relErr := filepath.Rel(workspace, uploadDir); relErr != nil || !filepath.IsLocal(relative) {
		return nil, fmt.Errorf("upload directory is outside the workspace")
	}

	for i, value := range values {
		attachment, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("attachments[%d]: attachment must be an object", i)
		}
		kind, _ := attachment["type"].(string)
		kind = strings.ToLower(strings.TrimSpace(kind))
		if kind != "image" && kind != "file" {
			continue
		}
		dataURL, valueErr := inlineImageValue(attachment)
		if valueErr != nil {
			return nil, fmt.Errorf("attachments[%d]: %w", i, valueErr)
		}
		_, data, decodeErr := decodeInlineAttachmentDataURL(dataURL)
		if decodeErr != nil {
			return nil, fmt.Errorf("attachments[%d]: %w", i, decodeErr)
		}

		filename, _ := attachment["filename"].(string)
		filename = filepath.Base(strings.ReplaceAll(strings.TrimSpace(filename), `\`, "/"))
		if filename == "" || filename == "." || filename == ".." || filename == string(filepath.Separator) {
			filename = fmt.Sprintf("attachment-%d", i+1)
		}
		dir := filepath.Join(uploadDir, uuid.NewString())
		if err = os.Mkdir(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create upload directory: %w", err)
		}
		createdDirs = append(createdDirs, dir)
		path := filepath.Join(dir, filename)
		if err = os.WriteFile(path, data, 0o600); err != nil {
			return nil, fmt.Errorf("save uploaded file: %w", err)
		}
		files = append(files, picoUploadedFile{
			Filename: filename,
			Path:     path,
			Type:     kind,
		})
	}
	return files, nil
}

func parseInlineImageMedia(payload map[string]any) ([]string, error) {
	if len(payload) == 0 {
		return nil, nil
	}

	media, err := parseInlineImageValues(payload["media"])
	if err != nil {
		return nil, err
	}

	attachments, err := parseInlineImageAttachments(payload["attachments"])
	if err != nil {
		return nil, err
	}
	media = append(media, attachments...)

	return media, nil
}

func parseInlineImageValues(raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	switch values := raw.(type) {
	case []any:
		media := make([]string, 0, len(values))
		for i, item := range values {
			value, err := inlineImageValue(item)
			if err != nil {
				return nil, fmt.Errorf("media[%d]: %w", i, err)
			}
			if err := validateInlineImageDataURL(value); err != nil {
				return nil, fmt.Errorf("media[%d]: %w", i, err)
			}
			media = append(media, value)
		}
		return media, nil
	case []string:
		media := make([]string, 0, len(values))
		for i, value := range values {
			value = strings.TrimSpace(value)
			if err := validateInlineImageDataURL(value); err != nil {
				return nil, fmt.Errorf("media[%d]: %w", i, err)
			}
			media = append(media, value)
		}
		return media, nil
	case string:
		value := strings.TrimSpace(values)
		if err := validateInlineImageDataURL(value); err != nil {
			return nil, err
		}
		return []string{value}, nil
	default:
		return nil, fmt.Errorf("media must be a string or array of strings")
	}
}

func parseInlineImageAttachments(raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}

	values, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("attachments must be an array")
	}

	media := make([]string, 0, len(values))
	for i, item := range values {
		attachment, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("attachments[%d]: attachment must be an object", i)
		}

		attachmentType, _ := attachment["type"].(string)
		attachmentType = strings.ToLower(strings.TrimSpace(attachmentType))
		if attachmentType != "" && attachmentType != "image" && attachmentType != "file" {
			continue
		}

		value, err := inlineImageValue(attachment)
		if err != nil {
			if attachmentType == "image" || attachmentType == "file" {
				return nil, fmt.Errorf("attachments[%d]: %w", i, err)
			}
			continue
		}
		if !strings.HasPrefix(value, "data:") {
			continue
		}
		if err := validateInlineImageDataURL(value); err != nil {
			return nil, fmt.Errorf("attachments[%d]: %w", i, err)
		}
		media = append(media, value)
	}
	return media, nil
}

func inlineImageValue(item any) (string, error) {
	switch value := item.(type) {
	case string:
		value = strings.TrimSpace(value)
		if value == "" {
			return "", fmt.Errorf("image payload is empty")
		}
		return value, nil
	case map[string]any:
		for _, key := range []string{"url", "data_url"} {
			if raw, ok := value[key].(string); ok && strings.TrimSpace(raw) != "" {
				return strings.TrimSpace(raw), nil
			}
		}
		return "", fmt.Errorf("image payload must include url or data_url")
	default:
		return "", fmt.Errorf("image payload must be a string or object")
	}
}

func validateInlineImageDataURL(mediaURL string) error {
	_, _, err := decodeInlineAttachmentDataURL(mediaURL)
	return err
}

func decodeInlineAttachmentDataURL(mediaURL string) (string, []byte, error) {
	if mediaURL == "" {
		return "", nil, fmt.Errorf("attachment payload is empty")
	}

	header, data, found := strings.Cut(mediaURL, ",")
	if !found || strings.TrimSpace(data) == "" {
		return "", nil, fmt.Errorf("attachment data URL is malformed")
	}
	if !strings.Contains(header, ";base64") {
		return "", nil, fmt.Errorf("attachment data URL must be base64 encoded")
	}
	mimeType, _, _ := strings.Cut(strings.TrimPrefix(header, "data:"), ";")
	_, isImage := allowedInlineImageMIMETypes[mimeType]
	_, isText := allowedInlineTextMIMETypes[mimeType]
	isText = isText || strings.HasPrefix(mimeType, "text/")
	_, isAudio := allowedInlineAudioMIMETypes[mimeType]
	if !isImage && !isText && !isAudio && mimeType != allowedInlinePDFMIMEType {
		return "", nil, fmt.Errorf("unsupported attachment format: %s", mimeType)
	}

	data = strings.TrimSpace(data)
	if base64.StdEncoding.DecodedLen(len(data)) > config.DefaultMaxMediaSize {
		return "", nil, fmt.Errorf("attachment exceeds %d byte limit", config.DefaultMaxMediaSize)
	}
	decoded, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return "", nil, fmt.Errorf("invalid base64 attachment data")
	}
	if mimeType == allowedInlinePDFMIMEType && !strings.HasPrefix(string(decoded), "%PDF-") {
		return "", nil, fmt.Errorf("invalid PDF signature")
	}

	return mimeType, decoded, nil
}

// setContextUsagePayload adds context window usage stats to a pico payload.
func setContextUsagePayload(payload map[string]any, u *bus.ContextUsage) {
	if u == nil {
		return
	}
	payload["context_usage"] = map[string]any{
		"used_tokens":         u.UsedTokens,
		"total_tokens":        u.TotalTokens,
		"history_tokens":      u.HistoryTokens,
		"compress_at_tokens":  u.CompressAtTokens,
		"summarize_at_tokens": u.SummarizeAtTokens,
		"used_percent":        u.UsedPercent,
	}
}

// setTokenUsagePayload attaches provider-reported usage carried on an outbound
// message, so non-streaming replies get the same badge as streamed ones.
func setTokenUsagePayload(payload map[string]any, usage *bus.TokenUsage) {
	if usage == nil {
		return
	}
	total := usage.TotalTokens
	if total <= 0 {
		total = usage.InputTokens + usage.OutputTokens
	}
	if usage.InputTokens <= 0 && usage.OutputTokens <= 0 && total <= 0 && usage.CostUSD <= 0 {
		return
	}
	block := map[string]any{
		"input_tokens":  usage.InputTokens,
		"output_tokens": usage.OutputTokens,
		"total_tokens":  total,
	}
	if usage.CacheReadTokens > 0 {
		block["cache_read_tokens"] = usage.CacheReadTokens
	}
	if usage.CacheCreationTokens > 0 {
		block["cache_creation_tokens"] = usage.CacheCreationTokens
	}
	if usage.CostUSD > 0 {
		block["cost_usd"] = usage.CostUSD
	}
	if usage.Requests > 0 {
		block["requests"] = usage.Requests
	}
	if usage.ContextTokens > 0 {
		block["context_tokens"] = usage.ContextTokens
	}
	if usage.DurationMS > 0 {
		block["duration_ms"] = usage.DurationMS
	}
	if usage.ElapsedMS > 0 {
		block["elapsed_ms"] = usage.ElapsedMS
	}
	if usage.ToolDurationMS > 0 {
		block["tool_duration_ms"] = usage.ToolDurationMS
	}
	if usage.ToolCalls > 0 {
		block["tool_calls"] = usage.ToolCalls
	}
	if usage.AverageTTFTMS > 0 {
		block["average_ttft_ms"] = usage.AverageTTFTMS
	}
	payload[PayloadKeyUsage] = block
}

func picoToolCallsPayload(msg bus.OutboundMessage) ([]utils.VisibleToolCall, bool) {
	raw := strings.TrimSpace(msg.Context.Raw[PayloadKeyToolCalls])
	if raw == "" {
		return nil, false
	}

	var toolCalls []utils.VisibleToolCall
	if err := json.Unmarshal([]byte(raw), &toolCalls); err != nil || len(toolCalls) == 0 {
		return nil, false
	}
	return toolCalls, true
}

func (c *PicoChannel) editMessage(
	ctx context.Context,
	chatID string,
	messageID string,
	content string,
	contextUsage *bus.ContextUsage,
) error {
	return c.editMessagePayload(ctx, chatID, messageID, map[string]any{
		PayloadKeyContent: content,
	}, contextUsage)
}

func (c *PicoChannel) editMessagePayload(
	ctx context.Context,
	chatID string,
	messageID string,
	payload map[string]any,
	contextUsage *bus.ContextUsage,
) error {
	if payload == nil {
		payload = map[string]any{}
	}
	normalized := make(map[string]any, len(payload)+1)
	for key, value := range payload {
		normalized[key] = value
	}
	if _, ok := normalized[PayloadKeyContent]; !ok {
		normalized[PayloadKeyContent] = ""
	}
	normalized["message_id"] = messageID
	setContextUsagePayload(normalized, contextUsage)
	outMsg := newMessage(TypeMessageUpdate, normalized)
	return c.broadcastToSession(chatID, outMsg)
}
