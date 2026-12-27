// Package sms implements the Twilio SMS channel.
//
// It is intentionally stdlib-only and event-driven: inbound SMS arrive on the
// shared Gateway HTTP server via a Twilio webhook (signature verified), and
// replies are sent through the Twilio REST API. There are no polling loops or
// background goroutines. State is bounded to a small MessageSid dedup ring.
package sms

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/identity"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

const (
	channelName        = "sms"
	twilioAPIBase      = "https://api.twilio.com/2010-04-01/Accounts"
	maxSMSLength       = 1600 // ~10 SMS segments, same cap as Hermes
	maxWebhookBodySize = 64 << 10
	maxResponseBody    = 8 << 10
	emptyTwiml         = `<?xml version="1.0" encoding="UTF-8"?><Response></Response>`

	smsDedupCapacity = 256
	smsDedupTTL      = 24 * time.Hour

	twilioSignatureHeader = "X-Twilio-Signature"
)

// SMSChannel implements channels.Channel and channels.WebhookHandler for
// Twilio SMS.
type SMSChannel struct {
	*channels.BaseChannel
	config  *config.SMSSettings
	client  *http.Client
	apiBase string
	dedup   *smsDedup
}

// NewSMSChannel creates a new Twilio SMS channel.
func NewSMSChannel(
	bc *config.Channel,
	cfg *config.SMSSettings,
	messageBus *bus.MessageBus,
) (*SMSChannel, error) {
	if cfg == nil {
		return nil, fmt.Errorf("sms: settings are required")
	}

	// Normalize a private copy so credentials are trimmed once and the caller's
	// config is never mutated.
	normalized := *cfg
	normalized.AccountSID = strings.TrimSpace(cfg.AccountSID)
	authToken := strings.TrimSpace(cfg.AuthToken.String())
	normalized.AuthToken.Set(authToken)
	normalized.PhoneNumber = strings.TrimSpace(cfg.PhoneNumber)
	normalized.WebhookURL = strings.TrimSpace(cfg.WebhookURL)
	normalized.WebhookPath = strings.TrimSpace(cfg.WebhookPath)

	switch {
	case normalized.AccountSID == "":
		return nil, fmt.Errorf("sms: account_sid is required")
	case authToken == "":
		return nil, fmt.Errorf("sms: auth_token is required")
	case normalized.PhoneNumber == "":
		return nil, fmt.Errorf("sms: phone_number is required")
	}

	if normalized.WebhookURL == "" && !normalized.InsecureNoSignature {
		return nil, fmt.Errorf(
			"sms: webhook_url is required for Twilio signature validation " +
				"(set insecure_no_signature only for local development)",
		)
	}
	if normalized.WebhookURL != "" {
		u, err := url.Parse(normalized.WebhookURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return nil, fmt.Errorf("sms: webhook_url must be an absolute http(s) URL")
		}
	}
	if normalized.WebhookPath != "" && !strings.HasPrefix(normalized.WebhookPath, "/") {
		return nil, fmt.Errorf("sms: webhook_path must start with '/'")
	}

	base := channels.NewBaseChannel(
		channelName,
		&normalized,
		messageBus,
		bc.AllowFrom,
		channels.WithMaxMessageLength(maxSMSLength),
		channels.WithReasoningChannelID(bc.ReasoningChannelID),
	)

	return &SMSChannel{
		BaseChannel: base,
		config:      &normalized,
		client: &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				MaxIdleConns:          2,
				MaxIdleConnsPerHost:   2,
				IdleConnTimeout:       90 * time.Second,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: 30 * time.Second,
			},
		},
		apiBase: twilioAPIBase,
		dedup:   newSMSDedup(smsDedupCapacity, smsDedupTTL),
	}, nil
}

// Start starts the channel. Inbound HTTP is served by the shared Gateway server.
func (c *SMSChannel) Start(ctx context.Context) error {
	if c.config.WebhookURL == "" {
		logger.WarnC(
			channelName,
			"Twilio signature validation is DISABLED (insecure_no_signature=true); "+
				"any client that can reach the webhook can inject messages",
		)
	}
	logger.InfoCF(channelName, "Starting SMS channel", map[string]any{
		"phone_number": redactPhone(c.config.PhoneNumber),
		"webhook_path": c.WebhookPath(),
	})
	c.SetRunning(true)
	return nil
}

// Stop stops the channel and releases idle HTTP connections.
func (c *SMSChannel) Stop(ctx context.Context) error {
	logger.InfoC(channelName, "Stopping SMS channel")
	c.SetRunning(false)
	if c.client != nil {
		c.client.CloseIdleConnections()
	}
	return nil
}

// WebhookPath returns the shared Gateway path for Twilio webhook callbacks.
func (c *SMSChannel) WebhookPath() string {
	if c.config.WebhookPath != "" {
		return c.config.WebhookPath
	}
	return "/webhook/sms"
}

