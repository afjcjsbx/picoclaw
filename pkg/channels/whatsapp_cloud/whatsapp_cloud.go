// Package whatsappcloud implements the official WhatsApp Business Cloud API
// channel. Inbound messages arrive over an HTTPS webhook; outbound messages go
// to the Meta Graph API. It has no third-party dependencies and keeps no
// background loops or persistent state.
package whatsappcloud

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/channels"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/identity"
	"github.com/sipeed/picoclaw/pkg/logger"
	"github.com/sipeed/picoclaw/pkg/utils"
)

const (
	channelName        = "whatsapp_cloud"
	defaultWebhookPath = "/webhook/whatsapp_cloud"
	defaultAPIVersion  = "v20.0"
	defaultAPIBase     = "https://graph.facebook.com"

	maxWebhookBodySize  = 1 << 20
	maxGraphResponse    = 64 << 10
	recentMessageMax    = 256
	whatsAppTextMaxRune = 4096

	signatureHeader = "X-Hub-Signature-256"
)

// WhatsAppCloudChannel receives Cloud API webhooks and sends messages through
// the Meta Graph API.
type WhatsAppCloudChannel struct {
	*channels.BaseChannel
	config        *config.WhatsAppCloudSettings
	apiBase       string
	apiVersion    string
	phoneNumberID string
	client        *http.Client
	mediaClient   *http.Client
	seen          *messageDeduper

	ctx    context.Context
	cancel context.CancelFunc

	// allowPrivateMedia is only set by tests that use a local httptest server.
	allowPrivateMedia bool
}

// NewWhatsAppCloudChannel validates the Cloud API credentials and builds a
// channel. Start only marks it running: the shared gateway HTTP server mounts
// the webhook, so there is no connection to establish.
func NewWhatsAppCloudChannel(
	bc *config.Channel,
	cfg *config.WhatsAppCloudSettings,
	messageBus *bus.MessageBus,
) (*WhatsAppCloudChannel, error) {
	if cfg == nil {
		return nil, fmt.Errorf("whatsapp cloud settings are required")
	}
	phoneNumberID, err := normalizePhoneNumberID(cfg.PhoneNumberID)
	if err != nil {
		return nil, err
	}
	if cfg.AccessToken.String() == "" {
		return nil, fmt.Errorf("whatsapp cloud access_token is required")
	}
	if cfg.AppSecret.String() == "" {
		return nil, fmt.Errorf("whatsapp cloud app_secret is required")
	}
	if cfg.VerifyToken.String() == "" {
		return nil, fmt.Errorf("whatsapp cloud verify_token is required")
	}

	apiVersion, err := normalizeAPIVersion(cfg.APIVersion)
	if err != nil {
		return nil, err
	}

	base := channels.NewBaseChannel(
		channelName,
		cfg,
		messageBus,
		bc.AllowFrom,
		channels.WithMaxMessageLength(whatsAppTextMaxRune),
		channels.WithReasoningChannelID(bc.ReasoningChannelID),
	)

	ch := &WhatsAppCloudChannel{
		BaseChannel:   base,
		config:        cfg,
		apiBase:       defaultAPIBase,
		apiVersion:    apiVersion,
		phoneNumberID: phoneNumberID,
		client:        &http.Client{Timeout: 60 * time.Second},
		seen:          newMessageDeduper(recentMessageMax),
	}

	// Inbound media downloads follow arbitrary Graph media URLs, so they use a
	// hardened client that blocks private hosts at dial time and on redirects.
	// allowPrivateMedia is only set by tests using a local httptest server.
	mediaClient, err := utils.CreateSafeHTTPClient(utils.SafeHTTPClientOptions{
		Timeout:           60 * time.Second,
		AllowPrivateHosts: func() bool { return ch.allowPrivateMedia },
	})
	if err != nil {
		return nil, fmt.Errorf("create WhatsApp Cloud media client: %w", err)
	}
	ch.mediaClient = mediaClient

	return ch, nil
}

func (c *WhatsAppCloudChannel) Start(ctx context.Context) error {
	c.ctx, c.cancel = context.WithCancel(ctx)
	c.seen.Reset()
	c.SetRunning(true)
	logger.InfoCF(channelName, "WhatsApp Cloud channel started", map[string]any{
		"webhook_path": c.WebhookPath(),
		"api_version":  c.apiVersion,
	})
	return nil
}

func (c *WhatsAppCloudChannel) Stop(_ context.Context) error {
	if c.cancel != nil {
		c.cancel()
	}
	c.SetRunning(false)
	logger.InfoC(channelName, "WhatsApp Cloud channel stopped")
	return nil
}

