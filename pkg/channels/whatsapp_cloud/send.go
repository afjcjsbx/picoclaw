package whatsappcloud

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/channels"
)

const (
	whatsAppCaptionMaxRune = 1024
	whatsAppWindowError    = 131047
	whatsAppRateLimitError = 130429
)

// Send sends a text message through the Cloud API.
func (c *WhatsAppCloudChannel) Send(ctx context.Context, msg bus.OutboundMessage) ([]string, error) {
	if !c.IsRunning() {
		return nil, channels.ErrNotRunning
	}
	if strings.TrimSpace(msg.Content) == "" {
		return nil, nil
	}

	to, err := normalizeRecipient(msg.ChatID)
	if err != nil {
		return nil, err
	}

	payload := cloudOutbound{
		MessagingProduct: "whatsapp",
		RecipientType:    "individual",
		To:               to,
		Type:             "text",
		Text: &cloudText{
			PreviewURL: false,
			Body:       msg.Content,
		},
	}
	if msg.ReplyToMessageID != "" {
		payload.Context = &cloudContext{MessageID: msg.ReplyToMessageID}
	}

	messageID, err := c.sendCloudMessage(ctx, payload)
	if err != nil {
		return nil, err
	}
	if messageID == "" {
		return nil, nil
	}
	return []string{messageID}, nil
}

// SendMedia implements channels.MediaSender. Files are streamed to the Graph
// media endpoint, then referenced by media ID in the outbound message.
func (c *WhatsAppCloudChannel) SendMedia(
	ctx context.Context,
	msg bus.OutboundMediaMessage,
) ([]string, error) {
	if !c.IsRunning() {
		return nil, channels.ErrNotRunning
	}

	to, err := normalizeRecipient(msg.ChatID)
	if err != nil {
		return nil, err
	}
	store := c.GetMediaStore()
	if store == nil {
		return nil, fmt.Errorf("no media store available: %w", channels.ErrSendFailed)
	}

	var messageIDs []string
	for i := range msg.Parts {
		part := msg.Parts[i]
		if strings.TrimSpace(part.Ref) == "" {
			caption := strings.TrimSpace(part.Caption)
			if caption == "" {
				continue
			}
			id, sendErr := c.sendText(ctx, to, caption, "")
			if sendErr != nil {
				return messageIDs, sendErr
			}
			messageIDs = appendMessageID(messageIDs, id)
			continue
		}

		localPath, resolveErr := store.Resolve(part.Ref)
		if resolveErr != nil {
			return messageIDs, fmt.Errorf(
				"resolve media %q: %v: %w",
				part.Ref,
				resolveErr,
				channels.ErrSendFailed,
			)
		}

		kind := outboundMediaKind(part.Type)
		mediaID, uploadErr := c.uploadMedia(ctx, localPath, kind, part.Filename, part.ContentType)
		if uploadErr != nil {
			return messageIDs, uploadErr
		}

		payload := cloudOutbound{
			MessagingProduct: "whatsapp",
			RecipientType:    "individual",
			To:               to,
			Type:             kind,
		}
		attachOutboundMedia(&payload, kind, mediaID, part.Caption, part.Filename)

		id, sendErr := c.sendCloudMessage(ctx, payload)
		if sendErr != nil {
			return messageIDs, sendErr
		}
		messageIDs = appendMessageID(messageIDs, id)
	}

	return messageIDs, nil
}

func (c *WhatsAppCloudChannel) sendText(
	ctx context.Context,
	to, content, replyTo string,
) (string, error) {
	payload := cloudOutbound{
		MessagingProduct: "whatsapp",
		RecipientType:    "individual",
		To:               to,
		Type:             "text",
		Text:             &cloudText{Body: content},
		Context:          replyContext(replyTo),
	}
	return c.sendCloudMessage(ctx, payload)
}

