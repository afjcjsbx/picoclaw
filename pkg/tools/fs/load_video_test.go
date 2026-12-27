package fstools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/media"
)

// mp4Head is enough of an ISO-BMFF header for content sniffing.
var mp4Head = []byte{
	0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm',
	0, 0, 2, 0, 'i', 's', 'o', 'm', 'm', 'p', '4', '1',
}

func fakeVideo(size int) []byte {
	b := make([]byte, size)
	copy(b, mp4Head)
	for i := len(mp4Head); i < size; i++ {
		b[i] = byte(i * 31)
	}
	return b
}

// videoCall is one request seen by the fake model endpoint.
type videoCall struct {
	body          []byte
	contentLength int64
	chunked       bool
	auth          string
}

type videoCalls struct {
	mu   sync.Mutex
	list []videoCall
}

func (c *videoCalls) add(v videoCall) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.list = append(c.list, v)
}

func (c *videoCalls) all() []videoCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]videoCall(nil), c.list...)
}

// fakeVideoModel serves chat completions; reply(n) is the n-th (1-based) response.
func fakeVideoModel(t *testing.T, reply func(n int, w http.ResponseWriter)) (string, *videoCalls) {
	t.Helper()
	var (
		calls videoCalls
		n     atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		calls.add(videoCall{
			body: body, contentLength: r.ContentLength,
			chunked: len(r.TransferEncoding) > 0, auth: r.Header.Get("Authorization"),
		})
		reply(int(n.Add(1)), w)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &calls
}

func answer(text string) func(int, http.ResponseWriter) {
	return func(_ int, w http.ResponseWriter) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": text}}},
		})
	}
}

func newVideoTool(t *testing.T, apiBase string) *LoadVideoTool {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Tools.LoadVideo.ModelName = "vid"
	cfg.ModelList = []*config.ModelConfig{{
		ModelName: "vid",
		Model:     "openrouter/google/gemini-2.5-pro",
		APIBase:   apiBase,
		APIKeys:   config.SimpleSecureStrings("k"),
	}}
	return NewLoadVideoTool(cfg, t.TempDir(), false)
}

func runVideo(tool *LoadVideoTool, src string) (*ToolResult, map[string]any) {
	res := tool.Execute(context.Background(), map[string]any{"video_url": src, "question": "what happens?"})
	var out map[string]any
	_ = json.Unmarshal([]byte(res.ForLLM), &out)
	return res, out
}

