package sms

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func testSMSSettings() *config.SMSSettings {
	return &config.SMSSettings{
		AccountSID:  "AC123456",
		AuthToken:   *config.NewSecureString("twilio-auth-token"),
		PhoneNumber: "+15550000001",
		WebhookURL:  "https://example.com/webhook/sms",
	}
}

func newTestSMSChannel(t *testing.T, cfg *config.SMSSettings, allowFrom ...string) (*SMSChannel, *bus.MessageBus) {
	t.Helper()
	if allowFrom == nil {
		allowFrom = []string{"*"}
	}
	mb := bus.NewMessageBus()
	ch, err := NewSMSChannel(&config.Channel{
		Enabled:   true,
		AllowFrom: config.FlexibleStringSlice(allowFrom),
	}, cfg, mb)
	require.NoError(t, err)
	require.NoError(t, ch.Start(context.Background()))
	t.Cleanup(func() { _ = ch.Stop(context.Background()) })
	return ch, mb
}

func twilioSignature(token, webhookURL string, params url.Values) string {
	mac := hmac.New(sha1.New, []byte(token))
	mac.Write([]byte(webhookURL))
	keys := make([]string, 0, len(params))
	for key := range params {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		for _, value := range params[key] {
			mac.Write([]byte(key))
			mac.Write([]byte(value))
		}
	}
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func doSMSWebhook(t *testing.T, ch *SMSChannel, params url.Values, signature string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, ch.WebhookPath(), strings.NewReader(params.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if signature != "" {
		req.Header.Set(twilioSignatureHeader, signature)
	}
	rec := httptest.NewRecorder()
	ch.ServeHTTP(rec, req)
	return rec
}

func assertNoInbound(t *testing.T, mb *bus.MessageBus) {
	t.Helper()
	select {
	case msg := <-mb.InboundChan():
		t.Fatalf("unexpected inbound message: %+v", msg)
	default:
	}
}

func TestNewSMSChannelValidation(t *testing.T) {
	valid := func() *config.SMSSettings {
		return &config.SMSSettings{
			AccountSID:  "AC123",
			AuthToken:   *config.NewSecureString("token"),
			PhoneNumber: "+15550000001",
			WebhookURL:  "https://example.com/webhook/sms",
		}
	}

	tests := []struct {
		name      string
		mutate    func(*config.SMSSettings)
		expectErr string
	}{
		{
			name:      "missing account sid",
			mutate:    func(c *config.SMSSettings) { c.AccountSID = " " },
			expectErr: "account_sid is required",
		},
		{
			name:      "missing auth token",
			mutate:    func(c *config.SMSSettings) { c.AuthToken.Set(" ") },
			expectErr: "auth_token is required",
		},
		{
			name:      "missing phone number",
			mutate:    func(c *config.SMSSettings) { c.PhoneNumber = "" },
			expectErr: "phone_number is required",
		},
		{
			name:      "missing webhook url",
			mutate:    func(c *config.SMSSettings) { c.WebhookURL = "" },
			expectErr: "webhook_url is required",
		},
		{
			name:      "invalid webhook url",
			mutate:    func(c *config.SMSSettings) { c.WebhookURL = "not a url" },
			expectErr: "webhook_url must be an absolute http(s) URL",
		},
		{
			name:      "webhook url wrong scheme",
			mutate:    func(c *config.SMSSettings) { c.WebhookURL = "ftp://example.com/webhook" },
			expectErr: "webhook_url must be an absolute http(s) URL",
		},
		{
			name:      "webhook path without slash",
			mutate:    func(c *config.SMSSettings) { c.WebhookPath = "webhook/sms" },
			expectErr: "webhook_path must start with '/'",
		},
		{
			name: "insecure without webhook url",
			mutate: func(c *config.SMSSettings) {
				c.WebhookURL = ""
				c.InsecureNoSignature = true
			},
		},
		{
			name: "valid",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := valid()
			if tt.mutate != nil {
				tt.mutate(cfg)
			}
			ch, err := NewSMSChannel(&config.Channel{Enabled: true}, cfg, bus.NewMessageBus())
			if tt.expectErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.expectErr)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, ch)
			assert.Equal(t, maxSMSLength, ch.MaxMessageLength())
			assert.Equal(t, "/webhook/sms", ch.WebhookPath())
		})
	}
}

