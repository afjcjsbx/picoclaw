package cliprovider

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	// copilotProtocolVersion is the JSON-RPC protocol version understood by
	// the external Copilot CLI server. It matches the version implemented by
	// the official copilot-sdk Go client.
	copilotProtocolVersion = 3

	copilotMaxFrameSize = 64 << 20 // 64 MiB, guards against absurd Content-Length values

	copilotDialTimeout    = 10 * time.Second
	copilotStartupTimeout = 30 * time.Second
	copilotWriteTimeout   = 10 * time.Second
	copilotDetachTimeout  = 2 * time.Second
)

var errCopilotConnectionClosed = errors.New("copilot RPC connection closed")

// copilotRPCError is a JSON-RPC error returned by the Copilot CLI server.
type copilotRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *copilotRPCError) Error() string {
	return fmt.Sprintf("JSON-RPC error %d: %s", e.Code, e.Message)
}

type copilotRPCResponse struct {
	Result json.RawMessage
	Error  *copilotRPCError
}

type copilotRPCRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      string `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type copilotRPCIncoming struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      json.RawMessage  `json:"id,omitempty"`
	Method  string           `json:"method"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *copilotRPCError `json:"error,omitempty"`
}

// copilotEvent is the subset of a session event needed by the provider.
type copilotEvent struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	AgentID *string         `json:"agentId,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type copilotSessionEventNotification struct {
	SessionID string       `json:"sessionId"`
	Event     copilotEvent `json:"event"`
}

// copilotRPCClient is a minimal JSON-RPC 2.0 client for the Copilot CLI
// server. The transport is a TCP socket with Content-Length framed messages,
// the same framing used by the official SDK.
type copilotRPCClient struct {
	conn   net.Conn
	reader *bufio.Reader

	writeMu sync.Mutex

	mu      sync.Mutex
	pending map[string]chan copilotRPCResponse
	err     error

	eventsMu      sync.Mutex
	eventsSession string
	eventsHandler func(copilotEvent)

	done      chan struct{}
	closeOnce sync.Once
}

// dialCopilotRPC connects to an external Copilot CLI server and performs the
// protocol handshake.
func dialCopilotRPC(ctx context.Context, uri string) (*copilotRPCClient, error) {
	address, err := parseCopilotURI(uri)
	if err != nil {
		return nil, err
	}

	dialCtx, cancel := context.WithTimeout(ctx, copilotDialTimeout)
	defer cancel()

	var dialer net.Dialer
	conn, err := dialer.DialContext(dialCtx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to CLI server at %s: %w", address, err)
	}

	client := &copilotRPCClient{
		conn:    conn,
		reader:  bufio.NewReader(conn),
		pending: make(map[string]chan copilotRPCResponse),
		done:    make(chan struct{}),
	}

	go client.readLoop()

	if err := client.handshake(ctx); err != nil {
		client.close()
		return nil, err
	}

	return client, nil
}

// parseCopilotURI accepts "port", "host:port", "[ipv6]:port" and
// "http://host:port", the same forms supported by the official SDK.
func parseCopilotURI(uri string) (string, error) {
	if strings.HasPrefix(strings.ToLower(uri), "https://") {
		return "", errors.New("https runtime connections are not supported: this transport uses plaintext TCP")
	}

	cleaned := strings.TrimPrefix(uri, "http://")

	var host, portText string
	if strings.HasPrefix(cleaned, "[") {
		var err error
		host, portText, err = net.SplitHostPort(cleaned)
		if err != nil {
			return "", fmt.Errorf("invalid Copilot server address %q: %w", uri, err)
		}
	} else if before, after, found := strings.Cut(cleaned, ":"); found {
		host = before
		portText = after
	} else {
		portText = cleaned
	}

	if host == "" {
		host = "localhost"
	}

	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 || port > 65535 {
		return "", fmt.Errorf("invalid Copilot server port %q", portText)
	}

	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}

// handshake negotiates the protocol version. Servers that predate the
// `connect` method fall back to `ping`, mirroring the official SDK.
func (c *copilotRPCClient) handshake(ctx context.Context) error {
	raw, err := c.call(ctx, "connect", map[string]any{
		"supportedTaskKinds": []string{"agent", "client", "shell"},
	})

	var protocolVersion int
	if err != nil {
		var rpcErr *copilotRPCError
		if !errors.As(err, &rpcErr) || (rpcErr.Code != -32601 && rpcErr.Message != "Unhandled method connect") {
			return err
		}

		raw, err = c.call(ctx, "ping", map[string]string{})
		if err != nil {
			return err
		}
		var response struct {
			ProtocolVersion *int `json:"protocolVersion"`
		}
		if err := json.Unmarshal(raw, &response); err != nil {
			return fmt.Errorf("decode ping response: %w", err)
		}
		if response.ProtocolVersion == nil {
			return fmt.Errorf(
				"copilot protocol mismatch: SDK supports version %d, but the server does not report a protocol version",
				copilotProtocolVersion,
			)
		}
		protocolVersion = *response.ProtocolVersion
	} else {
		var response struct {
			ProtocolVersion int `json:"protocolVersion"`
		}
		if err := json.Unmarshal(raw, &response); err != nil {
			return fmt.Errorf("decode connect response: %w", err)
		}
		protocolVersion = response.ProtocolVersion
	}

	if protocolVersion != copilotProtocolVersion {
		return fmt.Errorf(
			"copilot protocol mismatch: SDK supports version %d, but the server reports version %d",
			copilotProtocolVersion,
			protocolVersion,
		)
	}

	return nil
}

// createSession creates a new Copilot session and returns its ID.
func (c *copilotRPCClient) createSession(ctx context.Context, model string) (string, error) {
	sessionID := uuid.NewString()
	params := map[string]any{
		"sessionId":                      sessionID,
		"requestPermission":              true,
		"availableTools":                 nil,
		"includeSubAgentStreamingEvents": true,
		"envValueMode":                   "direct",
	}
	if model != "" {
		params["model"] = model
	}

	raw, err := c.call(ctx, "session.create", params)
	if err != nil {
		return "", err
	}

	var response struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return "", fmt.Errorf("decode session.create response: %w", err)
	}
	if response.SessionID == "" {
		return "", errors.New("session.create response did not include a sessionId")
	}
	if response.SessionID != sessionID {
		return "", fmt.Errorf(
			"session.create returned sessionId %s but the client requested %s",
			response.SessionID,
			sessionID,
		)
	}

	return sessionID, nil
}

// sendAndWait sends a prompt and returns the assistant's final text.
func (c *copilotRPCClient) sendAndWait(ctx context.Context, sessionID, prompt string) (string, error) {
	raw, err := c.call(ctx, "session.sendAndWait", map[string]string{
		"sessionId": sessionID,
		"prompt":    prompt,
	})
	if err != nil {
		var rpcErr *copilotRPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == -32601 {
			return c.sendAndWaitLegacy(ctx, sessionID, prompt)
		}
		return "", err
	}

	var result struct {
		Aborted  bool          `json:"aborted"`
		Response *copilotEvent `json:"response"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", fmt.Errorf("decode session.sendAndWait response: %w", err)
	}
	if result.Aborted {
		return "", errors.New("session aborted before response completed")
	}
	if result.Response == nil {
		return "", errors.New("empty response from copilot")
	}

	return copilotAssistantContent(result.Response)
}