// WebhookPath implements channels.WebhookHandler.
func (c *WhatsAppCloudChannel) WebhookPath() string {
	return normalizeWebhookPath(c.config.WebhookPath)
}

// ServeHTTP implements http.Handler for the shared gateway server.
func (c *WhatsAppCloudChannel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		c.handleVerification(w, r)
	case http.MethodPost:
		c.handleDelivery(w, r)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (c *WhatsAppCloudChannel) handleVerification(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if query.Get("hub.mode") != "subscribe" ||
		!equalSecret(query.Get("hub.verify_token"), c.config.VerifyToken.String()) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, query.Get("hub.challenge"))
}

func (c *WhatsAppCloudChannel) handleDelivery(w http.ResponseWriter, r *http.Request) {
	secret := c.config.AppSecret.String()
	if secret == "" {
		http.Error(w, "Webhook app_secret is not configured", http.StatusServiceUnavailable)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxWebhookBodySize)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "Request entity too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	if !validSignature(secret, r.Header.Get(signatureHeader), body) {
		logger.WarnC(channelName, "Rejected webhook with invalid signature")
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	var payload webhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	// Meta expects a fast 2xx; media downloads and agent dispatch happen
	// asynchronously in one goroutine per delivery.
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "EVENT_RECEIVED")

	if payload.Object != "whatsapp_business_account" {
		return
	}
	go c.processPayload(payload)
}

func (c *WhatsAppCloudChannel) processPayload(payload webhookPayload) {
	runCtx := c.runContext()
	for _, entry := range payload.Entry {
		for _, change := range entry.Changes {
			if change.Field != "messages" {
				continue
			}
			value := change.Value
			if value.MessagingProduct != "" && value.MessagingProduct != "whatsapp" {
				continue
			}
			if value.Metadata.PhoneNumberID != "" &&
				value.Metadata.PhoneNumberID != c.phoneNumberID {
				logger.WarnCF(channelName, "Ignoring webhook for another phone number", map[string]any{
					"phone_number_id": value.Metadata.PhoneNumberID,
				})
				continue
			}

			names := make(map[string]string, len(value.Contacts))
			for _, contact := range value.Contacts {
				if contact.WaID != "" && contact.Profile.Name != "" {
					names[contact.WaID] = contact.Profile.Name
				}
			}
			for i := range value.Messages {
				c.processMessage(runCtx, &value.Messages[i], names[value.Messages[i].From], value.Metadata)
			}
		}
	}
}

func (c *WhatsAppCloudChannel) processMessage(
	ctx context.Context,
	msg *webhookMessage,
	displayName string,
	metadata webhookMetadata,
) {
	if msg.From == "" || msg.ID == "" {
		return
	}
	if !c.seen.Mark(msg.ID) {
		return
	}

	content, mediaRefs := c.inboundContent(ctx, msg)
	content = utils.SanitizeMessageContent(content)
	if strings.TrimSpace(content) == "" && len(mediaRefs) == 0 {
		return
	}

	sender := bus.SenderInfo{
		Platform:    "whatsapp",
		PlatformID:  msg.From,
		CanonicalID: identity.BuildCanonicalID("whatsapp", msg.From),
		DisplayName: displayName,
	}
	if !c.IsAllowedSender(sender) {
		logger.DebugCF(channelName, "Ignoring message from sender outside allow_from", map[string]any{
			"sender": msg.From,
		})
		return
	}

	raw := map[string]string{
		"message_type":         msg.Type,
		"phone_number_id":      metadata.PhoneNumberID,
		"display_phone_number": metadata.DisplayPhoneNumber,
	}
	if displayName != "" {
		raw["user_name"] = displayName
	}
	if msg.Context != nil && msg.Context.ID != "" {
		raw["reply_to_message_id"] = msg.Context.ID
	}
	if msg.Type == "document" && msg.Document != nil && msg.Document.Filename != "" {
		raw["filename"] = msg.Document.Filename
	}

	inboundCtx := bus.InboundContext{
		Channel:   c.Name(),
		ChatID:    msg.From,
		ChatType:  "direct",
		SenderID:  msg.From,
		MessageID: msg.ID,
		Raw:       raw,
	}
	if msg.Context != nil {
		inboundCtx.ReplyToMessageID = msg.Context.ID
		inboundCtx.ReplyToSenderID = msg.Context.From
	}

	logger.DebugCF(channelName, "WhatsApp Cloud message received", map[string]any{
		"sender":  msg.From,
		"type":    msg.Type,
		"preview": utils.Truncate(content, 50),
	})

	_ = c.HandleInboundContext(ctx, msg.From, content, mediaRefs, inboundCtx, sender)
}

