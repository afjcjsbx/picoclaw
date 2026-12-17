package fstools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/h2non/filetype"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/providers/common"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

const (
	// The cap applies to the base64 payload, not the file: 4 chars carry 3 bytes.
	videoMaxBase64 = 20 << 20
	videoMaxBytes  = videoMaxBase64 / 4 * 3
	videoWarnBytes = 8 << 20

	videoFetchTimeout  = 60 * time.Second // per attempt, includes the body read
	videoFetchAttempts = 3
	videoMaxRedirects  = 5
	videoOverallLimit  = 10 * time.Minute
	videoMaxResponse   = 1 << 20 // the analysis is text; never buffer more than this

	videoPrompt = "Fully describe and explain everything happening in this video, " +
		"including visual content, motion, audio cues, text overlays, and scene transitions.\n\n" +
		"Then answer the following question:\n\n%s"

	// Closes the JSON opened by the prefix built in analyze. The data URL
	// itself is streamed between the two.
	videoBodySuffix = `"}}]}]}`
)

// videoFetchBackoff is the first retry delay; it doubles per attempt (2s, 4s).
var videoFetchBackoff = 2 * time.Second

// videoSlots admits one analysis at a time: each holds up to a temp file and a
// 20 MiB upload, which is the budget a small board can afford.
var videoSlots = make(chan struct{}, 1)

// videoMIMEs is the MIME sent per container, as specified. .avi/.mkv are sent
// as video/mp4 because chat-completions gateways reject their native types.
var videoMIMEs = map[string]string{
	".mp4": "video/mp4", ".webm": "video/webm", ".mov": "video/mov",
	".avi": "video/mp4", ".mkv": "video/mp4", ".mpeg": "video/mpeg", ".mpg": "video/mpeg",
}

// LoadVideoTool answers a question about a video with a video-capable model.
//
// Unlike load_image it makes its own request instead of handing media to the
// agent loop: the clip goes to a (possibly different) model, and only the text
// answer enters the conversation. The request is built as a stream
// (file → base64 encoder → HTTP body), so memory stays at a few KiB however
// large the clip is, where provider.Chat would hold the data URL plus its JSON
// copy (2-3x the payload). The price: only OpenAI-style chat-completions
// endpoints are supported, with no provider fallback or OAuth.
type LoadVideoTool struct {
	cfg        *config.Config
	workspace  string
	restrict   bool
	allowPaths []*regexp.Regexp

	// allowPrivateHosts disables the SSRF guard for URL downloads. Tests only.
	allowPrivateHosts func() bool
}

func NewLoadVideoTool(
	cfg *config.Config,
	workspace string,
	restrict bool,
	allowPaths ...[]*regexp.Regexp,
) *LoadVideoTool {
	t := &LoadVideoTool{cfg: cfg, workspace: workspace, restrict: restrict}
	if len(allowPaths) > 0 {
		t.allowPaths = allowPaths[0]
	}
	return t
}

func (t *LoadVideoTool) Name() string { return "load_video" }

func (t *LoadVideoTool) Description() string {
	return "Analyze a video from a URL or local file path."
}

func (t *LoadVideoTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"video_url": map[string]any{
				"type":        "string",
				"description": "Video URL (http/https) or local file path to analyze.",
			},
			"question": map[string]any{
				"type":        "string",
				"description": "Your specific question about the video.",
			},
		},
		"required": []string{"video_url", "question"},
	}
}

func (t *LoadVideoTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	src, _ := args["video_url"].(string)
	question, _ := args["question"].(string)
	src, question = strings.TrimSpace(src), strings.TrimSpace(question)
	if src == "" || question == "" {
		return videoFail("Error analyzing video: missing arguments", "Both video_url and question are required.")
	}

	ctx, cancel := context.WithTimeout(ctx, videoOverallLimit)
	defer cancel()
	select {
	case videoSlots <- struct{}{}:
		defer func() { <-videoSlots }()
	case <-ctx.Done():
		return videoError(ctx.Err())
	}

	file, mime, downloaded, err := t.resolve(ctx, src)
	if downloaded {
		defer os.Remove(file) // our copy only; a user's file is never touched
	}
	if err != nil {
		return videoError(err)
	}
	analysis, err := t.analyze(ctx, file, mime, question)
	if err != nil {
		return videoError(err)
	}
	return NewToolResult(videoJSON(true, "", analysis))
}

