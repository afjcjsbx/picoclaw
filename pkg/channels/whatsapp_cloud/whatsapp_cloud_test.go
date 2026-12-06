package whatsappcloud

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/media"
)

const testAppSecret = "0123456789abcdef0123456789abcdef"

func newTestChannel(t *testing.T, allowFrom ...string) (*WhatsAppCloudChannel, *bus.MessageBus) {
	t.Helper()

	messageBus := bus.NewMessageBus()
	cfg := &config.WhatsAppCloudSettings{
		PhoneNumberID: "123456789012345",
		AccessToken:   *config.NewSecureString("EAAtest-token"),
		AppSecret:     *config.NewSecureString(testAppSecret),
		VerifyToken:   *config.NewSecureString("verify-me"),
	}
	bc := &config.Channel{
		Type:      config.ChannelWhatsAppCloud,
		AllowFrom: allowFrom,
	}
	ch, err := NewWhatsAppCloudChannel(bc, cfg, messageBus)
	require.NoError(t, err)
	return ch, messageBus
}

func signBody(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func inboundTextPayload(waID, messageID, text string) webhookPayload {
	return webhookPayload{
		Object: "whatsapp_business_account",
		Entry: []webhookEntry{{
			Changes: []webhookChange{{
				Field: "messages",
				Value: webhookValue{
					Metadata: webhookMetadata{
						PhoneNumberID:      "123456789012345",
						DisplayPhoneNumber: "15550000000",
					},
					Contacts: []webhookContact{{
						WaID:    waID,
						Profile: webhookProfile{Name: "Ada"},
					}},
					Messages: []webhookMessage{{
						From: waID,
						ID:   messageID,
						Type: "text",
						Text: &webhookText{Body: text},
					}},
				},
			}},
		}},
	}
}

func TestNewWhatsAppCloudChannelRequiresCredentials(t *testing.T) {
	t.Parallel()

	messageBus := bus.NewMessageBus()
	base := &config.Channel{Type: config.ChannelWhatsAppCloud}
	cases := []struct {
		name string
		cfg  config.WhatsAppCloudSettings
	}{
		{name: "phone number id", cfg: config.WhatsAppCloudSettings{}},
		{
			name: "access token",
			cfg: config.WhatsAppCloudSettings{
				PhoneNumberID: "1",
			},
		},
		{
			name: "app secret",
			cfg: config.WhatsAppCloudSettings{
				PhoneNumberID: "1",
				AccessToken:   *config.NewSecureString("token"),
			},
		},
		{
			name: "verify token",
			cfg: config.WhatsAppCloudSettings{
				PhoneNumberID: "1",
				AccessToken:   *config.NewSecureString("token"),
				AppSecret:     *config.NewSecureString("secret"),
			},
		},
		{
			name: "api version",
			cfg: config.WhatsAppCloudSettings{
				PhoneNumberID: "1",
				AccessToken:   *config.NewSecureString("token"),
				AppSecret:     *config.NewSecureString("secret"),
				VerifyToken:   *config.NewSecureString("verify"),
				APIVersion:    "latest",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := NewWhatsAppCloudChannel(base, &tc.cfg, messageBus)
			require.Error(t, err)
		})
	}
}

func TestWebhookVerification(t *testing.T) {
	t.Parallel()

	ch, _ := newTestChannel(t)

	req := httptest.NewRequest(
		http.MethodGet,
		"/webhook/whatsapp_cloud?hub.mode=subscribe&hub.verify_token=verify-me&hub.challenge=challenge-1",
		nil,
	)
	rec := httptest.NewRecorder()
	ch.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "challenge-1", rec.Body.String())
}

func TestWebhookVerificationRejectsWrongToken(t *testing.T) {
	t.Parallel()

	ch, _ := newTestChannel(t)

	req := httptest.NewRequest(
		http.MethodGet,
		"/webhook/whatsapp_cloud?hub.mode=subscribe&hub.verify_token=wrong&hub.challenge=challenge-1",
		nil,
	)
	rec := httptest.NewRecorder()
	ch.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusForbidden, rec.Code)
}

func TestWebhookRejectsBadSignature(t *testing.T) {
	t.Parallel()

	ch, _ := newTestChannel(t)
	body, err := json.Marshal(inboundTextPayload("15550001111", "wamid.1", "hello"))
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/webhook/whatsapp_cloud", bytes.NewReader(body))
	req.Header.Set(signatureHeader, "sha256=deadbeef")
	rec := httptest.NewRecorder()
	ch.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusForbidden, rec.Code)
}

func TestWebhookPublishesAllowedTextMessage(t *testing.T) {
	t.Parallel()

	ch, messageBus := newTestChannel(t, "15550001111")
	body, err := json.Marshal(inboundTextPayload("15550001111", "wamid.1", "hello"))
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/webhook/whatsapp_cloud", bytes.NewReader(body))
	req.Header.Set(signatureHeader, signBody(testAppSecret, body))
	rec := httptest.NewRecorder()
	ch.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	select {
	case inbound := <-messageBus.InboundChan():
		assert.Equal(t, "whatsapp_cloud", inbound.Channel)
		assert.Equal(t, "15550001111", inbound.ChatID)
		assert.Equal(t, "15550001111", inbound.SenderID)
		assert.Equal(t, "wamid.1", inbound.MessageID)
		assert.Equal(t, "hello", inbound.Content)
		assert.Equal(t, "direct", inbound.Context.ChatType)
		assert.Equal(t, "whatsapp:15550001111", inbound.Sender.CanonicalID)
	case <-time.After(2 * time.Second):
		t.Fatal("expected inbound message")
	}
}

