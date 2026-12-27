// Package wsutil contains shared WebSocket transport primitives used by the
// channel implementations. Protocol-specific framing, handshakes, heartbeats
// and event acknowledgement remain in the channel packages.
package wsutil

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// DefaultWriteTimeout bounds a single WebSocket write when no custom timeout
// is configured.
const DefaultWriteTimeout = 10 * time.Second

// Conn wraps a gorilla WebSocket connection with serialized writes and a
// per-write deadline. Reads must come from a single goroutine, matching
// gorilla's contract.
type Conn struct {
	ws           *websocket.Conn
	writeMu      sync.Mutex
	writeTimeout time.Duration
}

// New wraps an already-established WebSocket connection.
func New(ws *websocket.Conn) *Conn {
	return &Conn{ws: ws, writeTimeout: DefaultWriteTimeout}
}

// Dial opens a WebSocket connection, closes the handshake response body on
// both success and failure, and wraps the result in a Conn.
func Dial(
	ctx context.Context,
	rawURL string,
	header http.Header,
	handshakeTimeout time.Duration,
) (*Conn, error) {
	dialer := *websocket.DefaultDialer
	if handshakeTimeout > 0 {
		dialer.HandshakeTimeout = handshakeTimeout
	}

	ws, resp, err := dialer.DialContext(ctx, rawURL, header)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return nil, err
	}
	return New(ws), nil
}

// SetReadDeadline arms the read deadline for the next read.
func (c *Conn) SetReadDeadline(deadline time.Time) error {
	return c.ws.SetReadDeadline(deadline)
}

// SetWriteTimeout sets the per-write deadline. A non-positive timeout clears
// the write deadline, matching gorilla's default behavior.
func (c *Conn) SetWriteTimeout(timeout time.Duration) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.writeTimeout = timeout
}

// SetReadLimit caps the size of an inbound message.
func (c *Conn) SetReadLimit(limit int64) {
	c.ws.SetReadLimit(limit)
}

// ReadMessage reads one complete message. It must be called from a single
// goroutine.
func (c *Conn) ReadMessage() (int, []byte, error) {
	return c.ws.ReadMessage()
}

// ReadJSON reads one JSON message. It must be called from a single goroutine.
func (c *Conn) ReadJSON(v any) error {
	return c.ws.ReadJSON(v)
}

// WriteMessage serializes writes and applies the configured write deadline.
func (c *Conn) WriteMessage(messageType int, data []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	if err := c.armWriteDeadline(); err != nil {
		return err
	}
	return c.ws.WriteMessage(messageType, data)
}

// WriteJSON serializes writes and sends v as a JSON text message.
func (c *Conn) WriteJSON(v any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	if err := c.armWriteDeadline(); err != nil {
		return err
	}
	return c.ws.WriteJSON(v)
}

func (c *Conn) armWriteDeadline() error {
	if c.writeTimeout <= 0 {
		return c.ws.SetWriteDeadline(time.Time{})
	}
	return c.ws.SetWriteDeadline(time.Now().Add(c.writeTimeout))
}

// SetPongHandler installs the handler called when a pong frame is received.
func (c *Conn) SetPongHandler(handler func(string) error) {
	c.ws.SetPongHandler(handler)
}

// SetPingHandler installs the handler called when a ping frame is received.
func (c *Conn) SetPingHandler(handler func(string) error) {
	c.ws.SetPingHandler(handler)
}

// WriteControl writes a control frame. Gorilla allows control-frame writes to
// run concurrently with other writes.
func (c *Conn) WriteControl(messageType int, data []byte, deadline time.Time) error {
	return c.ws.WriteControl(messageType, data, deadline)
}

// Close closes the underlying connection.
func (c *Conn) Close() error {
	return c.ws.Close()
}

// CloseOnCancel closes the connection when ctx is done, which unblocks a
// pending ReadMessage. The returned stop function must be called exactly once
// to release the watcher.
func (c *Conn) CloseOnCancel(ctx context.Context) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = c.Close()
		case <-done:
		}
	}()
	return func() {
		close(done)
	}
}