// localVideoPath maps a file:// URL to a path and leaves plain paths alone.
func localVideoPath(src string) string {
	if len(src) > 7 && strings.EqualFold(src[:7], "file://") {
		if p, err := url.PathUnescape(src[7:]); err == nil {
			return filepath.FromSlash(p)
		}
		return src[7:]
	}
	return src
}

// resolve turns src into a readable file whose content is a supported video,
// plus the MIME to send. downloaded reports a temp file the caller must remove.
func (t *LoadVideoTool) resolve(ctx context.Context, src string) (file, mime string, downloaded bool, err error) {
	if isRemoteURL(src) {
		file, mime, err = t.fetchVideo(ctx, src)
		return file, mime, err == nil, err
	}

	p := localVideoPath(src)
	ext := strings.ToLower(filepath.Ext(p))
	if videoMIMEs[ext] == "" {
		return "", "", false, fmt.Errorf(
			"unsupported video format %q (supported: mp4, webm, mov, avi, mkv, mpeg, mpg)",
			ext,
		)
	}
	// resolveMediaFile also stats the file, so an oversized one is refused
	// before a single byte is read.
	file, errResult := resolveMediaFile(p, t.workspace, t.restrict, t.allowPaths, videoMaxBytes, "a video file")
	if errResult != nil {
		return "", "", false, errors.New(errResult.ForLLM)
	}
	// The extension is only a hint: a renamed .env must not reach the model.
	kind, _ := filetype.MatchFile(file)
	if kind.MIME.Type != "video" {
		return "", "", false, errors.New("file is not a video (content does not match a video format)")
	}
	return file, videoMIMEFor(kind.Extension, ext), false, nil
}

// videoMIMEFor prefers the sniffed container, then the name's extension (for
// containers filetype knows but the table does not, e.g. an m4v named .mp4).
func videoMIMEFor(sniffed, nameExt string) string {
	if m := videoMIMEs["."+sniffed]; m != "" {
		return m
	}
	return videoMIMEs[nameExt]
}

// transientError marks a download failure worth retrying.
type transientError struct{ error }

func (e transientError) Unwrap() error { return e.error }

// fetchVideo downloads rawURL to a private temp file, retrying transient
// failures (network errors, 408/429/5xx) with 2s, 4s backoff.
// SSRF: literal-IP/localhost pre-check, then every dial resolves and rejects
// private/link-local targets (DNS-rebinding safe) and each redirect hop is
// re-checked, so a redirect to a metadata endpoint is refused.
func (t *LoadVideoTool) fetchVideo(ctx context.Context, rawURL string) (string, string, error) {
	if err := utils.ValidateSafeHTTPURL(rawURL, nil, t.allowPrivateHosts); err != nil {
		return "", "", err
	}
	client, err := utils.CreateSafeHTTPClient(utils.SafeHTTPClientOptions{
		Timeout:           videoFetchTimeout,
		MaxRedirects:      videoMaxRedirects,
		AllowPrivateHosts: t.allowPrivateHosts,
	})
	if err != nil {
		return "", "", err
	}
	defer client.CloseIdleConnections()

	for attempt := 0; ; attempt++ {
		file, mime, err := t.fetchOnce(ctx, client, rawURL)
		var transient transientError
		if err == nil || !errors.As(err, &transient) || attempt == videoFetchAttempts-1 {
			return file, mime, err
		}
		select {
		case <-time.After(videoFetchBackoff << attempt):
		case <-ctx.Done():
			return "", "", ctx.Err()
		}
	}
}