func TestWebhookEnforcesAllowFrom(t *testing.T) {
	t.Parallel()

	ch, messageBus := newTestChannel(t, "15550002222")
	body, err := json.Marshal(inboundTextPayload("15550001111", "wamid.1", "hello"))
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/webhook/whatsapp_cloud", bytes.NewReader(body))
	req.Header.Set(signatureHeader, signBody(testAppSecret, body))
	rec := httptest.NewRecorder()
	ch.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	select {
	case inbound := <-messageBus.InboundChan():
		t.Fatalf("expected no inbound message, got %+v", inbound)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestWebhookIgnoresDuplicateMessageIDs(t *testing.T) {
	t.Parallel()

	ch, messageBus := newTestChannel(t)
	payload := inboundTextPayload("15550001111", "wamid.same", "hello")
	ch.processPayload(payload)
	ch.processPayload(payload)

	select {
	case <-messageBus.InboundChan():
	case <-time.After(2 * time.Second):
		t.Fatal("expected first inbound message")
	}

	select {
	case inbound := <-messageBus.InboundChan():
		t.Fatalf("expected duplicate to be dropped, got %+v", inbound)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestProcessPayloadDownloadsInboundMedia(t *testing.T) {
	t.Parallel()

	mediaBytes := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F'}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v20.0/media-1":
			_ = json.NewEncoder(w).Encode(mediaMetadata{
				URL:      serverURL(r) + "/download",
				MimeType: "image/jpeg",
				FileSize: int64(len(mediaBytes)),
			})
		case "/download":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(mediaBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	ch, messageBus := newTestChannel(t)
	ch.apiBase = server.URL
	ch.client = server.Client()
	ch.allowPrivateMedia = true
	ch.SetMediaStore(media.NewFileMediaStore())

	payload := webhookPayload{
		Object: "whatsapp_business_account",
		Entry: []webhookEntry{{
			Changes: []webhookChange{{
				Field: "messages",
				Value: webhookValue{
					Metadata: webhookMetadata{PhoneNumberID: "123456789012345"},
					Messages: []webhookMessage{{
						From: "15550001111",
						ID:   "wamid.media",
						Type: "image",
						Image: &webhookMedia{
							ID:       "media-1",
							MimeType: "image/jpeg",
							Caption:  "look",
						},
					}},
				},
			}},
		}},
	}
	ch.processPayload(payload)

	select {
	case inbound := <-messageBus.InboundChan():
		assert.Equal(t, "look", inbound.Content)
		require.Len(t, inbound.Media, 1)
		assert.NotEmpty(t, inbound.Media[0])
	case <-time.After(2 * time.Second):
		t.Fatal("expected inbound media message")
	}
}

func TestProcessPayloadRejectsPrivateMediaHost(t *testing.T) {
	t.Parallel()

	mediaBytes := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F'}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v20.0/media-1":
			_ = json.NewEncoder(w).Encode(mediaMetadata{
				URL:      serverURL(r) + "/download",
				MimeType: "image/jpeg",
				FileSize: int64(len(mediaBytes)),
			})
		case "/download":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(mediaBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	ch, messageBus := newTestChannel(t)
	ch.apiBase = server.URL
	ch.client = server.Client()
	ch.SetMediaStore(media.NewFileMediaStore())

	payload := webhookPayload{
		Object: "whatsapp_business_account",
		Entry: []webhookEntry{{
			Changes: []webhookChange{{
				Field: "messages",
				Value: webhookValue{
					Metadata: webhookMetadata{PhoneNumberID: "123456789012345"},
					Messages: []webhookMessage{{
						From: "15550001111",
						ID:   "wamid.media",
						Type: "image",
						Image: &webhookMedia{
							ID:       "media-1",
							MimeType: "image/jpeg",
							Caption:  "look",
						},
					}},
				},
			}},
		}},
	}
	ch.processPayload(payload)

	select {
	case inbound := <-messageBus.InboundChan():
		assert.Equal(t, "look", inbound.Content)
		assert.Empty(t, inbound.Media, "private media host must be rejected")
	case <-time.After(2 * time.Second):
		t.Fatal("expected inbound message")
	}
}

func serverURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func TestFormatLocationAndContacts(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "[location: Office (1.5,2.25)]", formatLocation(&webhookLocation{
		Latitude:  1.5,
		Longitude: 2.25,
		Name:      "Office",
	}))
	assert.Equal(t, "[location: 1.5,2.25]", formatLocation(&webhookLocation{
		Latitude:  1.5,
		Longitude: 2.25,
	}))

	contact := webhookSharedContact{}
	contact.Name.FormattedName = "Ada Lovelace"
	assert.Equal(t, "[contact: Ada Lovelace]", formatContacts([]webhookSharedContact{contact}))
	assert.Equal(t, "[contact]", formatContacts(nil))
}