func (c *WhatsAppCloudChannel) inboundContent(ctx context.Context, msg *webhookMessage) (string, []string) {
	switch msg.Type {
	case "text":
		if msg.Text != nil {
			return msg.Text.Body, nil
		}
	case "image":
		return c.inboundMedia(ctx, msg, msg.Image, "[image]")
	case "audio":
		label := "[audio]"
		if msg.Audio != nil && msg.Audio.Voice {
			label = "[voice]"
		}
		return c.inboundMedia(ctx, msg, msg.Audio, label)
	case "video":
		return c.inboundMedia(ctx, msg, msg.Video, "[video]")
	case "document":
		label := "[file]"
		if msg.Document != nil && msg.Document.Filename != "" {
			label = "[file: " + msg.Document.Filename + "]"
		}
		return c.inboundMedia(ctx, msg, msg.Document, label)
	case "sticker":
		return c.inboundMedia(ctx, msg, msg.Sticker, "[sticker]")
	case "location":
		if msg.Location != nil {
			return formatLocation(msg.Location), nil
		}
	case "contacts":
		return formatContacts(msg.Contacts), nil
	case "button":
		if msg.Button != nil {
			return msg.Button.Text, nil
		}
	case "interactive":
		if msg.Interactive != nil {
			return msg.Interactive.replyText(), nil
		}
	case "reaction":
		return "", nil
	}

	logger.DebugCF(channelName, "Ignoring unsupported WhatsApp Cloud message type", map[string]any{
		"type": msg.Type,
	})
	return "", nil
}

func (c *WhatsAppCloudChannel) inboundMedia(
	ctx context.Context,
	msg *webhookMessage,
	media *webhookMedia,
	label string,
) (string, []string) {
	if media == nil {
		return label, nil
	}

	content := strings.TrimSpace(media.Caption)
	if content == "" {
		content = label
	}
	if media.ID == "" {
		return content, nil
	}

	filename := media.Filename
	if filename == "" {
		filename = defaultMediaFilename(media.MimeType, label)
	}
	ref := c.downloadInboundMedia(ctx, msg.From, msg.ID, media.ID, filename, media.MimeType)
	if ref == "" {
		return content, nil
	}
	return content, []string{ref}
}

func (c *WhatsAppCloudChannel) runContext() context.Context {
	if c.ctx != nil {
		return c.ctx
	}
	return context.Background()
}

func equalSecret(got, want string) bool {
	return hmac.Equal([]byte(got), []byte(want))
}

func validSignature(secret, header string, body []byte) bool {
	const prefix = "sha256="
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	provided, err := hex.DecodeString(strings.TrimPrefix(header, prefix))
	if err != nil || len(provided) != sha256.Size {
		return false
	}

	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return hmac.Equal(provided, mac.Sum(nil))
}

func normalizeWebhookPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return defaultWebhookPath
	}
	if !strings.HasPrefix(path, "/") {
		return "/" + path
	}
	return path
}

func normalizePhoneNumberID(phoneNumberID string) (string, error) {
	phoneNumberID = strings.TrimSpace(phoneNumberID)
	if phoneNumberID == "" {
		return "", fmt.Errorf("whatsapp cloud phone_number_id is required")
	}
	for _, r := range phoneNumberID {
		if !unicode.IsDigit(r) {
			return "", fmt.Errorf("whatsapp cloud phone_number_id must be numeric")
		}
	}
	return phoneNumberID, nil
}

func normalizeAPIVersion(version string) (string, error) {
	version = strings.TrimSpace(version)
	if version == "" {
		return defaultAPIVersion, nil
	}
	if len(version) < 2 || version[0] != 'v' {
		return "", fmt.Errorf("whatsapp cloud api_version must look like v20.0")
	}
	hasDigit := false
	for _, r := range version[1:] {
		switch {
		case unicode.IsDigit(r):
			hasDigit = true
		case r == '.':
			continue
		default:
			return "", fmt.Errorf("whatsapp cloud api_version must look like v20.0")
		}
	}
	if !hasDigit {
		return "", fmt.Errorf("whatsapp cloud api_version must look like v20.0")
	}
	return version, nil
}

func formatLocation(location *webhookLocation) string {
	label := strings.TrimSpace(location.Name)
	if label == "" {
		label = strings.TrimSpace(location.Address)
	}
	coords := strings.TrimSpace(
		strconv.FormatFloat(location.Latitude, 'f', -1, 64) + "," +
			strconv.FormatFloat(location.Longitude, 'f', -1, 64),
	)
	if label == "" {
		return "[location: " + coords + "]"
	}
	return "[location: " + label + " (" + coords + ")]"
}

