//go:build acp

// Package acpe2e drives the real `picoclaw acp` binary over stdio against a
// deterministic OpenAI-compatible LLM server. The tests assert wire behavior
// only: they never import pkg/acp, so they validate the protocol as a client
// sees it rather than the implementation's own Go types.
package acpe2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var (
	buildOnce sync.Once
	binPath   string
	buildErr  error
	repoRoot  string
)

func TestMain(m *testing.M) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		fmt.Fprintln(os.Stderr, "cannot locate the test source file")
		os.Exit(2)
	}
	repoRoot = filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	code := m.Run()
	os.Exit(code)
}

// picoclawBinary builds the ACP-enabled binary once per test process.
func picoclawBinary(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "picoclaw-acp-e2e-")
		if err != nil {
			buildErr = err
			return
		}
		binPath = filepath.Join(dir, "picoclaw")
		cmd := exec.Command("go", "build", "-tags", "goolm,stdjson,acp", "-o", binPath, "./cmd/picoclaw")
		cmd.Dir = repoRoot
		out, err := cmd.CombinedOutput()
		if err != nil {
			buildErr = fmt.Errorf("build picoclaw acp: %w\n%s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatalf("%v", buildErr)
	}
	return binPath
}

// ---------------------------------------------------------------------------
// Fake OpenAI-compatible LLM server
// ---------------------------------------------------------------------------

type toolCall struct {
	ID        string
	Name      string
	Arguments map[string]any
}

type llmReply struct {
	Content   string
	Reasoning string
	ToolCalls []toolCall
	Finish    string
	Status    int
	// Stream forces an SSE response even if the client did not ask for one.
	Stream bool
}

type llmRequest struct {
	Path     string
	Model    string
	Messages []map[string]any
	Body     map[string]any
}

// lastUserText returns the last user message content, flattening array content.
func (r llmRequest) lastUserText() string {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		msg := r.Messages[i]
		if msg["role"] != "user" {
			continue
		}
		switch content := msg["content"].(type) {
		case string:
			return content
		case []any:
			var parts []string
			for _, part := range content {
				if block, ok := part.(map[string]any); ok {
					if text, ok := block["text"].(string); ok {
						parts = append(parts, text)
					}
				}
			}
			return strings.Join(parts, " ")
		}
	}
	return ""
}

// toolRepliesSeen reports whether any tool message follows the last user
// message, so a scripted tool-call responder can answer the follow-up request
// with final text instead of looping forever.
func (r llmRequest) toolRepliesSeen() bool {
	lastUser := -1
	for i, msg := range r.Messages {
		if msg["role"] == "user" {
			lastUser = i
		}
	}
	for _, msg := range r.Messages[lastUser+1:] {
		if msg["role"] == "tool" {
			return true
		}
	}
	return false
}

type fakeLLM struct {
	t        *testing.T
	server   *httptest.Server
	mu       sync.Mutex
	requests []llmRequest
	respond  func(llmRequest) llmReply
	calls    atomic.Int64
}

func newFakeLLM(t *testing.T, respond func(llmRequest) llmReply) *fakeLLM {
	t.Helper()
	if respond == nil {
		respond = func(req llmRequest) llmReply {
			return llmReply{Content: "echo: " + req.lastUserText(), Finish: "stop"}
		}
	}
	f := &fakeLLM{t: t, respond: respond}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		req := llmRequest{Path: r.URL.Path, Body: body}
		if model, ok := body["model"].(string); ok {
			req.Model = model
		}
		if messages, ok := body["messages"].([]any); ok {
			for _, item := range messages {
				if msg, ok := item.(map[string]any); ok {
					req.Messages = append(req.Messages, msg)
				}
			}
		}
		f.mu.Lock()
		f.requests = append(f.requests, req)
		respond := f.respond
		f.mu.Unlock()
		f.calls.Add(1)

		reply := respond(req)
		if reply.Status != 0 && reply.Status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(reply.Status)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{"message": "fake failure", "type": "server_error"},
			})
			return
		}
		stream := reply.Stream
		if v, ok := body["stream"].(bool); ok && v {
			stream = true
		}
		if stream {
			f.writeSSE(w, reply)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(f.completion(reply))
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeLLM) completion(reply llmReply) map[string]any {
	finish := reply.Finish
	if finish == "" {
		finish = "stop"
	}
	message := map[string]any{"role": "assistant", "content": reply.Content}
	if reply.Reasoning != "" {
		message["reasoning_content"] = reply.Reasoning
	}
	if len(reply.ToolCalls) > 0 {
		calls := make([]any, 0, len(reply.ToolCalls))
		for _, call := range reply.ToolCalls {
			args, _ := json.Marshal(call.Arguments)
			calls = append(calls, map[string]any{
				"id":   call.ID,
				"type": "function",
				"function": map[string]any{
					"name":      call.Name,
					"arguments": string(args),
				},
			})
		}
		message["tool_calls"] = calls
		if finish == "stop" {
			finish = "tool_calls"
		}
	}
	return map[string]any{
		"id":      "chatcmpl-fake",
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   "fake",
		"choices": []any{map[string]any{
			"index":         0,
			"message":       message,
			"finish_reason": finish,
		}},
		"usage": map[string]any{"prompt_tokens": 12, "completion_tokens": 3, "total_tokens": 15},
	}
}

