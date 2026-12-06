package whatsappcloud

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"

	"github.com/sipeed/picoclaw/pkg/channels"
	mediashared "github.com/sipeed/picoclaw/pkg/channels/mediashared"
	"github.com/sipeed/picoclaw/pkg/logger"
	"github.com/sipeed/picoclaw/pkg/media"
	"github.com/sipeed/picoclaw/pkg/utils"
)

const (
	maxImageBytes    = 5 << 20
	maxAudioBytes    = 16 << 20
	maxVideoBytes    = 16 << 20
	maxDocumentBytes = 100 << 20
	maxMediaBytes    = 100 << 20
)

type mediaMetadata struct {
	URL      string `json:"url"`
	MimeType string `json:"mime_type"`
	FileSize int64  `json:"file_size"`
	ID       string `json:"id"`
}

func (c *WhatsAppCloudChannel) uploadMedia(
	ctx context.Context,
	localPath, kind, filename, contentType string,
) (string, error) {
	info, err := os.Stat(localPath)
	if err != nil {
		return "", fmt.Errorf("stat WhatsApp Cloud media: %v: %w", err, channels.ErrSendFailed)
	}
	if info.Size() > maxBytesForKind(kind) {
		return "", fmt.Errorf(
			"WhatsApp Cloud %s exceeds the %d byte limit: %w",
			kind,
			maxBytesForKind(kind),
			channels.ErrSendFailed,
		)
	}

	name := mediashared.SanitizeFilename(filename)
	if name == "" {
		name = mediashared.SanitizeFilename(filepath.Base(localPath))
	}
	if name == "" {
		name = "media"
	}
	if filepath.Ext(name) == "" {
		if ext := extensionForMIME(contentType); ext != "" {
			name += ext
		}
	}
	if contentType == "" {
		contentType = mediashared.DetectLocalContentType(localPath, "")
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	file, err := os.Open(localPath)
	if err != nil {
		return "", fmt.Errorf("open WhatsApp Cloud media: %v: %w", err, channels.ErrSendFailed)
	}
	defer file.Close()

	pr, pw := io.Pipe()
	writer := multipart.NewWriter(pw)
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- writeMediaBody(writer, pw, file, contentType, name)
	}()

	endpoint := c.endpoint(c.apiVersion, c.phoneNumberID, "media")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, pr)
	if err != nil {
		_ = pr.CloseWithError(err)
		<-writeDone
		return "", fmt.Errorf("create WhatsApp Cloud media request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.config.AccessToken.String())
	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := c.client.Do(req)
	if err != nil {
		_ = pr.CloseWithError(err)
		<-writeDone
		return "", fmt.Errorf("%w: upload WhatsApp Cloud media: %v", channels.ErrTemporary, err)
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxGraphResponse))
	writeErr := <-writeDone
	if readErr != nil {
		return "", fmt.Errorf("%w: read WhatsApp Cloud media response: %v", channels.ErrTemporary, readErr)
	}
	if resp.StatusCode/100 != 2 {
		return "", classifyGraphError(resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
	if writeErr != nil {
		return "", fmt.Errorf("%w: stream WhatsApp Cloud media: %v", channels.ErrTemporary, writeErr)
	}

	var uploaded struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &uploaded); err != nil || uploaded.ID == "" {
		return "", fmt.Errorf("WhatsApp Cloud media upload returned no id: %w", channels.ErrSendFailed)
	}
	return uploaded.ID, nil
}

func writeMediaBody(
	writer *multipart.Writer,
	pipe *io.PipeWriter,
	file *os.File,
	contentType, filename string,
) error {
	if err := writer.WriteField("messaging_product", "whatsapp"); err != nil {
		_ = pipe.CloseWithError(err)
		return err
	}
	if err := writer.WriteField("type", contentType); err != nil {
		_ = pipe.CloseWithError(err)
		return err
	}
	header := make(textproto.MIMEHeader)
	header.Set(
		"Content-Disposition",
		fmt.Sprintf(`form-data; name="file"; filename="%s"`, escapeQuotes(filename)),
	)
	header.Set("Content-Type", contentType)
	part, err := writer.CreatePart(header)
	if err != nil {
		_ = pipe.CloseWithError(err)
		return err
	}
	if _, err := io.Copy(part, file); err != nil {
		_ = pipe.CloseWithError(err)
		return err
	}
	if err := writer.Close(); err != nil {
		_ = pipe.CloseWithError(err)
		return err
	}
	return pipe.Close()
}

var quoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, `\"`)

func escapeQuotes(value string) string {
	return quoteEscaper.Replace(value)
}

