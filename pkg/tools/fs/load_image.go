package fstools

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/h2non/filetype"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

const (
	imageFetchTimeout      = 30 * time.Second
	imageFetchMaxRedirects = 3
)

// LoadImageTool loads a local image file into the MediaStore and returns a
// media:// reference. The agent loop's resolveMediaRefs will then base64-encode
// it and attach it as an image_url part in the next LLM request, enabling
// vision on local files — the same pipeline used when a user sends an image
// through a chat channel.
//
// This is intentionally different from SendFileTool:
//   - SendFileTool  → MediaResult + WithResponseHandled() → sends file to user, ends turn
//   - LoadImageTool → plain ToolResult with media:// in ForLLM  → LLM sees the image next turn
type LoadImageTool struct {
	workspace   string
	restrict    bool
	maxFileSize int
	mediaStore  media.MediaStore
	allowPaths  []*regexp.Regexp

	defaultChannel string
	defaultChatID  string

	// allowPrivateHosts disables the SSRF guard for URL loads. Tests only;
	// nil in production, so private/loopback targets are always refused.
	allowPrivateHosts func() bool
}

func NewLoadImageTool(
	workspace string,
	restrict bool,
	maxFileSize int,
	store media.MediaStore,
	allowPaths ...[]*regexp.Regexp,
) *LoadImageTool {
	if maxFileSize <= 0 {
		maxFileSize = config.DefaultMaxMediaSize
	}
	var patterns []*regexp.Regexp
	if len(allowPaths) > 0 {
		patterns = allowPaths[0]
	}
	return &LoadImageTool{
		workspace:   workspace,
		restrict:    restrict,
		maxFileSize: maxFileSize,
		mediaStore:  store,
		allowPaths:  patterns,
	}
}

func (t *LoadImageTool) Name() string { return "load_image" }

func (t *LoadImageTool) Description() string {
	return "Load a local image file or an http(s) image URL so you can analyze its contents with vision. " +
		"Supported formats: JPEG, PNG, GIF, WebP, BMP. " +
		"After calling this tool, describe or analyze the image in your next response."
}

func (t *LoadImageTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to the local image file. Relative paths are resolved from workspace.",
			},
		},
		"required": []string{"path"},
	}
}

func (t *LoadImageTool) SetContext(channel, chatID string) {
	t.defaultChannel = channel
	t.defaultChatID = chatID
}

func (t *LoadImageTool) SetMediaStore(store media.MediaStore) {
	t.mediaStore = store
}

func (t *LoadImageTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	path, errResult := requirePath(args)
	if errResult != nil {
		return errResult
	}

	channel, chatID, errResult := mediaTarget(ctx, t.defaultChannel, t.defaultChatID)
	if errResult != nil {
		return errResult
	}

	if t.mediaStore == nil {
		return ErrorResult("media store not configured")
	}

	var (
		resolved, filename, mediaType string
		policy                        = media.CleanupPolicyForgetOnly
	)
	if isRemoteURL(path) {
		var err error
		if resolved, mediaType, err = t.fetchImage(ctx, strings.TrimSpace(path)); err != nil {
			return ErrorResult(fmt.Sprintf("failed to load image from URL: %v", err))
		}
		// The file is ours (not the user's), so let the store delete it.
		policy = media.CleanupPolicyDeleteOnCleanup
		filename = "image" + filepath.Ext(resolved)
	} else {
		resolved, errResult = resolveMediaFile(
			path, t.workspace, t.restrict, t.allowPaths, t.maxFileSize, "an image file",
		)
		if errResult != nil {
			return errResult
		}

		// Detect MIME type — reuse the helper already in send_file.go
		mediaType = detectMediaType(resolved)
		if !strings.HasPrefix(mediaType, "image/") {
			return ErrorResult(fmt.Sprintf(
				"file does not appear to be an image (detected type: %s)", mediaType,
			))
		}
		filename = filepath.Base(resolved)
	}

	scope := fmt.Sprintf("tool:load_image:%s:%s", channel, chatID)

	ref, err := t.mediaStore.Store(resolved, media.MediaMeta{
		Filename:      filename,
		ContentType:   mediaType,
		Source:        "tool:load_image",
		CleanupPolicy: policy,
	}, scope)
	if err != nil {
		if policy == media.CleanupPolicyDeleteOnCleanup {
			_ = os.Remove(resolved)
		}
		return ErrorResult(fmt.Sprintf("failed to register image in media store: %v", err))
	}

	// Build the tool result text. The media:// ref in Media will be picked
	// up by resolveMediaRefs in agent_media.go and base64-encoded for tool
	// result messages (role="tool"), so the LLM can see the image content.
	msg := fmt.Sprintf("Image loaded: %s\n[image: photo]", filename)

	return &ToolResult{
		ForLLM:  msg,
		ForUser: fmt.Sprintf("Loaded image: %s", filename),
		// Media refs inside ForLLM are resolved by resolveMediaRefs in the
		// agent loop before the next LLM call. Do NOT use MediaResult here —
		// that would send the file to the user channel instead.
		Media: []string{ref},
	}
}

func isRemoteURL(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// fetchImage streams rawURL straight into its final 0600 file in the media dir
// (the media store and the vision pipeline are path-based) and returns the path
// and MIME. Peak memory is one 512-byte sniff buffer, not the whole image.
// SSRF: literal-IP/localhost pre-check, then every dial resolves and rejects
// private/link-local/CGNAT targets (DNS-rebinding safe); redirects are capped
// and each hop is re-checked. The file is created only after a 200 whose first
// bytes sniff as an image, and is removed again if the size cap is exceeded.
func (t *LoadImageTool) fetchImage(ctx context.Context, rawURL string) (path, mediaType string, err error) {
	if err = utils.ValidateSafeHTTPURL(rawURL, nil, t.allowPrivateHosts); err != nil {
		return "", "", err
	}
	client, err := utils.CreateSafeHTTPClient(utils.SafeHTTPClientOptions{
		Timeout:           imageFetchTimeout, // bounds the body read too (slow-loris)
		MaxRedirects:      imageFetchMaxRedirects,
		AllowPrivateHosts: t.allowPrivateHosts,
	})
	if err != nil {
		return "", "", err
	}
	defer client.CloseIdleConnections() // per-call client: don't keep a pool on small devices

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", "", err
	}
	utils.AllowConfiguredProxyFirstHop(req, client.Transport)
	resp, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	limit := int64(t.maxFileSize)
	if resp.ContentLength > limit {
		return "", "", fmt.Errorf("image too large: %d bytes (max %d bytes)", resp.ContentLength, limit)
	}

	// Sniff the bytes, never the server's Content-Type header.
	body := io.LimitReader(resp.Body, limit+1)
	head := make([]byte, 512)
	n, err := io.ReadFull(body, head)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return "", "", err
	}
	head = head[:n]
	kind, _ := filetype.Match(head)
	if !strings.HasPrefix(kind.MIME.Value, "image/") {
		return "", "", fmt.Errorf("response is not a supported image")
	}

	dir := media.TempDir()
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	f, err := os.CreateTemp(dir, "load_image-*."+kind.Extension) // 0600
	if err != nil {
		return "", "", err
	}
	rest := int64(0)
	if _, err = f.Write(head); err == nil {
		rest, err = io.Copy(f, body)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && int64(len(head))+rest > limit {
		err = fmt.Errorf("image too large (max %d bytes)", limit)
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", "", err
	}
	return f.Name(), kind.MIME.Value, nil
}