func writeVideo(t *testing.T, dir, name string, content []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// requestParts decodes the streamed request and returns the model, the
// prompt text and the raw data URL.
func requestParts(t *testing.T, c videoCall) (model string, temp float64, text, dataURL string) {
	t.Helper()
	var req struct {
		Model       string  `json:"model"`
		Temperature float64 `json:"temperature"`
		Messages    []struct {
			Content []struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				VideoURL struct {
					URL string `json:"url"`
				} `json:"video_url"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(c.body, &req); err != nil {
		t.Fatalf("request is not valid JSON: %v", err)
	}
	parts := req.Messages[0].Content
	if len(parts) != 2 || parts[0].Type != "text" || parts[1].Type != "video_url" {
		t.Fatalf("unexpected content parts: %+v", parts)
	}
	return req.Model, req.Temperature, parts[0].Text, parts[1].VideoURL.URL
}

func sentDataURL(t *testing.T, c videoCall) string {
	t.Helper()
	_, _, _, u := requestParts(t, c) //nolint:dogsled // only the URL matters here
	return u
}

func TestLoadVideo_LocalMP4(t *testing.T) {
	video := fakeVideo(2<<20 + 5) // not a multiple of 3: exercises base64 padding
	base, calls := fakeVideoModel(t, answer("A cat jumps. è <b>"))
	tool := newVideoTool(t, base)
	file := writeVideo(t, t.TempDir(), "clip.mp4", video)

	res, out := runVideo(tool, "file://"+file)
	if res.IsError || out["success"] != true || out["analysis"] != "A cat jumps. è <b>" {
		t.Fatalf("unexpected result: %s", res.ForLLM)
	}
	if !strings.Contains(res.ForLLM, "è <b>") || !strings.Contains(res.ForLLM, "\n  \"") {
		t.Fatalf("output must be indented with unescaped text: %q", res.ForLLM)
	}

	c := calls.all()[0]
	if c.chunked || c.contentLength != int64(len(c.body)) {
		t.Fatalf("body must carry an exact Content-Length: chunked=%v cl=%d len=%d",
			c.chunked, c.contentLength, len(c.body))
	}
	if c.auth != "Bearer k" {
		t.Fatalf("auth header = %q", c.auth)
	}
	model, temp, text, dataURL := requestParts(t, c)
	if model != "google/gemini-2.5-pro" || temp != 0.1 {
		t.Fatalf("model=%q temperature=%v", model, temp)
	}
	if !strings.HasPrefix(text, "Fully describe and explain everything happening in this video,") ||
		!strings.HasSuffix(text, "Then answer the following question:\n\nwhat happens?") {
		t.Fatalf("prompt = %q", text)
	}
	encoded, ok := strings.CutPrefix(dataURL, "data:video/mp4;base64,")
	if !ok {
		t.Fatalf("data URL = %.40s", dataURL)
	}
	if got, err := base64.StdEncoding.DecodeString(encoded); err != nil || !bytes.Equal(got, video) {
		t.Fatalf("video did not round-trip (err=%v)", err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal("the user's file must not be removed")
	}
}

func TestLoadVideo_MIMEPerContainer(t *testing.T) {
	ebml := func(doctype string) []byte {
		return append([]byte{0x1A, 0x45, 0xDF, 0xA3, 0x9F, 0x42, 0x82, 0x88}, []byte(doctype+"\x00\x00\x00\x00")...)
	}
	cases := []struct {
		name    string
		content []byte
		want    string
	}{
		{"a.mp4", fakeVideo(64), "video/mp4"},
		{"a.webm", ebml("webm"), "video/webm"},
		{"a.mkv", ebml("matroska"), "video/mp4"},
		{"a.mpg", []byte{0, 0, 1, 0xBA, 0x44, 0, 4, 0, 4, 1, 0, 0, 0, 0, 0, 0}, "video/mpeg"},
		{"a.mov", []byte{0, 0, 0, 0x14, 'f', 't', 'y', 'p', 'q', 't', ' ', ' ', 0, 0, 0, 0, 0, 0, 0, 0}, "video/mov"},
		{"a.avi", append([]byte("RIFF\x00\x00\x00\x00AVI LIST"), make([]byte, 16)...), "video/mp4"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base, calls := fakeVideoModel(t, answer("ok"))
			res, _ := runVideo(newVideoTool(t, base), writeVideo(t, t.TempDir(), tc.name, tc.content))
			if res.IsError {
				t.Fatalf("unexpected error: %s", res.ForLLM)
			}
			if u := sentDataURL(t, calls.all()[0]); !strings.HasPrefix(u, "data:"+tc.want+";base64,") {
				t.Fatalf("data URL = %.30s, want mime %s", u, tc.want)
			}
		})
	}
}

func TestLoadVideo_RejectsBeforeCallingModel(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "big.mp4")
	f, _ := os.Create(big)
	_ = f.Truncate(videoMaxBytes + 1) // sparse: no real disk or RAM
	_ = f.Close()

	cases := []struct{ name, path, want string }{
		{"unsupported extension", writeVideo(t, dir, "a.txt", fakeVideo(64)), "unsupported video format"},
		{"renamed .env", writeVideo(t, dir, "dotenv.mp4", []byte("SECRET=1\nTOKEN=abc\n")), "not a video"},
		{"over the size limit", big, "too large"},
		{"missing file", filepath.Join(dir, "nope.mp4"), "file not found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base, calls := fakeVideoModel(t, answer("x"))
			res, out := runVideo(newVideoTool(t, base), tc.path)
			if !res.IsError || out["success"] != false || !strings.Contains(res.ForLLM, tc.want) {
				t.Fatalf("want error containing %q, got: %s", tc.want, res.ForLLM)
			}
			if len(calls.all()) != 0 {
				t.Fatal("the model must not be called")
			}
		})
	}
}

func TestLoadVideo_RequiresBothArguments(t *testing.T) {
	tool := newVideoTool(t, "http://unused.invalid")
	for _, args := range []map[string]any{{}, {"video_url": "a.mp4"}, {"question": "q"}} {
		if res := tool.Execute(context.Background(), args); !res.IsError || !strings.Contains(res.ForLLM, "required") {
			t.Fatalf("args %v: %s", args, res.ForLLM)
		}
	}
}

func allowAll() bool { return true }

// leftovers counts download temp files still on disk.
func leftovers(t *testing.T) int {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(media.TempDir(), "load_video-*"))
	return len(m)
}

func TestLoadVideo_URLDownloadFollowsRedirect(t *testing.T) {
	video := fakeVideo(300 << 10)
	var sawAccept string
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/clip", http.StatusFound)
			return
		}
		sawAccept = r.Header.Get("Accept")
		_, _ = w.Write(video) // no extension in the URL: the sniffed type decides
	}))
	defer origin.Close()
	base, calls := fakeVideoModel(t, answer("done"))
	tool := newVideoTool(t, base)
	tool.allowPrivateHosts = allowAll
	before := leftovers(t)

	res, out := runVideo(tool, origin.URL+"/start")
	if res.IsError || out["analysis"] != "done" {
		t.Fatalf("unexpected result: %s", res.ForLLM)
	}
	if sawAccept != "video/*,*/*;q=0.8" {
		t.Fatalf("Accept = %q", sawAccept)
	}
	u := sentDataURL(t, calls.all()[0])
	if got, _ := base64.StdEncoding.DecodeString(
		strings.TrimPrefix(u, "data:video/mp4;base64,"),
	); !bytes.Equal(
		got,
		video,
	) {
		t.Fatal("downloaded bytes were not sent intact")
	}
	if n := leftovers(t); n != before {
		t.Fatalf("download not cleaned up: %d leftover files", n-before)
	}
}

func TestLoadVideo_URLBlockedTargets(t *testing.T) {
	base, calls := fakeVideoModel(t, answer("x"))
	tool := newVideoTool(t, base)
	for _, u := range []string{
		"http://localhost/a.mp4",
		"http://127.0.0.1:8080/a.mp4",
		"http://10.0.0.5/a.mp4",
		"http://192.168.1.10/a.mp4",
		"http://169.254.169.254/latest/meta-data",
		"http://[::1]/a.mp4",
	} {
		if res, _ := runVideo(tool, u); !res.IsError || !strings.Contains(res.ForLLM, "private") {
			t.Errorf("%s: want private-host rejection, got %s", u, res.ForLLM)
		}
	}
	if len(calls.all()) != 0 {
		t.Fatal("the model must not be called")
	}
}

func TestLoadVideo_RedirectToMetadataRefused(t *testing.T) {
	var redirected atomic.Bool
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Store(true)
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer origin.Close()
	tool := newVideoTool(t, "http://unused.invalid")
	// The loopback origin is allowed only until it has issued the redirect, so
	// the guard must be the thing that stops the second hop.
	tool.allowPrivateHosts = func() bool { return !redirected.Load() }

	res, _ := runVideo(tool, origin.URL+"/a.mp4")
	if !res.IsError || !strings.Contains(res.ForLLM, "redirect target is private") {
		t.Fatalf("want redirect refusal, got: %s", res.ForLLM)
	}
}

func TestLoadVideo_DownloadRetryPolicy(t *testing.T) {
	videoFetchBackoff = time.Millisecond
	t.Cleanup(func() { videoFetchBackoff = 2 * time.Second })
	video := fakeVideo(1 << 10)

	serve := func(t *testing.T, status func(n int) int) (*httptest.Server, *atomic.Int32) {
		var n atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if s := status(int(n.Add(1))); s != http.StatusOK {
				w.WriteHeader(s)
				return
			}
			_, _ = w.Write(video)
		}))
		t.Cleanup(srv.Close)
		return srv, &n
	}
	run := func(t *testing.T, srv *httptest.Server) *ToolResult {
		base, _ := fakeVideoModel(t, answer("ok"))
		tool := newVideoTool(t, base)
		tool.allowPrivateHosts = allowAll
		res, _ := runVideo(tool, srv.URL+"/a.mp4")
		return res
	}

	t.Run("5xx is retried until it succeeds", func(t *testing.T) {
		srv, n := serve(t, func(n int) int {
			if n < 3 {
				return http.StatusServiceUnavailable
			}
			return http.StatusOK
		})
		if res := run(t, srv); res.IsError || n.Load() != 3 {
			t.Fatalf("attempts=%d result=%s", n.Load(), res.ForLLM)
		}
	})
	t.Run("gives up after three attempts", func(t *testing.T) {
		srv, n := serve(t, func(int) int { return http.StatusBadGateway })
		if res := run(t, srv); !res.IsError || n.Load() != 3 || !strings.Contains(res.ForLLM, "HTTP 502") {
			t.Fatalf("attempts=%d result=%s", n.Load(), res.ForLLM)
		}
	})
	t.Run("4xx is final", func(t *testing.T) {
		srv, n := serve(t, func(int) int { return http.StatusNotFound })
		if res := run(t, srv); !res.IsError || n.Load() != 1 {
			t.Fatalf("attempts=%d result=%s", n.Load(), res.ForLLM)
		}
	})
}

func TestLoadVideo_DownloadRefusals(t *testing.T) {
	before := leftovers(t)
	cases := []struct {
		name, want string
		handler    http.HandlerFunc
	}{
		{"html page", "not a video", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "<html><body>watch this on our site</body></html>")
		}},
		{"declared too large", "too large", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "99999999")
			w.WriteHeader(http.StatusOK)
		}},
		{"undeclared too large", "too large", func(w http.ResponseWriter, _ *http.Request) {
			// Chunked: only the counted bytes can enforce the cap.
			_, _ = w.Write(mp4Head)
			w.(http.Flusher).Flush()
			chunk := make([]byte, 1<<20)
			for i := 0; i <= videoMaxBytes>>20; i++ {
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			base, calls := fakeVideoModel(t, answer("x"))
			tool := newVideoTool(t, base)
			tool.allowPrivateHosts = allowAll
			res, _ := runVideo(tool, srv.URL+"/a.mp4")
			if !res.IsError || !strings.Contains(res.ForLLM, tc.want) {
				t.Fatalf("want %q, got: %s", tc.want, res.ForLLM)
			}
			if len(calls.all()) != 0 || leftovers(t) != before {
				t.Fatalf("model calls=%d, leftover files=%d", len(calls.all()), leftovers(t)-before)
			}
		})
	}
}

func TestLoadVideo_EmptyAnswerIsRetriedOnce(t *testing.T) {
	file := writeVideo(t, t.TempDir(), "a.mp4", fakeVideo(256))

	t.Run("second answer used", func(t *testing.T) {
		base, calls := fakeVideoModel(t, func(n int, w http.ResponseWriter) {
			if n == 1 {
				answer("  ")(n, w)
				return
			}
			answer("late answer")(n, w)
		})
		res, out := runVideo(newVideoTool(t, base), file)
		if res.IsError || out["analysis"] != "late answer" || len(calls.all()) != 2 {
			t.Fatalf("calls=%d result=%s", len(calls.all()), res.ForLLM)
		}
	})
	t.Run("still empty is an error", func(t *testing.T) {
		base, calls := fakeVideoModel(t, answer(""))
		res, out := runVideo(newVideoTool(t, base), file)
		if !res.IsError || out["success"] != false || len(calls.all()) != 2 {
			t.Fatalf("calls=%d result=%s", len(calls.all()), res.ForLLM)
		}
	})
	t.Run("reasoning-only answer is extracted", func(t *testing.T) {
		base, _ := fakeVideoModel(t, func(_ int, w http.ResponseWriter) {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"","reasoning":"thought text"}}]}`)
		})
		if _, out := runVideo(newVideoTool(t, base), file); out["analysis"] != "thought text" {
			t.Fatalf("analysis = %v", out["analysis"])
		}
	})
}