// fetchOnce streams the body to disk: peak memory is one 512-byte sniff buffer.
// The file exists only once a 200 whose first bytes sniff as a video arrives,
// and is removed again on any failure or if the size cap is exceeded, so no
// partial file is left behind. The cap is enforced on the bytes actually
// received; Content-Length is only an early exit.
func (t *LoadVideoTool) fetchOnce(
	ctx context.Context, client *http.Client, rawURL string,
) (file, mime string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Accept", "video/*,*/*;q=0.8")
	utils.AllowConfiguredProxyFirstHop(req, client.Transport)
	resp, err := client.Do(req)
	if err != nil {
		// Guard refusals say "private"; retrying them only delays the answer.
		if ctx.Err() != nil || strings.Contains(err.Error(), "private") {
			return "", "", err
		}
		return "", "", transientError{err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("HTTP %d", resp.StatusCode)
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests ||
			resp.StatusCode == http.StatusRequestTimeout {
			return "", "", transientError{err}
		}
		return "", "", err
	}
	if resp.ContentLength > videoMaxBytes {
		return "", "", fmt.Errorf("video too large: %d bytes (max %d bytes)", resp.ContentLength, videoMaxBytes)
	}

	// Sniff the bytes, never the server's Content-Type.
	body := io.LimitReader(resp.Body, videoMaxBytes+1)
	head := make([]byte, 512)
	n, err := io.ReadFull(body, head)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return "", "", transientError{err}
	}
	head = head[:n]
	kind, _ := filetype.Match(head)
	if kind.MIME.Type != "video" {
		return "", "", errors.New("response is not a video")
	}
	if mime = videoMIMEFor(kind.Extension, strings.ToLower(path.Ext(resp.Request.URL.Path))); mime == "" {
		return "", "", fmt.Errorf("unsupported video format %q", kind.Extension)
	}

	dir := media.TempDir()
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	f, err := os.CreateTemp(dir, "load_video-*."+kind.Extension) // 0600
	if err != nil {
		return "", "", err
	}
	var rest int64
	_, copyErr := f.Write(head)
	if copyErr == nil {
		rest, copyErr = io.Copy(f, body)
	}
	if cerr := f.Close(); copyErr == nil {
		copyErr = cerr
	}
	switch {
	case copyErr == nil && int64(n)+rest > videoMaxBytes:
		copyErr = fmt.Errorf("video too large (max %d bytes)", videoMaxBytes)
	case copyErr != nil:
		copyErr = transientError{copyErr} // connection dropped mid-body
	}
	if copyErr != nil {
		_ = os.Remove(f.Name())
		return "", "", copyErr
	}
	return f.Name(), mime, nil
}

// analyze posts the video to the model and returns its text answer, calling
// once more when the first answer is empty.
func (t *LoadVideoTool) analyze(ctx context.Context, file, mime, question string) (string, error) {
	info, err := os.Stat(file)
	if err != nil {
		return "", err
	}
	if info.Size() > videoWarnBytes {
		logger.WarnCF("tools", "load_video: large video, request may be slow or rejected",
			map[string]any{"bytes": info.Size(), "warn_at": videoWarnBytes})
	}

	cfg := t.cfg
	if cfg == nil {
		return "", errors.New("load_video is not configured")
	}
	name := strings.TrimSpace(cfg.Tools.LoadVideo.ModelName)
	if name == "" {
		name = cfg.Agents.Defaults.GetModelName()
	}
	mc, err := cfg.GetModelConfig(name)
	if err != nil {
		return "", fmt.Errorf("%w; set tools.load_video.model_name to a video-capable model_list entry", err)
	}
	protocol, modelID := providers.ExtractProtocol(mc)
	switch protocol {
	case "anthropic", "anthropic-messages", "alibaba-coding-anthropic", "gemini", "bedrock",
		"azure", "antigravity", "claude-cli", "codex-cli", "github-copilot":
		return "", fmt.Errorf(
			"load_video needs an OpenAI-compatible chat-completions model; %q (%s) is not one: "+
				"set tools.load_video.model_name",
			name, protocol)
	}
	apiBase := providers.ResolveAPIBase(mc)
	if apiBase == "" {
		return "", fmt.Errorf("model %q has no api_base", name)
	}

	temp := config.DefaultLoadVideoTemperature
	if v := cfg.Tools.LoadVideo.Temperature; v != nil {
		temp = *v
	}
	timeout := config.DefaultLoadVideoTimeoutSeconds * time.Second
	if s := cfg.Tools.LoadVideo.TimeoutSeconds; s > 0 {
		timeout = time.Duration(s) * time.Second
	}
	m, _ := json.Marshal(modelID)
	q, _ := json.Marshal(fmt.Sprintf(videoPrompt, question))
	prefix := fmt.Sprintf(
		`{"model":%s,"temperature":%v,"messages":[{"role":"user","content":[`+
			`{"type":"text","text":%s},{"type":"video_url","video_url":{"url":"data:%s;base64,`,
		m, temp, q, mime)
	// base64 is not allowed past the cap, whatever the file claimed earlier.
	size := info.Size()
	if int64(base64.StdEncoding.EncodedLen(int(size))) > videoMaxBase64 {
		return "", fmt.Errorf("video too large: %d bytes (max %d bytes)", size, videoMaxBytes)
	}

	client := common.NewHTTPClient(mc.Proxy)
	client.Timeout = timeout
	defer client.CloseIdleConnections()
	endpoint := strings.TrimRight(apiBase, "/") + "/chat/completions"

	for attempt := 0; attempt < 2; attempt++ { // second call only for an empty answer
		resp, err := postVideo(ctx, client, endpoint, mc, prefix, file, size)
		if err != nil {
			return "", err
		}
		for _, text := range []string{resp.Content, resp.ReasoningContent, resp.Reasoning} {
			if text = strings.TrimSpace(text); text != "" {
				return text, nil
			}
		}
	}
	return "", errors.New("the model returned an empty response twice")
}