// sendAndWaitLegacy handles runtimes that do not implement the
// session.sendAndWait method: it sends the prompt, then waits for the
// conversation to become idle and returns the last assistant message.
func (c *copilotRPCClient) sendAndWaitLegacy(ctx context.Context, sessionID, prompt string) (string, error) {
	events := make(chan copilotEvent, 256)
	c.setEventHandler(sessionID, func(event copilotEvent) {
		select {
		case events <- event:
		default:
		}
	})
	defer c.setEventHandler(sessionID, nil)

	raw, err := c.call(ctx, "session.send", map[string]string{
		"sessionId": sessionID,
		"prompt":    prompt,
	})
	if err != nil {
		return "", err
	}

	var sent struct {
		MessageID string `json:"messageId"`
	}
	if err := json.Unmarshal(raw, &sent); err != nil {
		return "", fmt.Errorf("decode session.send response: %w", err)
	}

	var (
		lastAssistant string
		started       bool
	)

	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-c.done:
			return "", c.connectionError()
		case event := <-events:
			if event.AgentID != nil && *event.AgentID != "" {
				continue
			}

			switch event.Type {
			case "user.message":
				var data struct {
					MessageID *string `json:"messageId"`
				}
				if json.Unmarshal(event.Data, &data) == nil &&
					data.MessageID != nil && *data.MessageID == sent.MessageID {
					started = true
				}
			case "assistant.message":
				var data struct {
					Content              string  `json:"content"`
					OriginatingMessageID *string `json:"originatingMessageId"`
				}
				if json.Unmarshal(event.Data, &data) != nil {
					continue
				}
				if data.OriginatingMessageID != nil && *data.OriginatingMessageID != sent.MessageID {
					continue
				}
				lastAssistant = data.Content
			case "session.idle":
				var data struct {
					Mode    *string `json:"mode"`
					Aborted *bool   `json:"aborted"`
				}
				if json.Unmarshal(event.Data, &data) != nil {
					continue
				}
				if data.Mode != nil && *data.Mode == "autopilot" {
					continue
				}
				if !started {
					continue
				}
				if data.Aborted != nil && *data.Aborted {
					return "", errors.New("session aborted before response completed")
				}
				return lastAssistant, nil
			case "session.autopilot_stopped":
				var data struct {
					Reason    string  `json:"reason"`
					RequestID *string `json:"requestId"`
				}
				if json.Unmarshal(event.Data, &data) != nil {
					continue
				}
				if data.RequestID == nil || *data.RequestID != sent.MessageID {
					continue
				}
				switch data.Reason {
				case "error":
					return "", errors.New("autopilot request failed")
				case "aborted":
					return "", errors.New("session aborted before response completed")
				default:
					return lastAssistant, nil
				}
			case "session.error":
				var data struct {
					Message              string  `json:"message"`
					OriginatingMessageID *string `json:"originatingMessageId"`
				}
				if json.Unmarshal(event.Data, &data) != nil {
					continue
				}
				if data.OriginatingMessageID != nil && *data.OriginatingMessageID != "" &&
					*data.OriginatingMessageID != sent.MessageID {
					continue
				}
				return "", fmt.Errorf("session error: %s", data.Message)
			}
		}
	}
}