func (f *fakeLLM) writeSSE(w http.ResponseWriter, reply llmReply) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	send := func(payload map[string]any) {
		data, _ := json.Marshal(payload)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		if flusher != nil {
			flusher.Flush()
		}
	}
	// Emit content in two deltas so a duplication bug is visible.
	chunks := splitChunks(reply.Content)
	for _, chunk := range chunks {
		delta := map[string]any{"content": chunk}
		if reply.Reasoning != "" {
			delta["reasoning_content"] = reply.Reasoning
			reply.Reasoning = ""
		}
		send(map[string]any{
			"id":      "chatcmpl-fake",
			"object":  "chat.completion.chunk",
			"choices": []any{map[string]any{"index": 0, "delta": delta}},
		})
	}
	if len(reply.ToolCalls) > 0 {
		for index, call := range reply.ToolCalls {
			args, _ := json.Marshal(call.Arguments)
			send(map[string]any{
				"id":     "chatcmpl-fake",
				"object": "chat.completion.chunk",
				"choices": []any{map[string]any{"index": 0, "delta": map[string]any{
					"tool_calls": []any{map[string]any{
						"index": index,
						"id":    call.ID,
						"type":  "function",
						"function": map[string]any{
							"name":      call.Name,
							"arguments": string(args),
						},
					}},
				}}},
			})
		}
	}
	finish := reply.Finish
	if finish == "" {
		finish = "stop"
	}
	send(map[string]any{
		"id":      "chatcmpl-fake",
		"object":  "chat.completion.chunk",
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}},
		"usage":   map[string]any{"prompt_tokens": 12, "completion_tokens": 3, "total_tokens": 15},
	})
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

func splitChunks(content string) []string {
	if content == "" {
		return nil
	}
	mid := len(content) / 2
	if mid == 0 {
		return []string{content}
	}
	return []string{content[:mid], content[mid:]}
}

func (f *fakeLLM) requestSnapshot() []llmRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]llmRequest(nil), f.requests...)
}

func (f *fakeLLM) apiBase() string { return f.server.URL + "/v1" }

// ---------------------------------------------------------------------------
// Config and agent process
// ---------------------------------------------------------------------------

type modelSpec struct {
	Name      string
	Model     string
	APIBase   string
	Streaming bool
	Context   int
	APIKey    string
}

type agentOptions struct {
	MaxSessions     int
	MaxMessageBytes int64
	DefaultModel    string
	LogLevel        string
	MaxToolIters    int
	ModelFallbacks  []string
	ExtraArgs       []string
}

type workspace struct {
	Home       string
	Dir        string
	ConfigPath string
}