func TestSMSChannelCustomWebhookPath(t *testing.T) {
	cfg := testSMSSettings()
	cfg.WebhookPath = "/hooks/twilio"
	ch, _ := newTestSMSChannel(t, cfg)
	assert.Equal(t, "/hooks/twilio", ch.WebhookPath())
}

func TestSMSWebhookRejectsNonPost(t *testing.T) {
	ch, _ := newTestSMSChannel(t, testSMSSettings())

	req := httptest.NewRequest(http.MethodGet, ch.WebhookPath(), nil)
	rec := httptest.NewRecorder()
	ch.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
	assert.Equal(t, http.MethodPost, rec.Header().Get("Allow"))
}

func TestSMSWebhookRejectsOversizedBody(t *testing.T) {
	ch, _ := newTestSMSChannel(t, testSMSSettings())

	oversized := strings.Repeat("A", maxWebhookBodySize+1)
	req := httptest.NewRequest(http.MethodPost, ch.WebhookPath(), strings.NewReader(oversized))
	req.Header.Set(twilioSignatureHeader, "invalid")
	rec := httptest.NewRecorder()
	ch.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	assert.Contains(t, rec.Body.String(), "<Response>")
}

func TestSMSWebhookRejectsInvalidForm(t *testing.T) {
	ch, _ := newTestSMSChannel(t, testSMSSettings())

	req := httptest.NewRequest(http.MethodPost, ch.WebhookPath(), strings.NewReader("From=%zz"))
	req.Header.Set(twilioSignatureHeader, "invalid")
	rec := httptest.NewRecorder()
	ch.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestSMSWebhookRejectsMissingOrInvalidSignature(t *testing.T) {
	ch, mb := newTestSMSChannel(t, testSMSSettings())
	params := url.Values{
		"From":       {"+15550000002"},
		"To":         {"+15550000001"},
		"Body":       {"hello"},
		"MessageSid": {"SM1"},
	}

	for _, sig := range []string{"", "invalid-signature"} {
		rec := doSMSWebhook(t, ch, params, sig)
		assert.Equal(t, http.StatusForbidden, rec.Code)
		assertNoInbound(t, mb)
	}
}

func TestSMSWebhookAcceptsValidSignatureAndPublishesInbound(t *testing.T) {
	cfg := testSMSSettings()
	ch, mb := newTestSMSChannel(t, cfg)
	params := url.Values{
		"From":       {"+15550000002"},
		"To":         {"+15550000001"},
		"Body":       {"hello from sms"},
		"MessageSid": {"SM123"},
		"AccountSid": {"AC123456"},
	}
	sig := twilioSignature(cfg.AuthToken.String(), cfg.WebhookURL, params)

	rec := doSMSWebhook(t, ch, params, sig)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/xml; charset=utf-8", rec.Header().Get("Content-Type"))
	assert.Equal(t, emptyTwiml, rec.Body.String())

	select {
	case msg := <-mb.InboundChan():
		assert.Equal(t, "sms", msg.Channel)
		assert.Equal(t, "+15550000002", msg.ChatID)
		assert.Equal(t, "+15550000002", msg.SenderID)
		assert.Equal(t, "sms:+15550000002", msg.Sender.CanonicalID)
		assert.Equal(t, "sms", msg.Sender.Platform)
		assert.Equal(t, "hello from sms", msg.Content)
		assert.Equal(t, "SM123", msg.MessageID)
		assert.Equal(t, "direct", msg.Context.ChatType)
	case <-time.After(time.Second):
		t.Fatal("expected inbound message to be published")
	}
}

func TestSMSWebhookInsecureNoSignature(t *testing.T) {
	cfg := testSMSSettings()
	cfg.WebhookURL = ""
	cfg.InsecureNoSignature = true
	ch, mb := newTestSMSChannel(t, cfg)
	params := url.Values{
		"From": {"+15550000002"},
		"Body": {"no signature"},
	}
	rec := doSMSWebhook(t, ch, params, "")
	assert.Equal(t, http.StatusOK, rec.Code)
	select {
	case msg := <-mb.InboundChan():
		assert.Equal(t, "no signature", msg.Content)
	case <-time.After(time.Second):
		t.Fatal("expected inbound message to be published")
	}
}

func TestSMSWebhookIgnoresEchoAndEmptyFields(t *testing.T) {
	cfg := testSMSSettings()
	ch, mb := newTestSMSChannel(t, cfg)

	echo := url.Values{
		"From":       {cfg.PhoneNumber},
		"Body":       {"echo"},
		"MessageSid": {"SM-echo"},
	}
	rec := doSMSWebhook(t, ch, echo, twilioSignature(cfg.AuthToken.String(), cfg.WebhookURL, echo))
	assert.Equal(t, http.StatusOK, rec.Code)
	assertNoInbound(t, mb)

	empty := url.Values{"From": {"+15550000002"}, "Body": {"   "}}
	rec = doSMSWebhook(t, ch, empty, twilioSignature(cfg.AuthToken.String(), cfg.WebhookURL, empty))
	assert.Equal(t, http.StatusOK, rec.Code)
	assertNoInbound(t, mb)
}

func TestSMSWebhookDeduplicatesMessageSid(t *testing.T) {
	cfg := testSMSSettings()
	ch, mb := newTestSMSChannel(t, cfg)
	params := url.Values{
		"From":       {"+15550000002"},
		"Body":       {"first"},
		"MessageSid": {"SM-repeat"},
	}
	sig := twilioSignature(cfg.AuthToken.String(), cfg.WebhookURL, params)

	rec := doSMSWebhook(t, ch, params, sig)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Len(t, mb.InboundChan(), 1)
	<-mb.InboundChan()

	params.Set("Body", "retry")
	sig = twilioSignature(cfg.AuthToken.String(), cfg.WebhookURL, params)
	rec = doSMSWebhook(t, ch, params, sig)
	assert.Equal(t, http.StatusOK, rec.Code)
	assertNoInbound(t, mb)
}

func TestSMSWebhookRetriesAfterPublishFailure(t *testing.T) {
	cfg := testSMSSettings()
	ch, mb := newTestSMSChannel(t, cfg)
	params := url.Values{
		"From":       {"+15550000002"},
		"Body":       {"retry me"},
		"MessageSid": {"SM-retry"},
	}
	sig := twilioSignature(cfg.AuthToken.String(), cfg.WebhookURL, params)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, ch.WebhookPath(), strings.NewReader(params.Encode())).WithContext(ctx)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set(twilioSignatureHeader, sig)
	rec := httptest.NewRecorder()
	ch.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assertNoInbound(t, mb)

	rec = doSMSWebhook(t, ch, params, sig)
	assert.Equal(t, http.StatusOK, rec.Code)
	select {
	case msg := <-mb.InboundChan():
		assert.Equal(t, "retry me", msg.Content)
		assert.Equal(t, "SM-retry", msg.MessageID)
	case <-time.After(time.Second):
		t.Fatal("expected retried message to be published")
	}
}