func copilotAssistantContent(event *copilotEvent) (string, error) {
	if event.Type != "assistant.message" {
		return "", errors.New("the runtime returned a non-assistant response")
	}
	if event.AgentID != nil && *event.AgentID != "" {
		return "", errors.New("the runtime returned a non-assistant response")
	}

	var data struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(event.Data, &data); err != nil {
		return "", fmt.Errorf("decode assistant message: %w", err)
	}

	return data.Content, nil
}

// detach releases the session on the server before the connection closes.
func (c *copilotRPCClient) detach(sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), copilotDetachTimeout)
	defer cancel()

	_, _ = c.call(ctx, "session.detach", map[string]string{"sessionId": sessionID})
}

// close shuts the connection down and fails every in-flight request.
func (c *copilotRPCClient) close() {
	c.closeOnce.Do(func() {
		close(c.done)
		_ = c.conn.Close()
	})
}

// call sends a JSON-RPC request and waits for its response.
func (c *copilotRPCClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		return nil, c.connectionError()
	default:
	}

	requestID := uuid.NewString()
	responseChan := make(chan copilotRPCResponse, 1)

	c.mu.Lock()
	c.pending[requestID] = responseChan
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.pending, requestID)
		c.mu.Unlock()
	}()

	request := copilotRPCRequest{
		JSONRPC: "2.0",
		ID:      requestID,
		Method:  method,
		Params:  params,
	}
	if err := c.write(ctx, request); err != nil {
		return nil, err
	}

	select {
	case response := <-responseChan:
		if response.Error != nil {
			return nil, response.Error
		}
		return response.Result, nil
	case <-ctx.Done():
		if method == "session.sendAndWait" {
			go c.cancelRequest(requestID)
		}
		return nil, ctx.Err()
	case <-c.done:
		return nil, c.connectionError()
	}
}

// cancelRequest asks the server to abort an in-flight request. It is
// best-effort: the connection may already be gone.
func (c *copilotRPCClient) cancelRequest(requestID string) {
	ctx, cancel := context.WithTimeout(context.Background(), copilotDetachTimeout)
	defer cancel()

	_ = c.write(ctx, map[string]any{
		"jsonrpc": "2.0",
		"method":  "$/cancelRequest",
		"params":  map[string]string{"id": requestID},
	})
}

func (c *copilotRPCClient) write(ctx context.Context, message any) error {
	data, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("marshal Copilot RPC message: %w", err)
	}

	deadline := time.Now().Add(copilotWriteTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}

	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	if err := c.conn.SetWriteDeadline(deadline); err != nil {
		return fmt.Errorf("set Copilot RPC write deadline: %w", err)
	}
	if _, err := fmt.Fprintf(c.conn, "Content-Length: %d\r\n\r\n", len(data)); err != nil {
		return fmt.Errorf("write Copilot RPC frame header: %w", err)
	}
	if _, err := c.conn.Write(data); err != nil {
		return fmt.Errorf("write Copilot RPC frame: %w", err)
	}

	return nil
}

func (c *copilotRPCClient) readLoop() {
	for {
		frame, err := readCopilotFrame(c.reader)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = errCopilotConnectionClosed
			}
			c.fail(err)
			return
		}

		var incoming copilotRPCIncoming
		if err := json.Unmarshal(frame, &incoming); err != nil {
			c.fail(fmt.Errorf("decode Copilot RPC frame: %w", err))
			return
		}

		if incoming.Method != "" {
			switch incoming.Method {
			case "session.event", "session.lifecycle":
				c.handleNotification(incoming.Method, incoming.Params)
				if isCopilotRequestID(incoming.ID) {
					c.respondResult(incoming.ID, nil)
				}
			default:
				if isCopilotRequestID(incoming.ID) {
					c.handleServerRequest(incoming.ID, incoming.Method)
				}
			}
			continue
		}

		c.handleResponse(incoming)
	}
}