// Send sends an SMS through the Twilio Messages API.
func (c *SMSChannel) Send(ctx context.Context, msg bus.OutboundMessage) ([]string, error) {
	if !c.IsRunning() {
		return nil, channels.ErrNotRunning
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	to := strings.TrimSpace(msg.ChatID)
	if to == "" {
		return nil, fmt.Errorf("sms: chat_id is required: %w", channels.ErrSendFailed)
	}
	body := stripMarkdown(msg.Content)
	if body == "" {
		return nil, nil
	}

	form := "From=" + url.QueryEscape(c.config.PhoneNumber) +
		"&To=" + url.QueryEscape(to) +
		"&Body=" + url.QueryEscape(body)
	endpoint := c.apiBase + "/" + url.PathEscape(c.config.AccountSID) + "/Messages.json"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form))
	if err != nil {
		return nil, fmt.Errorf("sms: create request: %w", channels.ErrSendFailed)
	}
	req.SetBasicAuth(c.config.AccountSID, c.config.AuthToken.String())
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.client.Do(req)
	if err != nil {
		logger.ErrorCF(channelName, "Failed to send message", map[string]any{
			"to":    redactPhone(to),
			"error": err.Error(),
		})
		return nil, fmt.Errorf("sms: send: %w", channels.ClassifyNetError(err))
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))

	if resp.StatusCode >= 400 {
		var apiErr struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(respBody, &apiErr)
		detail := strings.TrimSpace(apiErr.Message)
		if detail == "" {
			detail = http.StatusText(resp.StatusCode)
			if detail == "" {
				detail = "unknown error"
			}
		}
		logger.ErrorCF(channelName, "Twilio API error", map[string]any{
			"to":      redactPhone(to),
			"status":  resp.StatusCode,
			"code":    apiErr.Code,
			"message": detail,
		})
		sendErr := fmt.Errorf("status %d: %s", resp.StatusCode, detail)
		if resp.StatusCode == http.StatusTooManyRequests {
			if retryAfter, ok := parseRetryAfter(resp.Header.Get("Retry-After")); ok {
				return nil, fmt.Errorf("sms: %w", &channels.RateLimitError{
					RetryAfter: retryAfter,
					Err:        sendErr,
				})
			}
		}
		return nil, fmt.Errorf("sms: %w", channels.ClassifySendError(resp.StatusCode, sendErr))
	}

	var okResp struct {
		SID string `json:"sid"`
	}
	_ = json.Unmarshal(respBody, &okResp)
	logger.DebugCF(channelName, "Message sent", map[string]any{
		"to":  redactPhone(to),
		"sid": okResp.SID,
	})
	if okResp.SID == "" {
		return nil, nil
	}
	return []string{okResp.SID}, nil
}

// ServeHTTP handles Twilio webhook callbacks on the shared Gateway server.
func (c *SMSChannel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if r.ContentLength > maxWebhookBodySize {
		writeTwiML(w, http.StatusRequestEntityTooLarge)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxWebhookBodySize)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeTwiML(w, http.StatusRequestEntityTooLarge)
		} else {
			writeTwiML(w, http.StatusBadRequest)
		}
		return
	}

	params, err := url.ParseQuery(string(raw))
	if err != nil {
		writeTwiML(w, http.StatusBadRequest)
		return
	}

	// Twilio may sign with or without the scheme's default port; both are tried.
	if c.config.WebhookURL != "" && !c.validSignature(r, params) {
		logger.WarnC(channelName, "Rejected webhook request with missing or invalid Twilio signature")
		writeTwiML(w, http.StatusForbidden)
		return
	}

	from := strings.TrimSpace(params.Get("From"))
	body := strings.TrimSpace(params.Get("Body"))
	if from == "" || body == "" {
		writeTwiML(w, http.StatusOK)
		return
	}
	if from == c.config.PhoneNumber {
		logger.DebugCF(channelName, "Ignoring echo from own number", map[string]any{
			"from": redactPhone(from),
		})
		writeTwiML(w, http.StatusOK)
		return
	}

	messageID := strings.TrimSpace(params.Get("MessageSid"))
	if messageID == "" {
		messageID = strings.TrimSpace(params.Get("SmsSid"))
	}
	now := time.Now().UnixNano()
	if messageID != "" && c.dedup.seen(messageID, now) {
		logger.DebugCF(channelName, "Ignoring duplicate MessageSid", map[string]any{
			"message_id": messageID,
		})
		writeTwiML(w, http.StatusOK)
		return
	}

	sender := bus.SenderInfo{
		Platform:    channelName,
		PlatformID:  from,
		CanonicalID: identity.BuildCanonicalID(channelName, from),
		Username:    from,
		DisplayName: from,
	}
	inboundCtx := bus.InboundContext{
		Channel:   c.Name(),
		ChatID:    from,
		ChatType:  "direct",
		SenderID:  from,
		MessageID: messageID,
		Raw:       map[string]string{"platform": channelName},
	}

	logger.InfoCF(channelName, "Received inbound SMS", map[string]any{
		"from":       redactPhone(from),
		"message_id": messageID,
		"chars":      len([]rune(body)),
	})

	if err := c.HandleInboundContext(r.Context(), from, body, nil, inboundCtx, sender); err != nil {
		// Let Twilio retry if the inbound publish did not complete.
		if messageID != "" {
			c.dedup.forget(messageID)
		}
		logger.ErrorCF(channelName, "Failed to publish inbound message", map[string]any{
			"error": err.Error(),
		})
		writeTwiML(w, http.StatusInternalServerError)
		return
	}

	writeTwiML(w, http.StatusOK)
}

