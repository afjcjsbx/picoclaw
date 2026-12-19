// Package handoff implements PicoClaw's isolated browser handoff.
//
// It launches a dedicated headless Chromium/Chrome process with a fresh
// temporary profile, copies only the current page origin's session state into it,
// and streams the page to the user over a one-time WebSocket view. The agent
// browser (the CDP source) is never used to display or capture the handoff
// page, and credentials or payment data never enter the model context.
package handoff

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const (
	cdpReadLimitBytes = 4 << 20
	cdpCallTimeout    = 10 * time.Second
)

type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type cdpEnvelope struct {
	ID     int64           `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *cdpError       `json:"error,omitempty"`
}

func (e *cdpError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("CDP error %d: %s", e.Code, e.Message)
}

type cdpClient struct {
	conn *websocket.Conn

	writeMu sync.Mutex
	nextID  atomic.Int64

	mu      sync.Mutex
	pending map[int64]chan cdpEnvelope
	events  map[string]func(json.RawMessage)
	waiters map[string][]chan json.RawMessage

	closed    chan struct{}
	closeOnce sync.Once
}

func dialCDP(ctx context.Context, wsURL string) (*cdpClient, error) {
	dialer := websocket.Dialer{
		HandshakeTimeout: 5 * time.Second,
		Proxy:            nil,
	}
	conn, resp, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, fmt.Errorf("connect CDP websocket: %w", err)
	}
	conn.SetReadLimit(cdpReadLimitBytes)
	c := &cdpClient{
		conn:    conn,
		pending: make(map[int64]chan cdpEnvelope),
		events:  make(map[string]func(json.RawMessage)),
		waiters: make(map[string][]chan json.RawMessage),
		closed:  make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

func (c *cdpClient) readLoop() {
	defer c.Close()
	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		var env cdpEnvelope
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}
		if env.ID != 0 {
			c.mu.Lock()
			ch := c.pending[env.ID]
			delete(c.pending, env.ID)
			c.mu.Unlock()
			if ch != nil {
				select {
				case ch <- env:
				default:
				}
			}
			continue
		}
		if env.Method == "" {
			continue
		}
		c.mu.Lock()
		handler := c.events[env.Method]
		waiters := c.waiters[env.Method]
		if len(waiters) > 0 {
			delete(c.waiters, env.Method)
		}
		c.mu.Unlock()
		if handler != nil {
			handler(env.Params)
		}
		for _, waiter := range waiters {
			select {
			case waiter <- env.Params:
			default:
			}
		}
	}
}

func (c *cdpClient) onEvent(method string, handler func(json.RawMessage)) {
	c.mu.Lock()
	c.events[method] = handler
	c.mu.Unlock()
}

// waitEvent registers a one-shot waiter for the next event with method.
func (c *cdpClient) waitEvent(method string) chan json.RawMessage {
	ch := make(chan json.RawMessage, 1)
	c.mu.Lock()
	select {
	case <-c.closed:
		c.mu.Unlock()
		close(ch)
		return ch
	default:
	}
	c.waiters[method] = append(c.waiters[method], ch)
	c.mu.Unlock()
	return ch
}

func (c *cdpClient) cancelWait(method string, ch chan json.RawMessage) {
	c.mu.Lock()
	list := c.waiters[method]
	for i, waiter := range list {
		if waiter == ch {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(c.waiters, method)
	} else {
		c.waiters[method] = list
	}
	c.mu.Unlock()
}

func (c *cdpClient) writeJSON(v any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	select {
	case <-c.closed:
		return errors.New("CDP connection closed")
	default:
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(cdpCallTimeout))
	err := c.conn.WriteJSON(v)
	_ = c.conn.SetWriteDeadline(time.Time{})
	return err
}

func (c *cdpClient) notify(method string, params any) {
	id := c.nextID.Add(1)
	env := map[string]any{"id": id, "method": method}
	if params != nil {
		env["params"] = params
	}
	_ = c.writeJSON(env)
}

func (c *cdpClient) Call(ctx context.Context, method string, params any, result any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(ctx, cdpCallTimeout)
	defer cancel()

	id := c.nextID.Add(1)
	env := map[string]any{"id": id, "method": method}
	if params != nil {
		env["params"] = params
	}
	ch := make(chan cdpEnvelope, 1)
	c.mu.Lock()
	select {
	case <-c.closed:
		c.mu.Unlock()
		return errors.New("CDP connection closed")
	default:
	}
	c.pending[id] = ch
	c.mu.Unlock()

	cleanup := func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}
	if err := c.writeJSON(env); err != nil {
		cleanup()
		return fmt.Errorf("CDP %s: %w", method, err)
	}
	select {
	case resp := <-ch:
		if resp.Error != nil {
			return fmt.Errorf("CDP %s: %w", method, resp.Error)
		}
		if result != nil && len(resp.Result) > 0 {
			if err := json.Unmarshal(resp.Result, result); err != nil {
				return fmt.Errorf("decode CDP %s result: %w", method, err)
			}
		}
		return nil
	case <-callCtx.Done():
		cleanup()
		return fmt.Errorf("CDP %s: %w", method, callCtx.Err())
	case <-c.closed:
		cleanup()
		return fmt.Errorf("CDP %s: connection closed", method)
	}
}

func (c *cdpClient) Close() {
	c.closeOnce.Do(func() {
		close(c.closed)
		_ = c.conn.Close()
		c.mu.Lock()
		c.pending = make(map[int64]chan cdpEnvelope)
		c.mu.Unlock()
	})
}