func TestLoadVideo_ProviderErrorsAreClassified(t *testing.T) {
	file := writeVideo(t, t.TempDir(), "a.mp4", fakeVideo(256))
	cases := []struct {
		status int
		body   string
		want   string
	}{
		{402, `{"error":"payment required"}`, "billing"},
		{400, `{"error":{"message":"this model does not support video input"}}`, "does not accept video"},
		{413, `request entity too large`, "too large to send"},
		{500, `{"error":"boom"}`, "could not be analyzed"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			base, calls := fakeVideoModel(t, func(_ int, w http.ResponseWriter) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			res, out := runVideo(newVideoTool(t, base), file)
			if !res.IsError || !strings.Contains(out["analysis"].(string), tc.want) {
				t.Fatalf("result: %s", res.ForLLM)
			}
			if !strings.HasPrefix(out["error"].(string), "Error analyzing video: ") || len(calls.all()) != 1 {
				t.Fatalf("error=%v calls=%d (only empty answers are retried)", out["error"], len(calls.all()))
			}
		})
	}
}

func TestLoadVideo_ModelSelection(t *testing.T) {
	file := writeVideo(t, t.TempDir(), "a.mp4", fakeVideo(64))

	t.Run("anthropic model refused", func(t *testing.T) {
		tool := newVideoTool(t, "http://unused.invalid")
		tool.cfg.ModelList[0].Model = "anthropic/claude-sonnet-4"
		if res, _ := runVideo(tool, file); !res.IsError || !strings.Contains(res.ForLLM, "OpenAI-compatible") {
			t.Fatalf("result: %s", res.ForLLM)
		}
	})
	t.Run("unknown model", func(t *testing.T) {
		tool := newVideoTool(t, "http://unused.invalid")
		tool.cfg.Tools.LoadVideo.ModelName = "ghost"
		if res, _ := runVideo(
			tool,
			file,
		); !res.IsError ||
			!strings.Contains(res.ForLLM, "tools.load_video.model_name") {
			t.Fatalf("result: %s", res.ForLLM)
		}
	})
	t.Run("temperature override", func(t *testing.T) {
		base, calls := fakeVideoModel(t, answer("ok"))
		tool := newVideoTool(t, base)
		temp := 0.7
		tool.cfg.Tools.LoadVideo.Temperature = &temp
		runVideo(tool, file)
		if _, got, _, _ := requestParts(t, calls.all()[0]); got != 0.7 {
			t.Fatalf("temperature = %v", got)
		}
	})
}