func (c *WhatsAppCloudChannel) fetchMediaMetadata(ctx context.Context, mediaID string) (*mediaMetadata, error) {
	endpoint := c.endpoint(c.apiVersion, mediaID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create WhatsApp Cloud media metadata request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.config.AccessToken.String())

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: fetch WhatsApp Cloud media metadata: %v", channels.ErrTemporary, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxGraphResponse))
	if err != nil {
		return nil, fmt.Errorf("%w: read WhatsApp Cloud media metadata: %v", channels.ErrTemporary, err)
	}
	if resp.StatusCode/100 != 2 {
		return nil, classifyGraphError(resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}

	var metadata mediaMetadata
	if err := json.Unmarshal(body, &metadata); err != nil {
		return nil, fmt.Errorf("%w: decode WhatsApp Cloud media metadata: %v", channels.ErrTemporary, err)
	}
	if metadata.URL == "" {
		return nil, fmt.Errorf("WhatsApp Cloud media metadata has no url: %w", channels.ErrTemporary)
	}
	return &metadata, nil
}

func (c *WhatsAppCloudChannel) downloadInboundMedia(
	ctx context.Context,
	chatID, messageID, mediaID, filename, mimeHint string,
) string {
	store := c.GetMediaStore()
	if store == nil {
		logger.WarnC(channelName, "No media store available for inbound WhatsApp Cloud media")
		return ""
	}

	metadata, err := c.fetchMediaMetadata(ctx, mediaID)
	if err != nil {
		logger.WarnCF(channelName, "Failed to fetch WhatsApp Cloud media metadata", map[string]any{
			"media_id": mediaID,
			"error":    err.Error(),
		})
		return ""
	}
	if metadata.MimeType != "" {
		mimeHint = metadata.MimeType
	}

	localPath, contentType, err := c.downloadMediaToTemp(ctx, metadata.URL, filename, mimeHint)
	if err != nil {
		logger.WarnCF(channelName, "Failed to download WhatsApp Cloud media", map[string]any{
			"media_id": mediaID,
			"error":    err.Error(),
		})
		return ""
	}

	name := mediashared.SanitizeFilename(filename)
	if name == "" {
		name = defaultMediaFilename(contentType, "")
	}
	if filepath.Ext(name) == "" {
		if ext := extensionForMIME(contentType); ext != "" {
			name += ext
		}
	}

	ref, err := store.Store(localPath, media.MediaMeta{
		Filename:      name,
		ContentType:   contentType,
		Source:        channelName,
		CleanupPolicy: media.CleanupPolicyDeleteOnCleanup,
	}, channels.BuildMediaScope(c.Name(), chatID, messageID))
	if err != nil {
		_ = os.Remove(localPath)
		logger.WarnCF(channelName, "Failed to store WhatsApp Cloud media", map[string]any{
			"media_id": mediaID,
			"error":    err.Error(),
		})
		return ""
	}
	return ref
}

func (c *WhatsAppCloudChannel) downloadMediaToTemp(
	ctx context.Context,
	rawURL, filename, mimeHint string,
) (localPath, contentType string, err error) {
	if !c.allowPrivateMedia {
		if validateErr := utils.ValidateSafeHTTPURL(rawURL, nil, nil); validateErr != nil {
			return "", "", fmt.Errorf("unsafe WhatsApp Cloud media url: %w", validateErr)
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", "", fmt.Errorf("create WhatsApp Cloud media download request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.config.AccessToken.String())

	resp, err := c.mediaClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("%w: download WhatsApp Cloud media: %v", channels.ErrTemporary, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return "", "", classifyGraphError(resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
	if resp.ContentLength > maxMediaBytes {
		return "", "", fmt.Errorf("WhatsApp Cloud media exceeds size limit: %w", channels.ErrSendFailed)
	}

	if mkdirErr := os.MkdirAll(media.TempDir(), 0o700); mkdirErr != nil {
		return "", "", fmt.Errorf("create media temp dir: %w", mkdirErr)
	}
	ext := strings.ToLower(filepath.Ext(filename))
	if ext == "" {
		ext = extensionForMIME(mimeHint)
	}
	if ext == "" {
		ext = ".bin"
	}

	tmp, err := os.CreateTemp(media.TempDir(), "whatsapp-cloud-*"+ext)
	if err != nil {
		return "", "", fmt.Errorf("create WhatsApp Cloud media temp file: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmpPath)
		}
	}()

	written, copyErr := io.Copy(tmp, io.LimitReader(resp.Body, maxMediaBytes+1))
	closeErr := tmp.Close()
	if copyErr != nil {
		return "", "", fmt.Errorf("%w: write WhatsApp Cloud media: %v", channels.ErrTemporary, copyErr)
	}
	if closeErr != nil {
		return "", "", fmt.Errorf("%w: close WhatsApp Cloud media: %v", channels.ErrTemporary, closeErr)
	}
	if written > maxMediaBytes {
		return "", "", fmt.Errorf("WhatsApp Cloud media exceeds size limit: %w", channels.ErrSendFailed)
	}

	contentType = mediashared.NormalizeContentType(resp.Header.Get("Content-Type"))
	if contentType == "" || mediashared.IsGenericContentType(contentType) {
		contentType = mediashared.DetectLocalContentType(tmpPath, mimeHint)
	}
	return tmpPath, contentType, nil
}

func maxBytesForKind(kind string) int64 {
	switch kind {
	case "image":
		return maxImageBytes
	case "audio":
		return maxAudioBytes
	case "video":
		return maxVideoBytes
	default:
		return maxDocumentBytes
	}
}

func defaultMediaFilename(mimeType, label string) string {
	name := "whatsapp"
	if ext := extensionForMIME(mimeType); ext != "" {
		return name + ext
	}
	switch label {
	case "[image]":
		return name + ".jpg"
	case "[video]":
		return name + ".mp4"
	case "[voice]":
		return name + ".ogg"
	case "[audio]":
		return name + ".m4a"
	case "[sticker]":
		return name + ".webp"
	default:
		return name + ".bin"
	}
}

func extensionForMIME(contentType string) string {
	contentType = mediashared.NormalizeContentType(contentType)
	if contentType == "" {
		return ""
	}

	switch contentType {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "video/mp4":
		return ".mp4"
	case "audio/ogg", "audio/ogg; codecs=opus":
		return ".ogg"
	case "audio/mpeg":
		return ".mp3"
	case "audio/mp4":
		return ".m4a"
	case "application/pdf":
		return ".pdf"
	}

	if extensions, err := mime.ExtensionsByType(contentType); err == nil && len(extensions) > 0 {
		return strings.ToLower(extensions[0])
	}
	return ""
}