func TestSMSWebhookAllowFromFiltersSenders(t *testing.T) {
	cfg := testSMSSettings()
	ch, mb := newTestSMSChannel(t, cfg, "+15550000099")

	blocked := url.Values{
		"From":       {"+15550000002"},
		"Body":       {"blocked"},
		"MessageSid": {"SM-blocked"},
	}
	rec := doSMSWebhook(t, ch, blocked, twilioSignature(cfg.AuthToken.String(), cfg.WebhookURL, blocked))
	assert.Equal(t, http.StatusOK, rec.Code)
	assertNoInbound(t, mb)

	allowed := url.Values{
		"From":       {"+15550000099"},
		"Body":       {"allowed"},
		"MessageSid": {"SM-allowed"},
	}
	rec = doSMSWebhook(t, ch, allowed, twilioSignature(cfg.AuthToken.String(), cfg.WebhookURL, allowed))
	assert.Equal(t, http.StatusOK, rec.Code)
	select {
	case msg := <-mb.InboundChan():
		assert.Equal(t, "allowed", msg.Content)
	case <-time.After(time.Second):
		t.Fatal("expected allowed sender message to be published")
	}
}

func TestSMSWebhookSignatureDefaultPortVariant(t *testing.T) {
	cfg := testSMSSettings()
	cfg.WebhookURL = "https://example.com:443/webhook/sms"
	ch, _ := newTestSMSChannel(t, cfg)
	params := url.Values{
		"From": {"+15550000002"},
		"Body": {"port variant"},
	}
	sig := twilioSignature(cfg.AuthToken.String(), "https://example.com/webhook/sms", params)

	rec := doSMSWebhook(t, ch, params, sig)
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestPortVariantURL(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"https://example.com/webhook/sms", "https://example.com:443/webhook/sms"},
		{"https://example.com:443/webhook/sms?x=1", "https://example.com/webhook/sms?x=1"},
		{"http://example.com/hook", "http://example.com:80/hook"},
		{"http://example.com:80/hook", "http://example.com/hook"},
		{"https://example.com:8443/hook", ""},
		{"ftp://example.com/hook", ""},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, portVariantURL(tt.in), tt.in)
	}
}

