package feishu

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/sipeed/picoclaw/pkg/logger"
)

// Feishu long-connection protocol constants. The protocol is a websocket
// carrying protobuf frames (pbbp2.Frame). Only the fields used by event
// delivery are implemented here.
const (
	wsEndpointPath = "/callback/ws/endpoint"

	wsFrameTypeControl = 0
	wsFrameTypeData    = 1

	wsMessageTypeEvent = "event"
	wsMessageTypePing  = "ping"
	wsMessageTypePong  = "pong"

	wsDefaultPingInterval = 120 * time.Second
	wsPongGracePeriod     = 5 * time.Second
	wsMaxFrameBytes       = 16 << 20
	wsCombineTTL          = 5 * time.Second
)

type wsHeader struct {
	Key   string
	Value string
}

type wsFrame struct {
	SeqID           uint64
	LogID           uint64
	Service         int32
	Method          int32
	Headers         []wsHeader
	PayloadEncoding string
	PayloadType     string
	Payload         []byte
	LogIDNew        string
}

func (f *wsFrame) header(key string) string {
	for _, h := range f.Headers {
		if h.Key == key {
			return h.Value
		}
	}
	return ""
}

func (f *wsFrame) headerInt(key string) int {
	value, _ := strconv.Atoi(f.header(key))
	return value
}

func (f *wsFrame) addHeader(key, value string) {
	f.Headers = append(f.Headers, wsHeader{Key: key, Value: value})
}

func marshalWSFrame(frame *wsFrame) []byte {
	size := 64 + len(frame.Payload)
	for _, h := range frame.Headers {
		size += len(h.Key) + len(h.Value) + 8
	}
	out := make([]byte, 0, size)

	out = protowire.AppendTag(out, 1, protowire.VarintType)
	out = protowire.AppendVarint(out, frame.SeqID)
	out = protowire.AppendTag(out, 2, protowire.VarintType)
	out = protowire.AppendVarint(out, frame.LogID)
	out = protowire.AppendTag(out, 3, protowire.VarintType)
	out = protowire.AppendVarint(out, uint64(uint32(frame.Service)))
	out = protowire.AppendTag(out, 4, protowire.VarintType)
	out = protowire.AppendVarint(out, uint64(uint32(frame.Method)))

	for _, h := range frame.Headers {
		header := make([]byte, 0, len(h.Key)+len(h.Value)+8)
		header = protowire.AppendTag(header, 1, protowire.BytesType)
		header = protowire.AppendString(header, h.Key)
		header = protowire.AppendTag(header, 2, protowire.BytesType)
		header = protowire.AppendString(header, h.Value)
		out = protowire.AppendTag(out, 5, protowire.BytesType)
		out = protowire.AppendBytes(out, header)
	}
	if frame.PayloadEncoding != "" {
		out = protowire.AppendTag(out, 6, protowire.BytesType)
		out = protowire.AppendString(out, frame.PayloadEncoding)
	}
	if frame.PayloadType != "" {
		out = protowire.AppendTag(out, 7, protowire.BytesType)
		out = protowire.AppendString(out, frame.PayloadType)
	}
	if frame.Payload != nil {
		out = protowire.AppendTag(out, 8, protowire.BytesType)
		out = protowire.AppendBytes(out, frame.Payload)
	}
	if frame.LogIDNew != "" {
		out = protowire.AppendTag(out, 9, protowire.BytesType)
		out = protowire.AppendString(out, frame.LogIDNew)
	}
	return out
}

