package whatsappcloud

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/channels"
	"github.com/sipeed/picoclaw/pkg/media"
)

type capturedRequest struct {
	path   string
	auth   string
	body   cloudOutbound
	fields map[string]string
	file   []byte
}

func TestSendText(t *testing.T) {
	t.Parallel()

	captured := make(chan capturedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload cloudOutbound
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode outbound payload: %v", err)
			return
		}
		captured <- capturedRequest{
			path: r.URL.Path,
			auth: r.Header.Get("Authorization"),
			body: payload,
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"messages": []map[string]string{{"id": "wamid.sent"}},
		})
	}))
	defer server.Close()

	ch, _ := newTestChannel(t)
	ch.SetRunning(true)
	ch.apiBase = server.URL
	ch.client = server.Client()

	ids, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:           "+1 (555) 000-1111",
		Content:          "hello",
		ReplyToMessageID: "wamid.parent",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"wamid.sent"}, ids)

	req := <-captured
	assert.Equal(t, "/v20.0/123456789012345/messages", req.path)
	assert.Equal(t, "Bearer EAAtest-token", req.auth)
	assert.Equal(t, "whatsapp", req.body.MessagingProduct)
	assert.Equal(t, "15550001111", req.body.To)
	assert.Equal(t, "text", req.body.Type)
	require.NotNil(t, req.body.Text)
	assert.Equal(t, "hello", req.body.Text.Body)
	require.NotNil(t, req.body.Context)
	assert.Equal(t, "wamid.parent", req.body.Context.MessageID)
}

func TestSendTextMapsExpiredWindow(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"message": "Re-engagement message",
				"code":    whatsAppWindowError,
			},
		})
	}))
	defer server.Close()

	ch, _ := newTestChannel(t)
	ch.SetRunning(true)
	ch.apiBase = server.URL
	ch.client = server.Client()

	_, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "15550001111",
		Content: "hello",
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, channels.ErrSendFailed))
	assert.Contains(t, err.Error(), "24-hour")
	assert.Contains(t, err.Error(), "template")
}

func TestSendTextMapsRateLimit(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"message": "Too many messages",
				"code":    whatsAppRateLimitError,
			},
		})
	}))
	defer server.Close()

	ch, _ := newTestChannel(t)
	ch.SetRunning(true)
	ch.apiBase = server.URL
	ch.client = server.Client()

	_, err := ch.Send(context.Background(), bus.OutboundMessage{
		ChatID:  "15550001111",
		Content: "hello",
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, channels.ErrRateLimit))
	wait, ok := channels.RateLimitRetryAfter(err)
	assert.True(t, ok)
	assert.Equal(t, 7*time.Second, wait)
}

func TestSendMediaUploadsThenSends(t *testing.T) {
	t.Parallel()

	captured := make(chan capturedRequest, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/media") {
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("parse multipart upload: %v", err)
				return
			}
			file, _, err := r.FormFile("file")
			if err != nil {
				t.Errorf("read multipart file field: %v", err)
				return
			}
			defer file.Close()
			data, err := io.ReadAll(file)
			if err != nil {
				t.Errorf("read multipart file body: %v", err)
				return
			}
			captured <- capturedRequest{
				path: r.URL.Path,
				auth: r.Header.Get("Authorization"),
				fields: map[string]string{
					"messaging_product": r.FormValue("messaging_product"),
					"type":              r.FormValue("type"),
				},
				file: data,
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "media-1"})
			return
		}

		var payload cloudOutbound
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode outbound media payload: %v", err)
			return
		}
		captured <- capturedRequest{path: r.URL.Path, body: payload}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"messages": []map[string]string{{"id": "wamid.media"}},
		})
	}))
	defer server.Close()

	ch, _ := newTestChannel(t)
	ch.SetRunning(true)
	ch.apiBase = server.URL
	ch.client = server.Client()

	store := media.NewFileMediaStore()
	localPath := filepath.Join(t.TempDir(), "photo.jpg")
	require.NoError(t, os.WriteFile(localPath, []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10}, 0o600))
	ref, err := store.Store(localPath, media.MediaMeta{
		Filename:    "photo.jpg",
		ContentType: "image/jpeg",
		Source:      "test",
	}, "scope")
	require.NoError(t, err)
	ch.SetMediaStore(store)

	ids, err := ch.SendMedia(context.Background(), bus.OutboundMediaMessage{
		ChatID: "15550001111",
		Parts: []bus.MediaPart{{
			Type:     "image",
			Ref:      ref,
			Caption:  "a photo",
			Filename: "photo.jpg",
		}},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"wamid.media"}, ids)

	upload := <-captured
	assert.Equal(t, "/v20.0/123456789012345/media", upload.path)
	assert.Equal(t, "Bearer EAAtest-token", upload.auth)
	assert.Equal(t, "whatsapp", upload.fields["messaging_product"])
	assert.NotEmpty(t, upload.fields["type"])
	assert.Equal(t, []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10}, upload.file)

	sent := <-captured
	assert.Equal(t, "/v20.0/123456789012345/messages", sent.path)
	assert.Equal(t, "image", sent.body.Type)
	require.NotNil(t, sent.body.Image)
	assert.Equal(t, "media-1", sent.body.Image.ID)
	assert.Equal(t, "a photo", sent.body.Image.Caption)
}

func TestSendMediaRejectsOversizedImage(t *testing.T) {
	t.Parallel()

	ch, _ := newTestChannel(t)
	ch.SetRunning(true)

	store := media.NewFileMediaStore()
	localPath := filepath.Join(t.TempDir(), "huge.jpg")
	require.NoError(t, os.WriteFile(localPath, make([]byte, maxImageBytes+1), 0o600))
	ref, err := store.Store(localPath, media.MediaMeta{Filename: "huge.jpg"}, "scope")
	require.NoError(t, err)
	ch.SetMediaStore(store)

	_, err = ch.SendMedia(context.Background(), bus.OutboundMediaMessage{
		ChatID: "15550001111",
		Parts:  []bus.MediaPart{{Type: "image", Ref: ref, Filename: "huge.jpg"}},
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, channels.ErrSendFailed))
	assert.Contains(t, err.Error(), "limit")
}

func TestNormalizeRecipient(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "plain", input: "15550001111", want: "15550001111"},
		{name: "formatted", input: "+1 (555) 000-1111", want: "15550001111"},
		{name: "empty", input: "", wantErr: true},
		{name: "too short", input: "12", wantErr: true},
		{name: "letters", input: "1555abc", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := normalizeRecipient(tc.input)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestNormalizeAPIVersion(t *testing.T) {
	t.Parallel()

	version, err := normalizeAPIVersion("")
	require.NoError(t, err)
	assert.Equal(t, defaultAPIVersion, version)

	version, err = normalizeAPIVersion("v23.0")
	require.NoError(t, err)
	assert.Equal(t, "v23.0", version)

	_, err = normalizeAPIVersion("23.0")
	require.Error(t, err)

	_, err = normalizeAPIVersion("v23.0/../evil")
	require.Error(t, err)
}

func TestOutboundMediaKind(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "image", outboundMediaKind("image"))
	assert.Equal(t, "audio", outboundMediaKind("audio"))
	assert.Equal(t, "video", outboundMediaKind("video"))
	assert.Equal(t, "document", outboundMediaKind("file"))
	assert.Equal(t, "document", outboundMediaKind(""))
}

func TestTruncateRunes(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "abc", truncateRunes("abc", 5))
	assert.Equal(t, "ab", truncateRunes("abc", 2))
	assert.Equal(t, "àè", truncateRunes("àèì", 2))
}