func formatContacts(contacts []webhookSharedContact) string {
	names := make([]string, 0, len(contacts))
	for _, contact := range contacts {
		name := strings.TrimSpace(contact.Name.FormattedName)
		if name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return "[contact]"
	}
	return "[contact: " + strings.Join(names, ", ") + "]"
}

// ─── Webhook payload types ───

type webhookPayload struct {
	Object string         `json:"object"`
	Entry  []webhookEntry `json:"entry"`
}

type webhookEntry struct {
	ID      string          `json:"id"`
	Changes []webhookChange `json:"changes"`
}

type webhookChange struct {
	Field string       `json:"field"`
	Value webhookValue `json:"value"`
}

type webhookValue struct {
	MessagingProduct string            `json:"messaging_product"`
	Metadata         webhookMetadata   `json:"metadata"`
	Contacts         []webhookContact  `json:"contacts"`
	Messages         []webhookMessage  `json:"messages"`
	Statuses         []json.RawMessage `json:"statuses"`
}

type webhookMetadata struct {
	DisplayPhoneNumber string `json:"display_phone_number"`
	PhoneNumberID      string `json:"phone_number_id"`
}

type webhookContact struct {
	Profile webhookProfile `json:"profile"`
	WaID    string         `json:"wa_id"`
}

type webhookProfile struct {
	Name string `json:"name"`
}

type webhookMessage struct {
	From        string                 `json:"from"`
	ID          string                 `json:"id"`
	Timestamp   string                 `json:"timestamp"`
	Type        string                 `json:"type"`
	Text        *webhookText           `json:"text"`
	Image       *webhookMedia          `json:"image"`
	Audio       *webhookMedia          `json:"audio"`
	Video       *webhookMedia          `json:"video"`
	Document    *webhookMedia          `json:"document"`
	Sticker     *webhookMedia          `json:"sticker"`
	Location    *webhookLocation       `json:"location"`
	Contacts    []webhookSharedContact `json:"contacts"`
	Button      *webhookButton         `json:"button"`
	Interactive *webhookInteractive    `json:"interactive"`
	Reaction    *webhookReaction       `json:"reaction"`
	Context     *webhookContext        `json:"context"`
}

type webhookText struct {
	Body string `json:"body"`
}

type webhookMedia struct {
	ID       string `json:"id"`
	MimeType string `json:"mime_type"`
	Caption  string `json:"caption"`
	Filename string `json:"filename"`
	Voice    bool   `json:"voice"`
	Animated bool   `json:"animated"`
}

type webhookLocation struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Name      string  `json:"name"`
	Address   string  `json:"address"`
}

type webhookSharedContact struct {
	Name struct {
		FormattedName string `json:"formatted_name"`
	} `json:"name"`
}

type webhookButton struct {
	Text    string `json:"text"`
	Payload string `json:"payload"`
}

type webhookInteractive struct {
	Type        string `json:"type"`
	ButtonReply *struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"button_reply"`
	ListReply *struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"list_reply"`
}

func (i *webhookInteractive) replyText() string {
	if i.ButtonReply != nil {
		return i.ButtonReply.Title
	}
	if i.ListReply != nil {
		return i.ListReply.Title
	}
	return ""
}

type webhookReaction struct {
	Emoji     string `json:"emoji"`
	MessageID string `json:"message_id"`
}

type webhookContext struct {
	From string `json:"from"`
	ID   string `json:"id"`
}

// ─── Small helpers ───

type messageDeduper struct {
	mu   sync.Mutex
	seen map[string]struct{}
	ring []string
	idx  int
}

func newMessageDeduper(capacity int) *messageDeduper {
	if capacity <= 0 {
		capacity = recentMessageMax
	}
	return &messageDeduper{
		seen: make(map[string]struct{}, capacity),
		ring: make([]string, capacity),
	}
}

// Mark records id and reports whether it is new.
func (d *messageDeduper) Mark(id string) bool {
	if id == "" {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.seen[id]; ok {
		return false
	}
	if old := d.ring[d.idx]; old != "" {
		delete(d.seen, old)
	}
	d.ring[d.idx] = id
	d.idx = (d.idx + 1) % len(d.ring)
	d.seen[id] = struct{}{}
	return true
}

func (d *messageDeduper) Reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	clear(d.seen)
	clear(d.ring)
	d.idx = 0
}