func unmarshalWSFrame(data []byte) (*wsFrame, error) {
	frame := &wsFrame{}
	for len(data) > 0 {
		number, wireType, tagLen := protowire.ConsumeTag(data)
		if tagLen < 0 {
			return nil, protowire.ParseError(tagLen)
		}
		data = data[tagLen:]

		switch number {
		case 1:
			value, rest, err := consumeWSVarint(data)
			if err != nil {
				return nil, err
			}
			frame.SeqID = value
			data = rest
		case 2:
			value, rest, err := consumeWSVarint(data)
			if err != nil {
				return nil, err
			}
			frame.LogID = value
			data = rest
		case 3:
			value, rest, err := consumeWSVarint(data)
			if err != nil {
				return nil, err
			}
			frame.Service = int32(value) //nolint:gosec // protocol uses int32
			data = rest
		case 4:
			value, rest, err := consumeWSVarint(data)
			if err != nil {
				return nil, err
			}
			frame.Method = int32(value) //nolint:gosec // protocol uses int32
			data = rest
		case 5:
			value, rest, err := consumeWSBytes(data)
			if err != nil {
				return nil, err
			}
			header, err := unmarshalWSHeader(value)
			if err != nil {
				return nil, err
			}
			frame.Headers = append(frame.Headers, header)
			data = rest
		case 6:
			value, rest, err := consumeWSString(data)
			if err != nil {
				return nil, err
			}
			frame.PayloadEncoding = value
			data = rest
		case 7:
			value, rest, err := consumeWSString(data)
			if err != nil {
				return nil, err
			}
			frame.PayloadType = value
			data = rest
		case 8:
			value, rest, err := consumeWSBytes(data)
			if err != nil {
				return nil, err
			}
			frame.Payload = value
			data = rest
		case 9:
			value, rest, err := consumeWSString(data)
			if err != nil {
				return nil, err
			}
			frame.LogIDNew = value
			data = rest
		default:
			skip := protowire.ConsumeFieldValue(number, wireType, data)
			if skip < 0 {
				return nil, protowire.ParseError(skip)
			}
			data = data[skip:]
		}
	}
	return frame, nil
}

func unmarshalWSHeader(data []byte) (wsHeader, error) {
	header := wsHeader{}
	for len(data) > 0 {
		number, wireType, tagLen := protowire.ConsumeTag(data)
		if tagLen < 0 {
			return header, protowire.ParseError(tagLen)
		}
		data = data[tagLen:]

		switch number {
		case 1:
			value, rest, err := consumeWSString(data)
			if err != nil {
				return header, err
			}
			header.Key = value
			data = rest
		case 2:
			value, rest, err := consumeWSString(data)
			if err != nil {
				return header, err
			}
			header.Value = value
			data = rest
		default:
			skip := protowire.ConsumeFieldValue(number, wireType, data)
			if skip < 0 {
				return header, protowire.ParseError(skip)
			}
			data = data[skip:]
		}
	}
	return header, nil
}

func consumeWSVarint(data []byte) (uint64, []byte, error) {
	value, n := protowire.ConsumeVarint(data)
	if n < 0 {
		return 0, nil, protowire.ParseError(n)
	}
	return value, data[n:], nil
}

func consumeWSBytes(data []byte) ([]byte, []byte, error) {
	value, n := protowire.ConsumeBytes(data)
	if n < 0 {
		return nil, nil, protowire.ParseError(n)
	}
	return value, data[n:], nil
}

func consumeWSString(data []byte) (string, []byte, error) {
	value, n := protowire.ConsumeString(data)
	if n < 0 {
		return "", nil, protowire.ParseError(n)
	}
	return value, data[n:], nil
}

// wsClientConfig is the heartbeat configuration sent by the server.
type wsClientConfig struct {
	PingInterval int `json:"PingInterval"`
}

func (c *wsClientConfig) pingInterval() time.Duration {
	if c == nil || c.PingInterval <= 0 {
		return wsDefaultPingInterval
	}
	return time.Duration(c.PingInterval) * time.Second
}

type wsEndpointResponse struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data *struct {
		URL          string          `json:"URL"`
		ClientConfig *wsClientConfig `json:"ClientConfig"`
	} `json:"data"`
}

// feishuWSClient maintains the Feishu long connection and reconnects with
// exponential backoff until its context is canceled.
type feishuWSClient struct {
	appID      string
	appSecret  string
	baseURL    string
	encryptKey string
	http       *http.Client
	handler    func(context.Context, *P2MessageReceiveV1) error
}

func newFeishuWSClient(
	appID, appSecret, baseURL, encryptKey string,
	handler func(context.Context, *P2MessageReceiveV1) error,
) *feishuWSClient {
	return &feishuWSClient{
		appID:      appID,
		appSecret:  appSecret,
		baseURL:    baseURL,
		encryptKey: encryptKey,
		http:       &http.Client{Timeout: 15 * time.Second},
		handler:    handler,
	}
}