// postVideo sends one request whose body is streamed from file. Content-Length
// is exact (prefix + base64 length + suffix), so the upload is not chunked,
// which some gateways reject.
func postVideo(
	ctx context.Context, client *http.Client, endpoint string, mc *config.ModelConfig,
	prefix, file string, size int64,
) (*providers.LLMResponse, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	go func() { // exits when the transport closes pr, on success or abort
		defer f.Close()
		enc := base64.NewEncoder(base64.StdEncoding, pw)
		_, werr := io.Copy(enc, io.LimitReader(f, size))
		if werr == nil {
			werr = enc.Close()
		}
		pw.CloseWithError(werr)
	}()
	body := struct {
		io.Reader
		io.Closer
	}{io.MultiReader(strings.NewReader(prefix), pr, strings.NewReader(videoBodySuffix)), pr}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		_ = pr.Close()
		return nil, err
	}
	req.ContentLength = int64(len(prefix)+base64.StdEncoding.EncodedLen(int(size))) + int64(len(videoBodySuffix))
	req.Header.Set("Content-Type", "application/json")
	if mc.UserAgent != "" {
		req.Header.Set("User-Agent", mc.UserAgent)
	}
	if key := mc.APIKey(); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for k, v := range mc.CustomHeaders {
		req.Header.Set(k, v)
	}
	common.SetOpenRouterAttribution(req)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, common.HandleErrorResponse(resp, endpoint)
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.LimitReader(resp.Body, videoMaxResponse), resp.Body}
	return common.ReadAndParseResponse(resp, endpoint)
}

// videoErrors maps provider failures to advice the agent can act on.
var videoErrors = []struct {
	markers []string
	advice  string
}{
	{
		[]string{"402", "insufficient", "credits", "billing"},
		"The provider refused the request for billing reasons (insufficient credits or quota). " +
			"Top up the account or set tools.load_video.model_name to another model.",
	},
	{
		[]string{"does not support", "not support video", "video_url", "multimodal"},
		"The selected model does not accept video input. Set tools.load_video.model_name to a " +
			"video-capable model (for example google/gemini-2.5-pro through OpenRouter).",
	},
	{
		[]string{"too large", "payload", "413", "exceeds", "size limit"},
		"The video is too large to send. Use a shorter or lower-bitrate clip " +
			"(at most 15 MiB, which is 20 MiB once base64-encoded).",
	},
}

func videoError(err error) *ToolResult {
	msg := err.Error()
	advice := "The video could not be analyzed: " + msg
	low := strings.ToLower(msg)
find:
	for _, e := range videoErrors {
		for _, m := range e.markers {
			if strings.Contains(low, m) {
				advice = e.advice
				break find
			}
		}
	}
	r := videoFail("Error analyzing video: "+msg, advice)
	r.Err = err
	return r
}

func videoFail(errMsg, advice string) *ToolResult {
	return ErrorResult(videoJSON(false, errMsg, advice))
}

// videoJSON renders the tool output: indented, with non-ASCII text unescaped.
func videoJSON(ok bool, errMsg, analysis string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(struct {
		Success  bool   `json:"success"`
		Error    string `json:"error,omitempty"`
		Analysis string `json:"analysis"`
	}{ok, errMsg, analysis})
	return strings.TrimRight(buf.String(), "\n")
}