func newWorkspace(t *testing.T, models []modelSpec, opts agentOptions) *workspace {
	t.Helper()
	home := t.TempDir()
	dir := t.TempDir()
	if opts.LogLevel == "" {
		opts.LogLevel = "info"
	}
	if opts.MaxToolIters == 0 {
		opts.MaxToolIters = 8
	}
	modelList := make([]any, 0, len(models))
	for _, model := range models {
		entry := map[string]any{
			"model_name": model.Name,
			"model":      model.Model,
			"api_keys":   []string{defaultString(model.APIKey, "test-key")},
			"api_base":   model.APIBase,
		}
		if model.Context > 0 {
			entry["context_window"] = model.Context
		}
		if model.Streaming {
			entry["streaming"] = map[string]any{"enabled": true}
		}
		modelList = append(modelList, entry)
	}
	cfg := map[string]any{
		"version": 3,
		"agents": map[string]any{
			"defaults": map[string]any{
				"workspace":             dir,
				"model_name":            models[0].Name,
				"restrict_to_workspace": true,
				"max_tokens":            2048,
				"context_window":        131072,
				"max_tool_iterations":   opts.MaxToolIters,
				"max_llm_retries":       0,
				"model_fallbacks":       opts.ModelFallbacks,
			},
		},
		"model_list": modelList,
		"gateway":    map[string]any{"log_level": opts.LogLevel},
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	configPath := filepath.Join(home, "config.json")
	if err := os.WriteFile(configPath, raw, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return &workspace{Home: home, Dir: dir, ConfigPath: configPath}
}

func defaultString(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// ---------------------------------------------------------------------------
// NDJSON client for the real binary
// ---------------------------------------------------------------------------

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("%s (%d)", e.Message, e.Code)
}

type permissionPolicy func(method string, params json.RawMessage) any

// answerWith returns a policy that answers every permission request with result.
func answerWith(result any) permissionPolicy {
	return func(string, json.RawMessage) any { return result }
}

// noAnswer tells the client not to answer a permission request, so a test can
// drive cancellation or a late response manually.
type noAnswer struct{}

type acpClient struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.ReadCloser

	mu            sync.Mutex
	cond          *sync.Cond
	nextID        int64
	responses     map[string]rpcMessage
	notifications []rpcMessage
	rawLines      []string
	unparsable    []string
	stderrLines   []string
	eof           bool
	policy        permissionPolicy
	permissionLog []permissionRequest
	permissionIDs []string
	exitCode      int
	exited        bool
}

type permissionRequest struct {
	SessionID string
	ToolCall  struct {
		ToolCallID string         `json:"toolCallId"`
		Title      string         `json:"title"`
		Name       string         `json:"name"`
		Kind       string         `json:"kind"`
		Status     string         `json:"status"`
		RawInput   map[string]any `json:"rawInput"`
	} `json:"toolCall"`
	Options []struct {
		OptionID string `json:"optionId"`
		Name     string `json:"name"`
		Kind     string `json:"kind"`
	} `json:"options"`
}

func startAgent(t *testing.T, ws *workspace, opts agentOptions) *acpClient {
	t.Helper()
	args := []string{"acp", "--cwd", ws.Dir}
	if opts.MaxSessions > 0 {
		args = append(args, "--max-sessions", fmt.Sprint(opts.MaxSessions))
	}
	if opts.MaxMessageBytes > 0 {
		args = append(args, "--max-message-bytes", fmt.Sprint(opts.MaxMessageBytes))
	}
	if opts.DefaultModel != "" {
		args = append(args, "--model", opts.DefaultModel)
	}
	args = append(args, opts.ExtraArgs...)

	cmd := exec.Command(picoclawBinary(t), args...)
	cmd.Dir = ws.Dir
	cmd.Env = append(os.Environ(), "PICOCLAW_HOME="+ws.Home, "TERM=dumb", "NO_COLOR=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start acp: %v", err)
	}
	client := &acpClient{
		t:         t,
		cmd:       cmd,
		stdin:     stdin,
		stdout:    stdout,
		stderr:    stderr,
		responses: make(map[string]rpcMessage),
	}
	client.cond = sync.NewCond(&client.mu)
	go client.readLoop()
	go client.readStderr()
	t.Cleanup(func() { client.stop() })
	return client
}

func (c *acpClient) readLoop() {
	scanner := bufio.NewScanner(c.stdout)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	for scanner.Scan() {
		line := scanner.Text()
		c.mu.Lock()
		c.rawLines = append(c.rawLines, line)
		c.mu.Unlock()
		if strings.TrimSpace(line) == "" {
			continue
		}
		var msg rpcMessage
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			c.mu.Lock()
			c.unparsable = append(c.unparsable, line)
			c.mu.Unlock()
			continue
		}
		if msg.Method != "" && len(msg.ID) > 0 {
			c.handleServerRequest(msg)
			continue
		}
		if msg.Method != "" {
			c.mu.Lock()
			c.notifications = append(c.notifications, msg)
			c.cond.Broadcast()
			c.mu.Unlock()
			continue
		}
		key := string(msg.ID)
		c.mu.Lock()
		c.responses[key] = msg
		c.cond.Broadcast()
		c.mu.Unlock()
	}
	c.mu.Lock()
	c.eof = true
	c.cond.Broadcast()
	c.mu.Unlock()
}