func (c *feishuWSClient) Start(ctx context.Context) error {
	backoff := time.Second
	for {
		if contextDone(ctx) {
			return nil
		}

		endpoint, config, err := c.fetchEndpoint(ctx)
		if err != nil {
			if contextDone(ctx) {
				return nil
			}
			logger.WarnCF("feishu", "Failed to fetch websocket endpoint", map[string]any{
				"error": err.Error(),
			})
			if !sleepContext(ctx, jitter(backoff)) {
				return nil
			}
			backoff = nextBackoff(backoff)
			continue
		}

		conn, serviceID, err := c.dial(ctx, endpoint)
		if err != nil {
			if contextDone(ctx) {
				return nil
			}
			logger.WarnCF("feishu", "Failed to connect websocket", map[string]any{
				"error": err.Error(),
			})
			if !sleepContext(ctx, jitter(backoff)) {
				return nil
			}
			backoff = nextBackoff(backoff)
			continue
		}

		logger.InfoC("feishu", "Feishu websocket connected")
		backoff = time.Second
		c.runConnection(ctx, conn, serviceID, config)

		if contextDone(ctx) {
			return nil
		}
		logger.WarnC("feishu", "Feishu websocket disconnected, reconnecting")
		if !sleepContext(ctx, jitter(backoff)) {
			return nil
		}
		backoff = nextBackoff(backoff)
	}
}

func (c *feishuWSClient) fetchEndpoint(ctx context.Context) (string, *wsClientConfig, error) {
	payload, err := json.Marshal(map[string]string{
		"AppID":     c.appID,
		"AppSecret": c.appSecret,
	})
	if err != nil {
		return "", nil, fmt.Errorf("feishu ws endpoint encode: %w", err)
	}

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		c.baseURL+wsEndpointPath,
		bytes.NewReader(payload),
	)
	if err != nil {
		return "", nil, fmt.Errorf("feishu ws endpoint request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Locale", "zh")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("feishu ws endpoint request: %w", err)
	}
	defer resp.Body.Close()

	var result wsEndpointResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", nil, fmt.Errorf("feishu ws endpoint decode: %w", err)
	}
	if result.Code != 0 {
		return "", nil, &larkAPIError{Code: result.Code, Msg: result.Msg}
	}
	if result.Data == nil || result.Data.URL == "" {
		return "", nil, errors.New("feishu ws endpoint is empty")
	}
	return result.Data.URL, result.Data.ClientConfig, nil
}

func (c *feishuWSClient) dial(ctx context.Context, endpoint string) (*websocket.Conn, int64, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return nil, 0, fmt.Errorf("feishu ws endpoint parse: %w", err)
	}
	serviceID, _ := strconv.ParseInt(parsed.Query().Get("service_id"), 10, 32)

	dialer := *websocket.DefaultDialer
	dialer.HandshakeTimeout = 15 * time.Second
	conn, resp, err := dialer.DialContext(ctx, endpoint, nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return nil, 0, fmt.Errorf("feishu ws dial: %w", err)
	}
	conn.SetReadLimit(wsMaxFrameBytes)
	return conn, serviceID, nil
}

func (c *feishuWSClient) runConnection(
	ctx context.Context,
	conn *websocket.Conn,
	serviceID int64,
	config *wsClientConfig,
) {
	session := &wsSession{
		client:    c,
		conn:      conn,
		serviceID: serviceID,
		combine:   make(map[string]*partialPayload),
	}
	session.pingInterval.Store(int64(config.pingInterval()))

	connCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer conn.Close()

	// Closing the socket on cancellation unblocks ReadMessage immediately
	// instead of waiting for the read deadline.
	connDone := make(chan struct{})
	defer close(connDone)
	go func() {
		select {
		case <-connCtx.Done():
			_ = conn.Close()
		case <-connDone:
		}
	}()

	stopPing := make(chan struct{})
	defer close(stopPing)
	go session.pingLoop(connCtx, stopPing)

	session.readLoop(connCtx)
}