func (c *WhatsAppCloudChannel) sendCloudMessage(ctx context.Context, payload cloudOutbound) (string, error) {
	body, err := c.postJSON(ctx, c.endpoint(c.apiVersion, c.phoneNumberID, "messages"), payload)
	if err != nil {
		return "", err
	}

	var response struct {
		Messages []struct {
			ID string `json:"id"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(body, &response)
	if len(response.Messages) == 0 {
		return "", nil
	}
	return response.Messages[0].ID, nil
}

func (c *WhatsAppCloudChannel) postJSON(
	ctx context.Context,
	endpoint string,
	payload any,
) ([]byte, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal WhatsApp Cloud payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("create WhatsApp Cloud request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.config.AccessToken.String())
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: WhatsApp Cloud request: %v", channels.ErrTemporary, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxGraphResponse))
	if err != nil {
		return nil, fmt.Errorf("%w: read WhatsApp Cloud response: %v", channels.ErrTemporary, err)
	}
	if resp.StatusCode/100 == 2 {
		return body, nil
	}
	return nil, classifyGraphError(resp.StatusCode, resp.Header.Get("Retry-After"), body)
}

func (c *WhatsAppCloudChannel) endpoint(parts ...string) string {
	base := strings.TrimRight(c.apiBase, "/")
	for _, part := range parts {
		base += "/" + strings.Trim(part, "/")
	}
	return base
}

func normalizeRecipient(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("WhatsApp Cloud recipient is empty: %w", channels.ErrSendFailed)
	}

	var digits strings.Builder
	for _, r := range value {
		switch {
		case unicode.IsDigit(r):
			digits.WriteRune(r)
		case r == '+', r == '-', r == ' ', r == '(', r == ')', r == '.':
			continue
		default:
			return "", fmt.Errorf("invalid WhatsApp Cloud recipient %q: %w", value, channels.ErrSendFailed)
		}
	}

	normalized := digits.String()
	if len(normalized) < 5 || len(normalized) > 20 {
		return "", fmt.Errorf("invalid WhatsApp Cloud recipient %q: %w", value, channels.ErrSendFailed)
	}
	return normalized, nil
}

func outboundMediaKind(partType string) string {
	switch strings.ToLower(strings.TrimSpace(partType)) {
	case "image", "audio", "video":
		return strings.ToLower(strings.TrimSpace(partType))
	default:
		return "document"
	}
}

func attachOutboundMedia(payload *cloudOutbound, kind, mediaID, caption, filename string) {
	caption = truncateRunes(strings.TrimSpace(caption), whatsAppCaptionMaxRune)
	switch kind {
	case "image":
		payload.Image = &cloudMedia{ID: mediaID, Caption: caption}
	case "audio":
		payload.Audio = &cloudMedia{ID: mediaID}
	case "video":
		payload.Video = &cloudMedia{ID: mediaID, Caption: caption}
	default:
		name := strings.TrimSpace(filename)
		payload.Document = &cloudMedia{ID: mediaID, Caption: caption, Filename: name}
	}
}

func replyContext(messageID string) *cloudContext {
	if messageID == "" {
		return nil
	}
	return &cloudContext{MessageID: messageID}
}

func appendMessageID(ids []string, id string) []string {
	if id == "" {
		return ids
	}
	return append(ids, id)
}

func truncateRunes(value string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(value) <= maxRunes {
		return value
	}
	runes := []rune(value)
	return string(runes[:maxRunes])
}

func classifyGraphError(statusCode int, retryAfter string, body []byte) error {
	var response struct {
		Error struct {
			Message      string `json:"message"`
			Type         string `json:"type"`
			Code         int    `json:"code"`
			ErrorSubcode int    `json:"error_subcode"`
			FBTraceID    string `json:"fbtrace_id"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &response)
	graphErr := response.Error

	detail := strings.TrimSpace(graphErr.Message)
	if detail == "" {
		detail = strings.TrimSpace(string(body))
	}
	if graphErr.Code != 0 {
		detail = fmt.Sprintf("%d: %s", graphErr.Code, detail)
	} else {
		detail = fmt.Sprintf("HTTP %d: %s", statusCode, detail)
	}

	if graphErr.Code == whatsAppWindowError {
		return fmt.Errorf(
			"%w: WhatsApp 24-hour customer service window expired (%s); "+
				"send a pre-approved template to re-engage this contact",
			channels.ErrSendFailed,
			detail,
		)
	}

	if statusCode == http.StatusTooManyRequests ||
		graphErr.Code == whatsAppRateLimitError ||
		graphErr.Code == 131048 ||
		graphErr.Code == 131056 {
		wait := parseRetryAfter(retryAfter)
		if wait > 0 {
			return &channels.RateLimitError{
				RetryAfter: wait,
				Err:        fmt.Errorf("WhatsApp Cloud rate limited: %s", detail),
			}
		}
		return fmt.Errorf("%w: WhatsApp Cloud rate limited: %s", channels.ErrRateLimit, detail)
	}

	if statusCode >= http.StatusInternalServerError {
		return fmt.Errorf("%w: WhatsApp Cloud unavailable: %s", channels.ErrTemporary, detail)
	}
	return fmt.Errorf("%w: WhatsApp Cloud rejected message: %s", channels.ErrSendFailed, detail)
}

func parseRetryAfter(value string) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

// ─── Outbound payload types ───

type cloudOutbound struct {
	MessagingProduct string        `json:"messaging_product"`
	RecipientType    string        `json:"recipient_type,omitempty"`
	To               string        `json:"to"`
	Type             string        `json:"type"`
	Text             *cloudText    `json:"text,omitempty"`
	Image            *cloudMedia   `json:"image,omitempty"`
	Audio            *cloudMedia   `json:"audio,omitempty"`
	Video            *cloudMedia   `json:"video,omitempty"`
	Document         *cloudMedia   `json:"document,omitempty"`
	Context          *cloudContext `json:"context,omitempty"`
}

type cloudText struct {
	PreviewURL bool   `json:"preview_url"`
	Body       string `json:"body"`
}

type cloudMedia struct {
	ID       string `json:"id,omitempty"`
	Caption  string `json:"caption,omitempty"`
	Filename string `json:"filename,omitempty"`
}

type cloudContext struct {
	MessageID string `json:"message_id"`
}