func (c *acpClient) handleServerRequest(msg rpcMessage) {
	var params permissionRequest
	if msg.Method == "session/request_permission" {
		_ = json.Unmarshal(msg.Params, &params)
		c.mu.Lock()
		c.permissionLog = append(c.permissionLog, params)
		c.permissionIDs = append(c.permissionIDs, string(msg.ID))
		policy := c.policy
		c.cond.Broadcast()
		c.mu.Unlock()
		var result any
		if policy != nil {
			result = policy(msg.Method, msg.Params)
		}
		if _, skip := result.(noAnswer); skip {
			return
		}
		if result == nil {
			result = permissionOutcome("allow-once")
		}
		c.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(msg.ID), "result": result})
		return
	}
	c.write(map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(msg.ID),
		"error":   map[string]any{"code": -32601, "message": "method not found"},
	})
}

func permissionOutcome(option string) map[string]any {
	return map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": option}}
}

func (c *acpClient) readStderr() {
	scanner := bufio.NewScanner(c.stderr)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		c.mu.Lock()
		c.stderrLines = append(c.stderrLines, scanner.Text())
		c.mu.Unlock()
	}
}

func (c *acpClient) setPolicy(policy permissionPolicy) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.policy = policy
}

func (c *acpClient) write(payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		c.t.Errorf("marshal outbound: %v", err)
		return
	}
	c.writeRaw(string(raw) + "\n")
}

func (c *acpClient) writeRaw(text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := io.WriteString(c.stdin, text); err != nil {
		c.t.Logf("write to acp stdin: %v", err)
	}
}

func (c *acpClient) request(method string, params any) rpcMessage {
	return c.requestTimeout(method, params, 30*time.Second)
}

func (c *acpClient) requestTimeout(method string, params any, timeout time.Duration) rpcMessage {
	c.t.Helper()
	resp, err := c.tryRequestTimeout(method, params, timeout)
	if err != nil {
		c.t.Fatalf("%v", err)
	}
	return resp
}

// tryRequestTimeout is safe to call from a goroutine: it never calls FailNow.
func (c *acpClient) tryRequestTimeout(method string, params any, timeout time.Duration) (rpcMessage, error) {
	return c.tryRequestTimeoutStarted(method, params, timeout, nil)
}

// tryRequestTimeoutStarted closes started after the request bytes are written,
// so a caller can send a notification strictly after the request without
// racing the writer goroutine.
func (c *acpClient) tryRequestTimeoutStarted(
	method string,
	params any,
	timeout time.Duration,
	started chan<- struct{},
) (rpcMessage, error) {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	key := fmt.Sprintf("%d", id)
	c.mu.Unlock()
	c.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if started != nil {
		close(started)
	}
	return c.waitResponseErr(key, timeout)
}

func (c *acpClient) waitResponse(key string, timeout time.Duration) rpcMessage {
	c.t.Helper()
	resp, err := c.waitResponseErr(key, timeout)
	if err != nil {
		c.t.Fatalf("%v", err)
	}
	return resp
}

func (c *acpClient) waitResponseErr(key string, timeout time.Duration) (rpcMessage, error) {
	deadline := time.Now().Add(timeout)
	timer := time.AfterFunc(timeout, func() {
		c.mu.Lock()
		c.cond.Broadcast()
		c.mu.Unlock()
	})
	defer timer.Stop()
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		if msg, ok := c.responses[key]; ok {
			delete(c.responses, key)
			return msg, nil
		}
		if c.eof {
			return rpcMessage{}, fmt.Errorf("acp process closed stdout while waiting for response %s\nstderr:\n%s",
				key, strings.Join(c.stderrLines, "\n"))
		}
		if time.Now().After(deadline) {
			return rpcMessage{}, fmt.Errorf("timeout after %s waiting for response %s\nnotifications: %s\nstderr:\n%s",
				timeout, key, c.notificationDumpLocked(), strings.Join(c.stderrLines, "\n"))
		}
		c.cond.Wait()
	}
}

func (c *acpClient) notify(method string, params any) {
	c.write(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (c *acpClient) notificationsSnapshot() []rpcMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]rpcMessage(nil), c.notifications...)
}