func TestLoadVideo_ParallelSafety(t *testing.T) {
	tool := NewLoadVideoTool(nil, t.TempDir(), false)
	if s := tool.ParallelSafety(map[string]any{"video_url": "https://x.test/a.mp4"}); !s.Safe || len(s.Paths) != 0 {
		t.Fatalf("url = %+v", s)
	}
	s := tool.ParallelSafety(map[string]any{"video_url": "file://" + filepath.Join(tool.workspace, "a.mp4")})
	if !s.Safe || len(s.Paths) != 1 || s.Paths[0].Write {
		t.Fatalf("local = %+v", s)
	}
}

// A max-size clip is streamed file → base64 → socket: allocation stays near
// the copy buffers, nowhere near the 20 MiB data URL (nor its 2-3x JSON copies).
func TestLoadVideo_UploadDoesNotBufferTheClip(t *testing.T) {
	var sent atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		sent.Store(n)
		answer("ok")(1, w)
	}))
	defer srv.Close()
	file := writeVideo(t, t.TempDir(), "max.mp4", fakeVideo(videoMaxBytes))
	tool := newVideoTool(t, srv.URL)

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	res, _ := runVideo(tool, file)
	runtime.ReadMemStats(&after)

	if res.IsError || sent.Load() < videoMaxBase64 {
		t.Fatalf("sent=%d result=%s", sent.Load(), res.ForLLM)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 4<<20 {
		t.Fatalf("allocated %d KiB while streaming a %d MiB payload", alloc>>10, videoMaxBase64>>20)
	}
}