// validSignature checks X-Twilio-Signature (HMAC-SHA1, base64) against the
// configured public webhook URL and the POST parameters.
func (c *SMSChannel) validSignature(r *http.Request, params url.Values) bool {
	signature := r.Header.Get(twilioSignatureHeader)
	if signature == "" {
		return false
	}
	if c.signatureMatches(c.config.WebhookURL, params, signature) {
		return true
	}
	variant := portVariantURL(c.config.WebhookURL)
	return variant != "" && c.signatureMatches(variant, params, signature)
}

func (c *SMSChannel) signatureMatches(webhookURL string, params url.Values, signature string) bool {
	token := c.config.AuthToken.String()
	if token == "" { // an empty HMAC key is public: fail closed
		return false
	}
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

	expected := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(signature), []byte(expected)) == 1
}

func portVariantURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	var defaultPort string
	switch u.Scheme {
	case "https":
		defaultPort = "443"
	case "http":
		defaultPort = "80"
	default:
		return ""
	}
	switch {
	case u.Port() == defaultPort:
		u.Host = strings.TrimSuffix(u.Host, ":"+defaultPort)
	case u.Port() == "":
		u.Host += ":" + defaultPort
	default:
		return ""
	}
	return u.String()
}

func writeTwiML(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, emptyTwiml)
}

func parseRetryAfter(raw string) (time.Duration, bool) {
	seconds, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || seconds <= 0 || seconds > 3600 {
		return 0, false
	}
	return time.Duration(seconds) * time.Second, true
}

func redactPhone(number string) string {
	if len(number) <= 4 {
		return "****"
	}
	return "****" + number[len(number)-4:]
}

// smsDedup remembers recent Twilio MessageSids with a fixed-size ring and no
// background cleanup, so memory is bounded on low-RAM devices.
type smsDedup struct {
	mu    sync.Mutex
	ttl   int64
	ring  []smsDedupEntry
	pos   int
	bySID map[string]int64
}

type smsDedupEntry struct {
	sid     string
	expires int64
}

func newSMSDedup(capacity int, ttl time.Duration) *smsDedup {
	if capacity <= 0 {
		capacity = 1
	}
	return &smsDedup{
		ttl:   int64(ttl),
		ring:  make([]smsDedupEntry, capacity),
		bySID: make(map[string]int64, capacity),
	}
}

// seen reports whether sid is a fresh duplicate and records it otherwise.
func (d *smsDedup) seen(sid string, now int64) bool {
	if sid == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	if expires, ok := d.bySID[sid]; ok {
		if now < expires {
			return true
		}
		delete(d.bySID, sid)
	}

	if old := d.ring[d.pos]; old.sid != "" && d.bySID[old.sid] == old.expires {
		delete(d.bySID, old.sid)
	}
	expires := now + d.ttl
	d.ring[d.pos] = smsDedupEntry{sid: sid, expires: expires}
	d.pos = (d.pos + 1) % len(d.ring)
	d.bySID[sid] = expires
	return false
}

// forget allows a Twilio retry after a failed inbound publish.
func (d *smsDedup) forget(sid string) {
	if sid == "" {
		return
	}
	d.mu.Lock()
	delete(d.bySID, sid)
	d.mu.Unlock()
}

var (
	smsBoldRe       = regexp.MustCompile(`(?s)\*\*(.+?)\*\*`)
	smsItalicStarRe = regexp.MustCompile(`(?s)\*(.+?)\*`)
	smsBoldUnderRe  = regexp.MustCompile(`(?s)__(.+?)__`)
	smsItalicRe     = regexp.MustCompile(`(?s)_(.+?)_`)
	smsCodeFenceRe  = regexp.MustCompile("```[a-zA-Z]*\\n?")
	smsInlineCodeRe = regexp.MustCompile("`([^`]+)`")
	smsHeadingRe    = regexp.MustCompile(`(?m)^#{1,6}\s+`)
	smsLinkRe       = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	smsBlankLinesRe = regexp.MustCompile(`\n{3,}`)
)

// stripMarkdown removes formatting tokens because SMS renders Markdown
// literally.
func stripMarkdown(text string) string {
	text = smsBoldRe.ReplaceAllString(text, "$1")
	text = smsItalicStarRe.ReplaceAllString(text, "$1")
	text = smsBoldUnderRe.ReplaceAllString(text, "$1")
	text = smsItalicRe.ReplaceAllString(text, "$1")
	text = smsCodeFenceRe.ReplaceAllString(text, "")
	text = smsInlineCodeRe.ReplaceAllString(text, "$1")
	text = smsHeadingRe.ReplaceAllString(text, "")
	text = smsLinkRe.ReplaceAllString(text, "$1")
	text = smsBlankLinesRe.ReplaceAllString(text, "\n\n")
	return strings.TrimSpace(text)
}