func (c *acpClient) notificationCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.notifications)
}

func (c *acpClient) notificationsSince(index int) []rpcMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	if index < 0 || index > len(c.notifications) {
		return nil
	}
	return append([]rpcMessage(nil), c.notifications[index:]...)
}

func (c *acpClient) notificationDumpLocked() string {
	parts := make([]string, 0, len(c.notifications))
	for _, note := range c.notifications {
		parts = append(parts, string(note.Params))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func (c *acpClient) waitNotification(predicate func(rpcMessage) bool, timeout time.Duration) rpcMessage {
	c.t.Helper()
	deadline := time.Now().Add(timeout)
	timer := time.AfterFunc(timeout, func() {
		c.mu.Lock()
		c.cond.Broadcast()
		c.mu.Unlock()
	})
	defer timer.Stop()
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := 0
	for {
		for _, note := range c.notifications[seen:] {
			if predicate(note) {
				return note
			}
		}
		seen = len(c.notifications)
		if c.eof {
			c.t.Fatalf("acp process closed stdout while waiting for a notification\nstderr:\n%s",
				strings.Join(c.stderrLines, "\n"))
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("timeout after %s waiting for a notification; got %s\nstderr:\n%s",
				timeout, c.notificationDumpLocked(), strings.Join(c.stderrLines, "\n"))
		}
		c.cond.Wait()
	}
}

func (c *acpClient) permissionRequests() []permissionRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]permissionRequest(nil), c.permissionLog...)
}

// respondPermission sends a permission decision for a recorded server request.
func (c *acpClient) respondPermission(index int, option string) {
	c.mu.Lock()
	if index < 0 || index >= len(c.permissionIDs) {
		c.mu.Unlock()
		c.t.Fatalf("no permission request at index %d", index)
	}
	id := c.permissionIDs[index]
	c.mu.Unlock()
	c.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "result": permissionOutcome(option)})
}

func (c *acpClient) waitPermissionRequests(count int, timeout time.Duration) []permissionRequest {
	c.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		requests := c.permissionRequests()
		if len(requests) >= count {
			return requests
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("timeout waiting for %d permission requests, got %d", count, len(requests))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (c *acpClient) stderrSnapshot() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.stderrLines, "\n")
}

func (c *acpClient) stdoutLines() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.rawLines...)
}

func (c *acpClient) unparsableLines() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.unparsable...)
}

// stop closes stdin and waits for a clean exit.
func (c *acpClient) stop() {
	c.mu.Lock()
	eof := c.eof
	exited := c.exited
	c.mu.Unlock()
	if eof || exited {
		return
	}
	_ = c.stdin.Close()
	c.waitExit(10 * time.Second)
}

func (c *acpClient) waitExit(timeout time.Duration) int {
	c.mu.Lock()
	if c.exited {
		code := c.exitCode
		c.mu.Unlock()
		return code
	}
	c.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- c.cmd.Wait() }()
	code := -1
	select {
	case <-done:
		if c.cmd.ProcessState != nil {
			code = c.cmd.ProcessState.ExitCode()
		}
	case <-time.After(timeout):
		_ = c.cmd.Process.Kill()
		<-done
		c.t.Logf("acp process killed after %s; stderr:\n%s", timeout, c.stderrSnapshot())
	}
	c.mu.Lock()
	c.exitCode = code
	c.exited = true
	c.mu.Unlock()
	return code
}

func (c *acpClient) signal(sig os.Signal) {
	if c.cmd.Process != nil {
		_ = c.cmd.Process.Signal(sig)
	}
}

// ---------------------------------------------------------------------------
// Protocol helpers
// ---------------------------------------------------------------------------

func (c *acpClient) initialize() {
	c.t.Helper()
	resp := c.request("initialize", map[string]any{"protocolVersion": 1})
	if resp.Error != nil {
		c.t.Fatalf("initialize failed: %v", resp.Error)
	}
}

func (c *acpClient) newSession() string {
	c.t.Helper()
	return c.newSessionIn(c.workspaceDir())
}

