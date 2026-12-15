// Package mediashared provides outbound media helpers shared by channel
// implementations (weixin, wecom, and any future channel that needs to
// download, write, and resolve media attachments).
package mediashared

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/h2non/filetype"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

// SanitizeFilename strips unsafe path components from a filename.
// Returns "" for empty, ".", or "/" inputs.
func SanitizeFilename(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	if name == "." || name == "/" || name == "" {
		return ""
	}
	return name
}

// WriteTempFile creates a new temp file in media.TempDir() and writes data to
// it. prefix is the temp-file name prefix; filename is used only to derive the
// file extension.
func WriteTempFile(prefix, filename string, data []byte) (string, error) {
	if err := os.MkdirAll(media.TempDir(), 0o700); err != nil {
		return "", fmt.Errorf("mkdir media dir: %w", err)
	}
	ext := strings.ToLower(filepath.Ext(filename))
	f, err := os.CreateTemp(media.TempDir(), prefix+"-*"+ext)
	if err != nil {
		return "", fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("write temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("close temp file: %w", err)
	}
	return tmpPath, nil
}

// NormalizeContentType strips MIME parameters and lowercases a content-type
// string (e.g. "Image/JPEG; charset=utf-8" → "image/jpeg").
func NormalizeContentType(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if idx := strings.Index(value, ";"); idx >= 0 {
		value = strings.TrimSpace(value[:idx])
	}
	return value
}

// IsGenericContentType reports whether value is a non-specific "unknown" MIME
// type that should be treated as absent for detection purposes.
func IsGenericContentType(value string) bool {
	switch NormalizeContentType(value) {
	case "", "application/octet-stream", "binary/octet-stream",
		"application/unknown", "application/binary":
		return true
	default:
		return false
	}
}

// DetectLocalContentType returns the content type for a local file.
// hint is returned immediately if it is a known, non-generic type.
// Otherwise magic bytes, extension, and http.DetectContentType are tried in
// order.
func DetectLocalContentType(localPath, hint string) string {
	contentType := NormalizeContentType(hint)
	if !IsGenericContentType(contentType) {
		return contentType
	}
	if kind, err := filetype.MatchFile(localPath); err == nil && kind != filetype.Unknown {
		return NormalizeContentType(kind.MIME.Value)
	}
	if ext := strings.ToLower(filepath.Ext(localPath)); ext != "" {
		if byExt := NormalizeContentType(mime.TypeByExtension(ext)); byExt != "" {
			return byExt
		}
	}
	file, err := os.Open(localPath)
	if err != nil {
		return contentType
	}
	defer file.Close()
	buf := make([]byte, 512)
	n, _ := file.Read(buf)
	if n == 0 {
		return contentType
	}
	return NormalizeContentType(http.DetectContentType(buf[:n]))
}

// MetadataFunc extracts (filename, contentType) from raw downloaded bytes and
// response metadata. It is called by DownloadToTemp after the body has been
// read.
type MetadataFunc func(data []byte, fallbackName, fallbackCT, resourceURL, contentDisposition string) (name, ct string)

// DownloadToTemp downloads rawURL using client, enforces maxBytes as a size
// cap, writes the body to a temp file, and returns (localPath, filename,
// contentType, error). prefix is the temp-file name prefix. detect is called
// on the raw bytes to derive filename and content type.
func DownloadToTemp(
	ctx context.Context,
	client *http.Client,
	maxBytes int,
	prefix, rawURL, fallbackName string,
	detect MetadataFunc,
) (string, string, string, error) {
	if err := utils.ValidateSafeHTTPURL(rawURL, nil, nil); err != nil {
		return "", "", "", fmt.Errorf("remote media: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", "", "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return "", "", "", fmt.Errorf("remote media HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if err != nil {
		return "", "", "", fmt.Errorf("read remote media: %w", err)
	}
	if len(data) > maxBytes {
		return "", "", "", fmt.Errorf("remote media too large: %d bytes", len(data))
	}
	filename, contentType := detect(
		data,
		fallbackName,
		resp.Header.Get("Content-Type"),
		rawURL,
		resp.Header.Get("Content-Disposition"),
	)
	tmpPath, err := WriteTempFile(prefix, filename, data)
	if err != nil {
		return "", "", "", err
	}
	return tmpPath, filename, contentType, nil
}

// ResolveOutboundPart resolves a bus.MediaPart ref to a local file path.
//
//   - sanitize normalizes a raw filename string (channel-specific).
//   - download downloads a remote URL into a temp file; cleanup is the
//     caller's responsibility (the returned func removes the temp file).
//   - detectLocal returns the content type for a local file given the path
//     and an optional hint.
func ResolveOutboundPart(
	ctx context.Context,
	part bus.MediaPart,
	store media.MediaStore,
	sanitize func(string) string,
	download func(ctx context.Context, rawURL, fallbackName string) (string, string, string, error),
	detectLocal func(path, hint string) string,
) (string, string, string, func(), error) {
	noop := func() {}
	filename := sanitize(part.Filename)
	contentType := NormalizeContentType(part.ContentType)
	ref := strings.TrimSpace(part.Ref)

	switch {
	case ref == "":
		return "", filename, contentType, noop, nil

	case strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://"):
		localPath, name, ct, err := download(ctx, ref, filename)
		if err != nil {
			return "", "", "", noop, err
		}
		return localPath, name, ct, func() { _ = os.Remove(localPath) }, nil

	case strings.HasPrefix(ref, "media://"):
		if store == nil {
			return "", "", "", noop, fmt.Errorf("no media store available")
		}
		localPath, meta, err := store.ResolveWithMeta(ref)
		if err != nil {
			return "", "", "", noop, err
		}
		if filename == "" {
			filename = sanitize(meta.Filename)
		}
		if contentType == "" {
			contentType = NormalizeContentType(meta.ContentType)
		}
		if strings.HasPrefix(localPath, "http://") || strings.HasPrefix(localPath, "https://") {
			tmpPath, name, ct, err := download(ctx, localPath, filename)
			if err != nil {
				return "", "", "", noop, err
			}
			return tmpPath, name, ct, func() { _ = os.Remove(tmpPath) }, nil
		}
		if _, err := os.Stat(localPath); err != nil {
			return "", "", "", noop, err
		}
		if filename == "" {
			filename = sanitize(filepath.Base(localPath))
		}
		if contentType == "" {
			contentType = detectLocal(localPath, "")
		}
		return localPath, filename, contentType, noop, nil

	case strings.HasPrefix(ref, "file://"):
		u, err := url.Parse(ref)
		if err != nil {
			return "", "", "", noop, err
		}
		localPath := u.Path
		if _, err := os.Stat(localPath); err != nil {
			return "", "", "", noop, err
		}
		if filename == "" {
			filename = sanitize(filepath.Base(localPath))
		}
		if contentType == "" {
			contentType = detectLocal(localPath, "")
		}
		return localPath, filename, contentType, noop, nil

	default:
		if _, err := os.Stat(ref); err != nil {
			return "", "", "", noop, err
		}
		if filename == "" {
			filename = sanitize(filepath.Base(ref))
		}
		if contentType == "" {
			contentType = detectLocal(ref, "")
		}
		return ref, filename, contentType, noop, nil
	}
}