func TestSMSChannelValidSignature(t *testing.T) {
	cfg := testSMSSettings()
	ch, _ := newTestSMSChannel(t, cfg)
	params := url.Values{
		"From": {"+15550000002"},
		"Body": {"hello"},
	}

	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.Header.Set(twilioSignatureHeader, twilioSignature(cfg.AuthToken.String(), cfg.WebhookURL, params))
	assert.True(t, ch.validSignature(req, params))

	req.Header.Set(twilioSignatureHeader, "bad")
	assert.False(t, ch.validSignature(req, params))

	req.Header.Del(twilioSignatureHeader)
	assert.False(t, ch.validSignature(req, params))

	// Fail closed if the auth token is somehow empty.
	ch.config.AuthToken.Set("")
	req.Header.Set(twilioSignatureHeader, twilioSignature("", cfg.WebhookURL, params))
	assert.False(t, ch.validSignature(req, params))
}

func TestSMSChannelSend(t *testing.T) {
	type captured struct {
		method      string
		path        string
		contentType string
		username    string
		password    string
		from        string
		to          string
		body        string
	}
	capturedCh := make(chan captured, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		user, pass, _ := r.BasicAuth()
		capturedCh <- captured{
			method:      r.Method,
			path:        r.URL.Path,
			contentType: r.Header.Get("Content-Type"),
			username:    user,
			password:    pass,
			from:        r.PostForm.Get("From"),
			to:          r.PostForm.Get("To"),
			body:        r.PostForm.Get("Body"),
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sid":"SM123","status":"queued"}`))
	}))
	defer srv.Close()

	ch, _ := newTestSMSChannel(t, testSMSSettings())
	ch.apiBase = srv.URL + "/2010-04-01/Accounts"
	ch.client = srv.Client()

	ids, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "+15559990000",
		Content: "**Hello** _world_\n\n```go\nfmt.Println(1)\n```",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"SM123"}, ids)

	got := <-capturedCh
	assert.Equal(t, http.MethodPost, got.method)
	assert.Equal(t, "/2010-04-01/Accounts/AC123456/Messages.json", got.path)
	assert.Equal(t, "application/x-www-form-urlencoded", got.contentType)
	assert.Equal(t, "AC123456", got.username)
	assert.Equal(t, "twilio-auth-token", got.password)
	assert.Equal(t, "+15550000001", got.from)
	assert.Equal(t, "+15559990000", got.to)
	assert.Equal(t, "Hello world\n\nfmt.Println(1)", got.body)
}

func TestSMSChannelSendNotRunning(t *testing.T) {
	ch, err := NewSMSChannel(&config.Channel{Enabled: true}, testSMSSettings(), bus.NewMessageBus())
	require.NoError(t, err)

	_, err = ch.Send(context.Background(), bus.OutboundMessage{ChatID: "+15559990000", Content: "hello"})
	assert.ErrorIs(t, err, channels.ErrNotRunning)
}

func TestSMSChannelSendEmptyContentSkipsRequest(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ch, _ := newTestSMSChannel(t, testSMSSettings())
	ch.apiBase = srv.URL
	ch.client = srv.Client()

	ids, err := ch.Send(context.Background(), bus.OutboundMessage{ChatID: "+15559990000", Content: "   "})
	require.NoError(t, err)
	assert.Nil(t, ids)
	assert.Equal(t, int32(0), calls.Load())
}

func TestSMSChannelSendMissingChatID(t *testing.T) {
	ch, _ := newTestSMSChannel(t, testSMSSettings())
	_, err := ch.Send(context.Background(), bus.OutboundMessage{Content: "hello"})
	assert.ErrorIs(t, err, channels.ErrSendFailed)
}