func (c *acpClient) newSessionIn(cwd string) string {
	c.t.Helper()
	resp := c.request("session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}})
	if resp.Error != nil {
		c.t.Fatalf("session/new failed: %v", resp.Error)
	}
	var result struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil || result.SessionID == "" {
		c.t.Fatalf("session/new result has no sessionId: %s", resp.Result)
	}
	return result.SessionID
}

func (c *acpClient) workspaceDir() string { return c.cmd.Dir }

func (c *acpClient) prompt(sessionID, text string) rpcMessage {
	c.t.Helper()
	return c.requestTimeout("session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    []any{map[string]any{"type": "text", "text": text}},
	}, 60*time.Second)
}

func (c *acpClient) stopReason(t *testing.T, resp rpcMessage) string {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("prompt error: %v", resp.Error)
	}
	var result struct {
		StopReason string `json:"stopReason"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("decode prompt result: %v (%s)", err, resp.Result)
	}
	return result.StopReason
}

type promptResult struct {
	Response rpcMessage
	Err      error
}

// asyncPrompt runs a prompt without t.FailNow, for use from a goroutine. It
// returns only after the request has been written, so a following notification
// is ordered after it on the wire.
func (c *acpClient) asyncPrompt(sessionID, text string) <-chan promptResult {
	out := make(chan promptResult, 1)
	started := make(chan struct{})
	go func() {
		resp, err := c.tryRequestTimeoutStarted("session/prompt", map[string]any{
			"sessionId": sessionID,
			"prompt":    []any{map[string]any{"type": "text", "text": text}},
		}, 60*time.Second, started)
		out <- promptResult{Response: resp, Err: err}
	}()
	<-started
	return out
}

// updates returns every session/update payload for a session.
func (c *acpClient) updates(sessionID string) []map[string]any {
	var out []map[string]any
	for _, note := range c.notificationsSnapshot() {
		if note.Method != "session/update" {
			continue
		}
		var payload struct {
			SessionID string         `json:"sessionId"`
			Update    map[string]any `json:"update"`
		}
		if json.Unmarshal(note.Params, &payload) != nil {
			continue
		}
		if payload.SessionID != sessionID {
			continue
		}
		out = append(out, payload.Update)
	}
	return out
}

func (c *acpClient) updatesOfKind(sessionID, kind string) []map[string]any {
	var out []map[string]any
	for _, update := range c.updates(sessionID) {
		if update["sessionUpdate"] == kind {
			out = append(out, update)
		}
	}
	return out
}

func (c *acpClient) waitForUpdate(sessionID, kind string, timeout time.Duration) map[string]any {
	c.t.Helper()
	note := c.waitNotification(func(note rpcMessage) bool {
		if note.Method != "session/update" {
			return false
		}
		var payload struct {
			SessionID string         `json:"sessionId"`
			Update    map[string]any `json:"update"`
		}
		if json.Unmarshal(note.Params, &payload) != nil {
			return false
		}
		return payload.SessionID == sessionID && payload.Update["sessionUpdate"] == kind
	}, timeout)
	var payload struct {
		Update map[string]any `json:"update"`
	}
	_ = json.Unmarshal(note.Params, &payload)
	return payload.Update
}

func updateText(update map[string]any) string {
	raw, _ := update["content"].(map[string]any)
	if text, ok := raw["text"].(string); ok {
		return text
	}
	return ""
}

// toolNames extracts tool names from tool_call updates.
func toolCallNames(c *acpClient, sessionID string) []string {
	var out []string
	for _, update := range c.updatesOfKind(sessionID, "tool_call") {
		if name, ok := update["name"].(string); ok {
			out = append(out, name)
		}
	}
	return out
}

func decodeResult[T any](t *testing.T, resp rpcMessage) T {
	t.Helper()
	var value T
	if resp.Error != nil {
		t.Fatalf("unexpected error: %v", resp.Error)
	}
	if err := json.Unmarshal(resp.Result, &value); err != nil {
		t.Fatalf("decode result: %v (%s)", err, resp.Result)
	}
	return value
}

func assertNoError(t *testing.T, resp rpcMessage) {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected JSON-RPC error: %v", resp.Error)
	}
}

func assertErrorCode(t *testing.T, resp rpcMessage, code int) {
	t.Helper()
	if resp.Error == nil {
		t.Fatalf("expected error code %d, got result: %s", code, resp.Result)
	}
	if resp.Error.Code != code {
		t.Fatalf("error code = %d, want %d: %v", resp.Error.Code, code, resp.Error)
	}
}

func fileExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	return err == nil
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func contextWithTimeout(t *testing.T, d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

var _ = bytes.MinRead
