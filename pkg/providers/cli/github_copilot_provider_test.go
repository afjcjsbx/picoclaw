package cliprovider

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

type copilotTestRequest struct {
	ID     json.RawMessage
	Method string
	Params map[string]any
}

type copilotTestHandler func(request copilotTestRequest) (any, error)

type copilotTestServer struct {
	t *testing.T

	listener net.Listener
	requests chan copilotTestRequest

	connMu sync.Mutex
	conn   net.Conn

	writeMu sync.Mutex

	handlersMu sync.Mutex
	handlers   map[string]copilotTestHandler
}

func newCopilotTestServer(t *testing.T) *copilotTestServer {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	server := &copilotTestServer{
		t:        t,
		listener: listener,
		requests: make(chan copilotTestRequest, 64),
		handlers: make(map[string]copilotTestHandler),
	}
	server.handlers["connect"] = func(copilotTestRequest) (any, error) {
		return map[string]any{"ok": true, "protocolVersion": copilotProtocolVersion}, nil
	}
	server.handlers["session.create"] = func(request copilotTestRequest) (any, error) {
		return map[string]any{"sessionId": request.Params["sessionId"]}, nil
	}
	server.handlers["session.sendAndWait"] = func(copilotTestRequest) (any, error) {
		return map[string]any{
			"aborted":   false,
			"messageId": "msg-1",
			"response": map[string]any{
				"id":   "assistant-1",
				"type": "assistant.message",
				"data": map[string]any{
					"messageId": "assistant-1",
					"content":   "assistant reply",
				},
			},
		}, nil
	}
	server.handlers["session.send"] = func(request copilotTestRequest) (any, error) {
		server.writeLegacyEvents(request)
		return nil, nil
	}
	server.handlers["session.detach"] = func(copilotTestRequest) (any, error) {
		return map[string]any{"success": true}, nil
	}
	server.handlers["session.permissions.handlePendingPermissionRequest"] = func(copilotTestRequest) (any, error) {
		return map[string]any{"success": true}, nil
	}

	go server.serve()

	t.Cleanup(server.close)

	return server
}

func (s *copilotTestServer) addr() string {
	return s.listener.Addr().String()
}

func (s *copilotTestServer) close() {
	_ = s.listener.Close()

	s.connMu.Lock()
	conn := s.conn
	s.connMu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (s *copilotTestServer) setHandler(method string, handler copilotTestHandler) {
	s.handlersMu.Lock()
	defer s.handlersMu.Unlock()

	s.handlers[method] = handler
}

func (s *copilotTestServer) handlerFor(method string) copilotTestHandler {
	s.handlersMu.Lock()
	defer s.handlersMu.Unlock()

	return s.handlers[method]
}

func (s *copilotTestServer) serve() {
	conn, err := s.listener.Accept()
	if err != nil {
		return
	}

	s.connMu.Lock()
	s.conn = conn
	s.connMu.Unlock()
	defer conn.Close()

	reader := bufio.NewReader(conn)
	for {
		frame, err := readCopilotFrame(reader)
		if err != nil {
			return
		}

		var incoming copilotRPCIncoming
		if decodeErr := json.Unmarshal(frame, &incoming); decodeErr != nil {
			return
		}
		if incoming.Method == "" {
			// Response to a server-initiated request; not needed by these tests.
			continue
		}

		var params map[string]any
		if len(incoming.Params) > 0 {
			_ = json.Unmarshal(incoming.Params, &params)
		}
		request := copilotTestRequest{
			ID:     incoming.ID,
			Method: incoming.Method,
			Params: params,
		}

		select {
		case s.requests <- request:
		default:
		}

		handler := s.handlerFor(incoming.Method)
		if handler == nil {
			s.write(map[string]any{
				"jsonrpc": "2.0",
				"id":      incoming.ID,
				"error":   map[string]any{"code": -32601, "message": "method not found"},
			})
			continue
		}

		result, err := handler(request)
		if err != nil {
			var rpcErr *copilotRPCError
			if !errors.As(err, &rpcErr) {
				rpcErr = &copilotRPCError{Code: -32603, Message: err.Error()}
			}
			s.write(map[string]any{
				"jsonrpc": "2.0",
				"id":      incoming.ID,
				"error":   rpcErr,
			})
			continue
		}
		if result == nil {
			continue
		}

		s.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      incoming.ID,
			"result":  result,
		})
	}
}