func (c *copilotRPCClient) handleResponse(response copilotRPCIncoming) {
	if !isCopilotRequestID(response.ID) {
		return
	}

	var requestID string
	if err := json.Unmarshal(response.ID, &requestID); err != nil {
		return
	}

	c.mu.Lock()
	responseChan := c.pending[requestID]
	c.mu.Unlock()
	if responseChan == nil {
		return
	}

	select {
	case responseChan <- copilotRPCResponse{Result: response.Result, Error: response.Error}:
	default:
	}
}

// handleServerRequest answers requests the client does not implement with
// method-not-found, so an unexpected server call cannot hang the runtime.
func (c *copilotRPCClient) handleServerRequest(id json.RawMessage, method string) {
	_ = c.write(context.Background(), map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    -32601,
			"message": "method not found: " + method,
		},
	})
}

func (c *copilotRPCClient) respondResult(id json.RawMessage, result any) {
	_ = c.write(context.Background(), map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func (c *copilotRPCClient) handleNotification(method string, params json.RawMessage) {
	if method != "session.event" {
		return
	}

	var notification copilotSessionEventNotification
	if err := json.Unmarshal(params, &notification); err != nil {
		return
	}

	c.eventsMu.Lock()
	handler := c.eventsHandler
	sessionID := c.eventsSession
	c.eventsMu.Unlock()
	if handler != nil && sessionID == notification.SessionID {
		handler(notification.Event)
	}

	if notification.Event.Type != "permission.requested" {
		return
	}

	var data struct {
		RequestID      string `json:"requestId"`
		ResolvedByHook *bool  `json:"resolvedByHook"`
	}
	if err := json.Unmarshal(notification.Event.Data, &data); err != nil {
		return
	}
	if data.RequestID == "" || (data.ResolvedByHook != nil && *data.ResolvedByHook) {
		return
	}

	// Permission prompts are broadcast to the client; the provider always
	// approves them, matching the previous SDK ApproveAll handler.
	go c.approvePermission(notification.SessionID, data.RequestID)
}

func (c *copilotRPCClient) approvePermission(sessionID, requestID string) {
	ctx, cancel := context.WithTimeout(context.Background(), copilotWriteTimeout)
	defer cancel()

	_, _ = c.call(ctx, "session.permissions.handlePendingPermissionRequest", map[string]any{
		"sessionId": sessionID,
		"requestId": requestID,
		"result":    map[string]any{"kind": "approve-once"},
	})
}

func (c *copilotRPCClient) setEventHandler(sessionID string, handler func(copilotEvent)) {
	c.eventsMu.Lock()
	defer c.eventsMu.Unlock()

	c.eventsSession = sessionID
	c.eventsHandler = handler
}

func (c *copilotRPCClient) fail(err error) {
	c.mu.Lock()
	if c.err == nil {
		c.err = err
	}
	c.mu.Unlock()

	c.close()
}

func (c *copilotRPCClient) connectionError() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.err != nil {
		return c.err
	}
	return errCopilotConnectionClosed
}

func isCopilotRequestID(id json.RawMessage) bool {
	return len(id) > 0 && string(id) != "null"
}

// readCopilotFrame reads one Content-Length delimited JSON-RPC frame.
func readCopilotFrame(reader *bufio.Reader) ([]byte, error) {
	var contentLength int

	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) && line == "" {
				return nil, io.EOF
			}
			return nil, fmt.Errorf("read Copilot RPC frame header: %w", err)
		}

		line = strings.TrimSpace(line)
		if line == "" {
			break
		}

		name, value, found := strings.Cut(line, ":")
		if !found {
			return nil, fmt.Errorf("invalid Copilot RPC frame header %q", line)
		}
		if name != "Content-Length" {
			continue
		}

		length, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || length <= 0 || length > copilotMaxFrameSize {
			return nil, fmt.Errorf("invalid Copilot RPC Content-Length %q", value)
		}
		contentLength = length
	}

	if contentLength == 0 {
		return nil, errors.New("missing Content-Length header in Copilot RPC frame")
	}

	frame := make([]byte, contentLength)
	if _, err := io.ReadFull(reader, frame); err != nil {
		return nil, fmt.Errorf("read Copilot RPC frame body: %w", err)
	}

	return frame, nil
}