func TestSMSChannelSendErrorClassification(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		retryAfter string
		wantErr    error
		wantRetry  time.Duration
	}{
		{
			name:    "bad request permanent",
			status:  http.StatusBadRequest,
			body:    `{"code":21211,"message":"The 'To' number is not valid"}`,
			wantErr: channels.ErrSendFailed,
		},
		{
			name:    "unauthorized permanent",
			status:  http.StatusUnauthorized,
			body:    `{"code":20003,"message":"Authentication Error"}`,
			wantErr: channels.ErrSendFailed,
		},
		{
			name:       "rate limited with retry after",
			status:     http.StatusTooManyRequests,
			body:       `{"code":20429,"message":"Too Many Requests"}`,
			retryAfter: "7",
			wantErr:    channels.ErrRateLimit,
			wantRetry:  7 * time.Second,
		},
		{
			name:    "server error temporary",
			status:  http.StatusInternalServerError,
			body:    "upstream failure",
			wantErr: channels.ErrTemporary,
		},
		{
			name:    "service unavailable temporary",
			status:  http.StatusServiceUnavailable,
			body:    `{"code":20500,"message":"Service unavailable"}`,
			wantErr: channels.ErrTemporary,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.retryAfter != "" {
					w.Header().Set("Retry-After", tt.retryAfter)
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()

			ch, _ := newTestSMSChannel(t, testSMSSettings())
			ch.apiBase = srv.URL
			ch.client = srv.Client()

			_, err := ch.Send(context.Background(), bus.OutboundMessage{ChatID: "+15559990000", Content: "hello"})
			require.Error(t, err)
			assert.ErrorIs(t, err, tt.wantErr)

			if tt.wantRetry > 0 {
				got, ok := channels.RateLimitRetryAfter(err)
				assert.True(t, ok)
				assert.Equal(t, tt.wantRetry, got)
			} else {
				assert.False(t, errors.Is(err, channels.ErrRateLimit))
			}
		})
	}
}

func TestSMSChannelSendNetworkErrorIsTemporary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	srv.Close()

	ch, _ := newTestSMSChannel(t, testSMSSettings())
	ch.apiBase = srv.URL
	ch.client = srv.Client()

	_, err := ch.Send(context.Background(), bus.OutboundMessage{ChatID: "+15559990000", Content: "hello"})
	require.Error(t, err)
	assert.ErrorIs(t, err, channels.ErrTemporary)
}

func TestStripMarkdown(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"bold", "**bold** text", "bold text"},
		{"italic star", "*italic* text", "italic text"},
		{"bold underscore", "__bold__ text", "bold text"},
		{"italic underscore", "_italic_ text", "italic text"},
		{"code block", "```go\nfmt.Println(1)\n```", "fmt.Println(1)"},
		{"inline code", "use `code` here", "use code here"},
		{"heading", "## Header\nbody", "Header\nbody"},
		{"link", "click [here](https://example.com) now", "click here now"},
		{"blank lines", "a\n\n\n\nb", "a\n\nb"},
		{"mixed", "**bold** and *italic* and [link](https://x.test)", "bold and italic and link"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, stripMarkdown(tt.in))
		})
	}
}

func TestSMSDedup(t *testing.T) {
	d := newSMSDedup(2, time.Hour)
	now := int64(time.Hour)
	assert.False(t, d.seen("a", now))
	assert.True(t, d.seen("a", now+1))
	assert.False(t, d.seen("b", now))
	assert.False(t, d.seen("c", now)) // evicts "a"
	assert.Len(t, d.bySID, 2)
	assert.False(t, d.seen("a", now+2)) // evicted, accepted again
	assert.Len(t, d.bySID, 2)

	d2 := newSMSDedup(2, time.Hour)
	assert.False(t, d2.seen("x", now))
	assert.True(t, d2.seen("x", now+int64(time.Hour)-1))
	assert.False(t, d2.seen("x", now+int64(time.Hour)+1))
	assert.True(t, d2.seen("x", now+int64(time.Hour)+2))

	d2.forget("x")
	assert.False(t, d2.seen("x", now+int64(time.Hour)+3))
}

func TestSMSChannelServesWebhookInterface(t *testing.T) {
	cfg := testSMSSettings()
	ch, _ := newTestSMSChannel(t, cfg)
	var _ channels.WebhookHandler = ch
	assert.Equal(t, cfg.WebhookURL, ch.config.WebhookURL)
}