func (s *copilotTestServer) write(message map[string]any) {
	data, err := json.Marshal(message)
	if err != nil {
		s.t.Errorf("marshal server message: %v", err)
		return
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.connMu.Lock()
	conn := s.conn
	s.connMu.Unlock()
	if conn == nil {
		return
	}

	_, _ = fmt.Fprintf(conn, "Content-Length: %d\r\n\r\n", len(data))
	_, _ = conn.Write(data)
}

func (s *copilotTestServer) notifySessionEvent(sessionID string, event map[string]any) {
	s.write(map[string]any{
		"jsonrpc": "2.0",
		"method":  "session.event",
		"params": map[string]any{
			"sessionId": sessionID,
			"event":     event,
		},
	})
}

func (s *copilotTestServer) writeLegacyEvents(request copilotTestRequest) {
	sessionID, _ := request.Params["sessionId"].(string)

	s.write(map[string]any{
		"jsonrpc": "2.0",
		"id":      request.ID,
		"result":  map[string]any{"messageId": "msg-1"},
	})
	s.notifySessionEvent(sessionID, map[string]any{
		"id":   "user-1",
		"type": "user.message",
		"data": map[string]any{"messageId": "msg-1"},
	})
	s.notifySessionEvent(sessionID, map[string]any{
		"id":   "assistant-1",
		"type": "assistant.message",
		"data": map[string]any{
			"messageId":            "assistant-1",
			"content":              "legacy reply",
			"originatingMessageId": "msg-1",
		},
	})
	s.notifySessionEvent(sessionID, map[string]any{
		"id":   "idle-1",
		"type": "session.idle",
		"data": map[string]any{},
	})
}

func (s *copilotTestServer) waitForRequest(t *testing.T, method string) copilotTestRequest {
	t.Helper()

	timeout := time.After(5 * time.Second)
	for {
		select {
		case request := <-s.requests:
			if request.Method == method {
				return request
			}
		case <-timeout:
			t.Fatalf("timed out waiting for %s request", method)
		}
	}
}

func TestParseCopilotURI(t *testing.T) {
	tests := []struct {
		uri      string
		expected string
		wantErr  bool
	}{
		{uri: "4321", expected: "localhost:4321"},
		{uri: "localhost:4321", expected: "localhost:4321"},
		{uri: "127.0.0.1:9000", expected: "127.0.0.1:9000"},
		{uri: "http://127.0.0.1:9000", expected: "127.0.0.1:9000"},
		{uri: "[::1]:4321", expected: "[::1]:4321"},
		{uri: "https://localhost:4321", wantErr: true},
		{uri: "localhost:0", wantErr: true},
		{uri: "localhost:70000", wantErr: true},
		{uri: "", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.uri, func(t *testing.T) {
			address, err := parseCopilotURI(test.uri)
			if test.wantErr {
				if err == nil {
					t.Fatalf("parseCopilotURI(%q) = %q, want error", test.uri, address)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseCopilotURI(%q): %v", test.uri, err)
			}
			if address != test.expected {
				t.Fatalf("parseCopilotURI(%q) = %q, want %q", test.uri, address, test.expected)
			}
		})
	}
}

func TestGitHubCopilotProviderChat(t *testing.T) {
	server := newCopilotTestServer(t)

	provider, err := NewGitHubCopilotProvider(server.addr(), "grpc", "gpt-4.1")
	if err != nil {
		t.Fatalf("NewGitHubCopilotProvider: %v", err)
	}

	connectRequest := server.waitForRequest(t, "connect")
	taskKinds, ok := connectRequest.Params["supportedTaskKinds"].([]any)
	if !ok || len(taskKinds) != 3 {
		t.Fatalf("unexpected supportedTaskKinds: %#v", connectRequest.Params["supportedTaskKinds"])
	}

	createRequest := server.waitForRequest(t, "session.create")
	if createRequest.Params["model"] != "gpt-4.1" {
		t.Fatalf("model = %#v, want gpt-4.1", createRequest.Params["model"])
	}
	if createRequest.Params["requestPermission"] != true {
		t.Fatalf("requestPermission = %#v, want true", createRequest.Params["requestPermission"])
	}
	if availableTools, present := createRequest.Params["availableTools"]; !present || availableTools != nil {
		t.Fatalf("availableTools = %#v, want explicit null", availableTools)
	}

	response, err := provider.Chat(t.Context(), []Message{{Role: "user", Content: "hello"}}, nil, "gpt-4.1", nil)
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if response.Content != "assistant reply" {
		t.Fatalf("content = %q, want %q", response.Content, "assistant reply")
	}
	if response.FinishReason != "stop" {
		t.Fatalf("finish reason = %q, want stop", response.FinishReason)
	}

	sendRequest := server.waitForRequest(t, "session.sendAndWait")
	if sendRequest.Params["sessionId"] != provider.sessionID {
		t.Fatalf("sessionId = %#v, want %q", sendRequest.Params["sessionId"], provider.sessionID)
	}
	if sendRequest.Params["prompt"] != `[{"role":"user","content":"hello"}]` {
		t.Fatalf("prompt = %#v", sendRequest.Params["prompt"])
	}

	sessionID := provider.sessionID
	provider.Close()

	detachRequest := server.waitForRequest(t, "session.detach")
	if detachRequest.Params["sessionId"] != sessionID {
		t.Fatalf("detach sessionId = %#v, want %q", detachRequest.Params["sessionId"], sessionID)
	}
}

func TestGitHubCopilotProviderApprovesPermissions(t *testing.T) {
	server := newCopilotTestServer(t)

	provider, err := NewGitHubCopilotProvider(server.addr(), "grpc", "gpt-4.1")
	if err != nil {
		t.Fatalf("NewGitHubCopilotProvider: %v", err)
	}
	defer provider.Close()

	server.notifySessionEvent(provider.sessionID, map[string]any{
		"id":   "permission-1",
		"type": "permission.requested",
		"data": map[string]any{"requestId": "permission-1"},
	})

	request := server.waitForRequest(t, "session.permissions.handlePendingPermissionRequest")
	if request.Params["requestId"] != "permission-1" {
		t.Fatalf("requestId = %#v", request.Params["requestId"])
	}
	if request.Params["sessionId"] != provider.sessionID {
		t.Fatalf("sessionId = %#v", request.Params["sessionId"])
	}
	result, ok := request.Params["result"].(map[string]any)
	if !ok || result["kind"] != "approve-once" {
		t.Fatalf("result = %#v, want kind approve-once", request.Params["result"])
	}
}

func TestGitHubCopilotProviderIgnoresHookResolvedPermission(t *testing.T) {
	server := newCopilotTestServer(t)

	provider, err := NewGitHubCopilotProvider(server.addr(), "grpc", "gpt-4.1")
	if err != nil {
		t.Fatalf("NewGitHubCopilotProvider: %v", err)
	}
	defer provider.Close()

	server.notifySessionEvent(provider.sessionID, map[string]any{
		"id":   "permission-1",
		"type": "permission.requested",
		"data": map[string]any{
			"requestId":      "permission-1",
			"resolvedByHook": true,
		},
	})

	if _, err := provider.Chat(
		t.Context(),
		[]Message{{Role: "user", Content: "hello"}},
		nil,
		"gpt-4.1",
		nil,
	); err != nil {
		t.Fatalf("Chat: %v", err)
	}

	server.waitForRequest(t, "session.sendAndWait")
}

func TestGitHubCopilotProviderLegacySendAndWait(t *testing.T) {
	server := newCopilotTestServer(t)

	server.setHandler("session.sendAndWait", func(copilotTestRequest) (any, error) {
		return nil, &copilotRPCError{Code: -32601, Message: "method not found"}
	})

	provider, err := NewGitHubCopilotProvider(server.addr(), "grpc", "gpt-4.1")
	if err != nil {
		t.Fatalf("NewGitHubCopilotProvider: %v", err)
	}
	defer provider.Close()

	response, err := provider.Chat(t.Context(), []Message{{Role: "user", Content: "hello"}}, nil, "gpt-4.1", nil)
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if response.Content != "legacy reply" {
		t.Fatalf("content = %q, want %q", response.Content, "legacy reply")
	}

	server.waitForRequest(t, "session.sendAndWait")
	server.waitForRequest(t, "session.send")
}

func TestGitHubCopilotProviderProtocolMismatch(t *testing.T) {
	server := newCopilotTestServer(t)

	server.setHandler("connect", func(copilotTestRequest) (any, error) {
		return map[string]any{"ok": true, "protocolVersion": copilotProtocolVersion + 1}, nil
	})

	provider, err := NewGitHubCopilotProvider(server.addr(), "grpc", "gpt-4.1")
	if err == nil {
		provider.Close()
		t.Fatal("expected a protocol mismatch error")
	}
	if !strings.Contains(err.Error(), "protocol mismatch") {
		t.Fatalf("error = %v, want protocol mismatch", err)
	}
}

func TestGitHubCopilotProviderConnectFallbackToPing(t *testing.T) {
	server := newCopilotTestServer(t)

	server.setHandler("connect", func(copilotTestRequest) (any, error) {
		return nil, &copilotRPCError{Code: -32601, Message: "Unhandled method connect"}
	})
	server.setHandler("ping", func(copilotTestRequest) (any, error) {
		return map[string]any{"protocolVersion": copilotProtocolVersion}, nil
	})

	provider, err := NewGitHubCopilotProvider(server.addr(), "grpc", "gpt-4.1")
	if err != nil {
		t.Fatalf("NewGitHubCopilotProvider: %v", err)
	}
	defer provider.Close()

	server.waitForRequest(t, "ping")
}

func TestGitHubCopilotProviderChatAfterClose(t *testing.T) {
	server := newCopilotTestServer(t)

	provider, err := NewGitHubCopilotProvider(server.addr(), "grpc", "gpt-4.1")
	if err != nil {
		t.Fatalf("NewGitHubCopilotProvider: %v", err)
	}
	provider.Close()

	_, err = provider.Chat(t.Context(), []Message{{Role: "user", Content: "hello"}}, nil, "gpt-4.1", nil)
	if err == nil || !strings.Contains(err.Error(), "provider closed") {
		t.Fatalf("error = %v, want provider closed", err)
	}
}

func TestGitHubCopilotProviderRejectsStdioMode(t *testing.T) {
	_, err := NewGitHubCopilotProvider("localhost:4321", "stdio", "gpt-4.1")
	if err == nil {
		t.Fatal("expected an error for stdio mode")
	}
}

func TestGitHubCopilotProviderContextCancellation(t *testing.T) {
	server := newCopilotTestServer(t)

	server.setHandler("session.sendAndWait", func(copilotTestRequest) (any, error) {
		return nil, nil // never answer
	})

	provider, err := NewGitHubCopilotProvider(server.addr(), "grpc", "gpt-4.1")
	if err != nil {
		t.Fatalf("NewGitHubCopilotProvider: %v", err)
	}
	defer provider.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	_, err = provider.Chat(ctx, []Message{{Role: "user", Content: "hello"}}, nil, "gpt-4.1", nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want deadline exceeded", err)
	}
}