type wsSession struct {
	client    *feishuWSClient
	conn      *websocket.Conn
	serviceID int64

	writeMu      sync.Mutex
	pingInterval atomic.Int64

	combineMu sync.Mutex
	combine   map[string]*partialPayload
}

type partialPayload struct {
	parts   [][]byte
	expires time.Time
}

func (s *wsSession) pingLoop(ctx context.Context, stop <-chan struct{}) {
	for {
		if err := s.sendPing(); err != nil {
			logger.DebugCF("feishu", "Feishu websocket ping failed", map[string]any{
				"error": err.Error(),
			})
		}

		interval := time.Duration(s.pingInterval.Load())
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-stop:
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (s *wsSession) sendPing() error {
	frame := &wsFrame{
		Method:  wsFrameTypeControl,
		Service: int32(s.serviceID), //nolint:gosec // protocol uses int32
		Headers: []wsHeader{{Key: "type", Value: wsMessageTypePing}},
	}
	return s.write(marshalWSFrame(frame))
}

func (s *wsSession) readLoop(ctx context.Context) {
	for {
		interval := time.Duration(s.pingInterval.Load())
		deadline := time.Now().Add(2*interval + wsPongGracePeriod)
		if err := s.conn.SetReadDeadline(deadline); err != nil {
			return
		}

		messageType, message, err := s.conn.ReadMessage()
		if err != nil {
			if ctx.Err() == nil {
				logger.DebugCF("feishu", "Feishu websocket read failed", map[string]any{
					"error": err.Error(),
				})
			}
			return
		}
		if messageType != websocket.BinaryMessage {
			continue
		}

		frame, err := unmarshalWSFrame(message)
		if err != nil {
			logger.WarnCF("feishu", "Failed to decode websocket frame", map[string]any{
				"error": err.Error(),
			})
			continue
		}

		switch frame.Method {
		case wsFrameTypeControl:
			s.handleControlFrame(frame)
		case wsFrameTypeData:
			s.handleDataFrame(ctx, frame)
		}
	}
}

func (s *wsSession) handleControlFrame(frame *wsFrame) {
	if frame.header("type") != wsMessageTypePong || len(frame.Payload) == 0 {
		return
	}
	config := &wsClientConfig{}
	if err := json.Unmarshal(frame.Payload, config); err != nil {
		return
	}
	if config.PingInterval > 0 {
		s.pingInterval.Store(int64(time.Duration(config.PingInterval) * time.Second))
	}
}

func (s *wsSession) handleDataFrame(ctx context.Context, frame *wsFrame) {
	payload := frame.Payload
	if sum := frame.headerInt("sum"); sum > 1 {
		payload = s.combinePayload(frame, sum)
		if payload == nil {
			return
		}
	}

	if frame.header("type") != wsMessageTypeEvent {
		return
	}

	// Handle the event and acknowledge it asynchronously so that one slow
	// handler (e.g. media download) does not block the read loop.
	go func() {
		started := time.Now()
		err := func() (err error) {
			defer func() {
				if recovered := recover(); recovered != nil {
					err = fmt.Errorf("panic handling feishu event: %v", recovered)
				}
			}()
			return s.client.dispatch(ctx, payload)
		}()

		frame.addHeader("biz_rt", strconv.FormatInt(time.Since(started).Milliseconds(), 10))
		code := http.StatusOK
		if err != nil {
			code = http.StatusInternalServerError
			logger.ErrorCF("feishu", "Failed to handle websocket event", map[string]any{
				"error": err.Error(),
			})
		}
		frame.Payload = marshalEventResponse(code)

		if err := s.write(marshalWSFrame(frame)); err != nil {
			logger.DebugCF("feishu", "Failed to acknowledge websocket event", map[string]any{
				"error": err.Error(),
			})
		}
	}()
}

func (s *wsSession) combinePayload(frame *wsFrame, sum int) []byte {
	messageID := frame.header("message_id")
	if messageID == "" {
		return nil
	}
	seq := frame.headerInt("seq")
	if seq < 0 || seq >= sum {
		return nil
	}

	s.combineMu.Lock()
	defer s.combineMu.Unlock()

	now := time.Now()
	for key, partial := range s.combine {
		if now.After(partial.expires) {
			delete(s.combine, key)
		}
	}

	partial := s.combine[messageID]
	if partial == nil || len(partial.parts) != sum {
		partial = &partialPayload{parts: make([][]byte, sum)}
		s.combine[messageID] = partial
	}
	partial.parts[seq] = frame.Payload
	partial.expires = now.Add(wsCombineTTL)

	size := 0
	for _, part := range partial.parts {
		if len(part) == 0 {
			return nil
		}
		size += len(part)
	}

	payload := make([]byte, 0, size)
	for _, part := range partial.parts {
		payload = append(payload, part...)
	}
	delete(s.combine, messageID)
	return payload
}

func marshalEventResponse(code int) []byte {
	payload, _ := json.Marshal(map[string]any{
		"code":    code,
		"headers": nil,
		"data":    nil,
	})
	return payload
}

func (s *wsSession) write(payload []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if err := s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	return s.conn.WriteMessage(websocket.BinaryMessage, payload)
}

// dispatch decodes an event payload and forwards the message receive event
// to the channel. Other event types are acknowledged and ignored.
func (c *feishuWSClient) dispatch(ctx context.Context, payload []byte) error {
	payload, err := c.decryptEventPayload(payload)
	if err != nil {
		return err
	}

	var probe struct {
		Header *eventHeader `json:"header"`
	}
	if err := json.Unmarshal(payload, &probe); err != nil {
		return fmt.Errorf("feishu event decode: %w", err)
	}
	if probe.Header == nil || probe.Header.EventType != "im.message.receive_v1" {
		return nil
	}

	event := &P2MessageReceiveV1{}
	if err := json.Unmarshal(payload, event); err != nil {
		return fmt.Errorf("feishu message event decode: %w", err)
	}
	if event.Event == nil {
		return nil
	}
	return c.handler(ctx, event)
}

// decryptEventPayload supports the encrypted envelope used by Feishu webhook
// callbacks. Long-connection events are normally plain JSON, but decrypting
// here keeps behavior correct for both transports.
func (c *feishuWSClient) decryptEventPayload(payload []byte) ([]byte, error) {
	var envelope struct {
		Encrypt string `json:"encrypt"`
	}
	if err := json.Unmarshal(payload, &envelope); err == nil && envelope.Encrypt != "" {
		if c.encryptKey == "" {
			return nil, errors.New("feishu event is encrypted but encrypt_key is not configured")
		}
		return decryptFeishuEvent(envelope.Encrypt, c.encryptKey)
	}
	return payload, nil
}

func decryptFeishuEvent(encrypted, secret string) ([]byte, error) {
	buf, err := base64.StdEncoding.DecodeString(encrypted)
	if err != nil {
		return nil, fmt.Errorf("feishu event base64 decode: %w", err)
	}
	if len(buf) < aes.BlockSize {
		return nil, errors.New("feishu event cipher too short")
	}

	key := sha256.Sum256([]byte(secret))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, fmt.Errorf("feishu event cipher: %w", err)
	}

	iv := buf[:aes.BlockSize]
	buf = buf[aes.BlockSize:]
	if len(buf)%aes.BlockSize != 0 {
		return nil, errors.New("feishu event ciphertext is not block aligned")
	}

	mode := cipher.NewCBCDecrypter(block, iv)
	mode.CryptBlocks(buf, buf)

	start := bytes.IndexByte(buf, '{')
	end := bytes.LastIndexByte(buf, '}')
	if start < 0 || end < start {
		return nil, errors.New("feishu event plaintext is invalid")
	}
	return buf[start : end+1], nil
}

func contextDone(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

func sleepContext(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func nextBackoff(current time.Duration) time.Duration {
	const maxBackoff = 30 * time.Second
	next := current * 2
	if next > maxBackoff {
		return maxBackoff
	}
	return next
}

func jitter(delay time.Duration) time.Duration {
	if delay <= 0 {
		return 0
	}
	// ±20% jitter avoids reconnect storms after a Feishu outage.
	delta := float64(delay) * 0.2
	return time.Duration(float64(delay) + (rand.Float64()*2-1)*delta) //nolint:gosec // jitter only
}
