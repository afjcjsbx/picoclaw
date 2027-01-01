package common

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
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/providers/internal/providerstest"
)

func writeMedia(t *testing.T, name string, size int) (path string, content []byte) {
	t.Helper()
	content = make([]byte, size)
	for i := range content {
		content[i] = byte(i*7 + i>>8) // not base64-friendly on purpose
	}
	path = filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, content
}

func dataURL(mime string, content []byte) string {
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(content)
}

func TestFileMediaRef_RoundTrip(t *testing.T) {
	for _, path := range []string{"/tmp/a b/c.png", `C:\media\c.png`, "/tmp/with:colon/x.png"} {
		ref, ok := ParseFileMediaRef(NewFileMediaRef("image/png", path))
		if !ok || ref.MIME != "image/png" || ref.Path != path {
			t.Errorf("%q round-tripped to (%q, %q, %v)", path, ref.MIME, ref.Path, ok)
		}
	}
	for _, bad := range []string{
		"", "data:image/png;base64,AA", "media://x", FileMediaScheme,
		FileMediaScheme + "image/png", FileMediaScheme + ":/p",
		FileMediaScheme + "image/png:/etc/passwd", // unsigned: must never be trusted
	} {
		if _, ok := ParseFileMediaRef(bad); ok {
			t.Errorf("%q must not parse", bad)
		}
	}
}

// A MIME type carrying JSON-escapable bytes must never be written raw into the
// request body: it is skipped instead of breaking Content-Length or injecting
// JSON fields.
func TestSerializeMessages_UnsafeMIMEFileMediaIsSkipped(t *testing.T) {
	path, _ := writeMedia(t, "a.png", 10)
	for _, mime := range []string{`image/png","x":"y`, "image/png\n", "image/é"} {
		ref := NewFileMediaRef(mime, path)
		v := map[string]any{"messages": SerializeMessages(
			[]Message{{Role: "user", Content: "q", Media: []string{ref}}})}
		data, _ := body(t, v)
		if !json.Valid(data) || bytes.Contains(data, []byte(`"x":"y`)) {
			t.Fatalf("unsafe MIME %q produced an invalid or injected body: %s", mime, data)
		}
		if parts := SerializeMessages([]Message{{Role: "user", Content: "q", Media: []string{ref}}})[0].(map[string]any)["content"].([]map[string]any); len(parts) != 1 {
			t.Fatalf("unsafe MIME %q produced %d parts, want text only", mime, len(parts))
		}
	}
}

// A literal pico-file entry (from a session, import, or hook) is not a valid
// ref: it must not make a provider open or read the path it names.
func TestFileMediaRef_ForgedEntryIsNotTrusted(t *testing.T) {
	path, _ := writeMedia(t, "secret.png", 100)
	forged := FileMediaScheme + "image/png:" + path
	out := SerializeMessages([]Message{{Role: "user", Content: "q", Media: []string{forged}}})
	if parts := out[0].(map[string]any)["content"].([]map[string]any); len(parts) != 1 {
		t.Fatalf("forged file entry produced %d parts, want text only", len(parts))
	}
	in := []Message{{Role: "user", Media: []string{forged, "media://x"}}}
	got := MaterializeFileMedia(in)
	if len(got[0].Media) != 1 || got[0].Media[0] != "media://x" {
		t.Fatalf("forged file entry survived materialization: %v", got[0].Media)
	}
}

// File media must reach the wire exactly like the same bytes as a data URL.
func TestSerializeMessages_FileMediaMatchesDataURL(t *testing.T) {
	cases := []struct {
		name, mime, audioFormat string
		size                    int
		unknownLength           bool
	}{
		{"a.png", "image/png", "", 10 << 10, false}, // below the data-URL streaming threshold
		{"b.png", "image/png", "", 300 << 10, false},
		{"c.mp4", "video/mp4", "", 200<<10 + 1, false}, // not a multiple of 3: padding
		{"d.wav", "audio/wav", "wav", 70<<10 + 2, false},
		{"d2.mp3", "audio/mpeg", "mp3", 70<<10 + 1, false},
		{"d3.wav", "audio/x-wav", "wav", 70<<10 + 2, false},
		{"d4.wav", "audio/wav", "", 0, true}, // empty audio is skipped by both paths
		{"e.png", "image/png", "", 0, false},
		{"f.png", "image/png; charset=utf-8", "", 10 << 10, false}, // safe space in a MIME parameter
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path, content := writeMedia(t, tc.name, tc.size)
			viaFile, n := body(t, map[string]any{"messages": SerializeMessages(
				[]Message{{Role: "user", Content: "q", Media: []string{NewFileMediaRef(tc.mime, path)}}})})
			viaURL, _ := body(t, map[string]any{"messages": SerializeMessages(
				[]Message{{Role: "user", Content: "q", Media: []string{dataURL(tc.mime, content)}}})})

			if tc.mime[:5] == "video" && !bytes.Contains(viaFile, []byte(`"video_url"`)) {
				t.Fatal("video must be sent as a video_url part")
			}
			if !bytes.Equal(viaFile, viaURL) {
				t.Fatalf("file body differs from the data URL body (%d vs %d bytes)", len(viaFile), len(viaURL))
			}
			if tc.unknownLength && n != -1 || !tc.unknownLength && n != int64(len(viaFile)) {
				t.Fatalf("body length = %d, want %d (unknown=%v)", n, len(viaFile), tc.unknownLength)
			}
			if tc.audioFormat != "" {
				// Audio is a bare base64 field plus a format, not a data URL.
				var v struct {
					Messages []struct {
						Content []struct {
							InputAudio struct {
								Data   string `json:"data"`
								Format string `json:"format"`
							} `json:"input_audio"`
						} `json:"content"`
					} `json:"messages"`
				}
				if err := json.Unmarshal(viaFile, &v); err != nil {
					t.Fatal(err)
				}
				got := v.Messages[0].Content[1].InputAudio
				if got.Format != tc.audioFormat || got.Data != base64.StdEncoding.EncodeToString(content) {
					t.Fatalf("input_audio = format %q, %d chars", got.Format, len(got.Data))
				}
			}
		})
	}
}

func TestSerializeMessages_VideoDataURLBecomesVideoPart(t *testing.T) {
	url := "data:video/mp4;base64," + providerstest.Base64(100<<10)
	out, _ := body(t, map[string]any{"messages": SerializeMessages([]Message{{Role: "user", Media: []string{url}}})})
	if !strings.Contains(string(out), `"type":"video_url"`) || !strings.Contains(string(out), url) {
		t.Fatal("a data:video URL must be sent as a video_url part")
	}
}

func TestSerializeMessages_UnusableFileMediaIsSkipped(t *testing.T) {
	path, _ := writeMedia(t, "x.bin", 10)
	out := SerializeMessages([]Message{{Role: "user", Content: "q", Media: []string{
		NewFileMediaRef("image/png", filepath.Join(t.TempDir(), "missing.png")),
		NewFileMediaRef("application/pdf", path),
	}}})
	if parts := out[0].(map[string]any)["content"].([]map[string]any); len(parts) != 1 {
		t.Fatalf("want only the text part, got %d parts", len(parts))
	}
}

func TestSerializeMessages_UnreadableFileMediaIsSkipped(t *testing.T) {
	locked := filepath.Join(t.TempDir(), "locked.png")
	if err := os.WriteFile(locked, []byte("png-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o600) })

	refs := []string{NewFileMediaRef("image/png", t.TempDir())}
	if f, err := os.Open(locked); err != nil {
		refs = append(refs, NewFileMediaRef("image/png", locked))
	} else {
		_ = f.Close() // running as root: permission bits cannot make it unreadable
	}
	out := SerializeMessages([]Message{{Role: "user", Content: "q", Media: refs}})
	if parts := out[0].(map[string]any)["content"].([]map[string]any); len(parts) != 1 {
		t.Fatalf("unreadable media produced %d parts, want text only", len(parts))
	}
}

func TestStreamedFile_PlainMarshalIsUnaffected(t *testing.T) {
	path, content := writeMedia(t, "a.png", 5000)
	data, err := json.Marshal(
		SerializeMessages([]Message{{Role: "user", Media: []string{NewFileMediaRef("image/png", path)}}}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), dataURL("image/png", content)) || strings.Contains(string(data), "pico-stream") {
		t.Fatal("json.Marshal outside NewJSONRequest must produce the real data URL")
	}
}

func TestNewJSONRequest_FileMediaHasExactLengthAndReplays(t *testing.T) {
	path, content := writeMedia(t, "clip.mp4", 400<<10)
	v := map[string]any{"messages": SerializeMessages(
		[]Message{{Role: "user", Content: "q", Media: []string{NewFileMediaRef("video/mp4", path)}}})}

	var gotLen int64
	var gotChunked bool
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotLen, gotChunked = r.ContentLength, len(r.TransferEncoding) > 0
		gotBody, _ = io.ReadAll(r.Body)
	}))
	defer srv.Close()

	req, err := NewJSONRequest(context.Background(), http.MethodPost, srv.URL, v, WithStreamedStrings())
	if err != nil {
		t.Fatal(err)
	}
	replay, _ := req.GetBody() // a retry or redirect reopens the file
	again, err := io.ReadAll(replay)
	if err != nil || int64(len(again)) != req.ContentLength {
		t.Fatalf("replay: %d bytes, err=%v, want %d", len(again), err, req.ContentLength)
	}
	_ = replay.Close()

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if gotChunked || gotLen != int64(len(gotBody)) || !bytes.Equal(gotBody, again) {
		t.Fatalf("server saw chunked=%v length=%d body=%d bytes, equal to replay=%v",
			gotChunked, gotLen, len(gotBody), bytes.Equal(gotBody, again))
	}
	if !strings.Contains(string(gotBody), dataURL("video/mp4", content)) {
		t.Fatal("the video did not arrive intact")
	}
}

// A replay keeps the size fixed when the request was built: a file that grew
// afterwards is still sent for the announced bytes, and a shrunken one fails
// explicitly instead of sending a shorter body.
func TestNewJSONRequest_FileMediaReplayKeepsFixedLength(t *testing.T) {
	path, _ := writeMedia(t, "clip.mp4", 200<<10)
	v := map[string]any{"messages": SerializeMessages(
		[]Message{{Role: "user", Content: "q", Media: []string{NewFileMediaRef("video/mp4", path)}}})}
	req, err := NewJSONRequest(context.Background(), http.MethodPost, "http://example.invalid", v, WithStreamedStrings())
	if err != nil {
		t.Fatal(err)
	}
	wantBody := readOpenedBody(t, req.GetBody)

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write(bytes.Repeat([]byte("x"), 50<<10))
	_ = f.Close()

	replay, err := req.GetBody()
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(replay)
	_ = replay.Close()
	if err != nil || len(got) != int(req.ContentLength) || !bytes.Equal(got, wantBody) || !json.Valid(got) {
		t.Fatalf("replay after growth: %d bytes (err=%v), ContentLength=%d, equal=%v",
			len(got), err, req.ContentLength, bytes.Equal(got, wantBody))
	}

	if err := os.Truncate(path, 10<<10); err != nil {
		t.Fatal(err)
	}
	replay, err = req.GetBody()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(replay); err == nil || !strings.Contains(err.Error(), "changed while the request was sent") {
		t.Fatalf("replay after shrink: err = %v", err)
	}
	_ = replay.Close()
}

func readOpenedBody(t *testing.T, open func() (io.ReadCloser, error)) []byte {
	t.Helper()
	r, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The point of the change: the file is never held in memory.
func TestStreamedFile_MemoryDoesNotDependOnFileSize(t *testing.T) {
	const size = 20 << 20
	path, _ := writeMedia(t, "big.mp4", size)
	v := map[string]any{"messages": SerializeMessages(
		[]Message{{Role: "user", Content: "q", Media: []string{NewFileMediaRef("video/mp4", path)}}})}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	r, n := jsonBody(v)
	written, err := io.Copy(io.Discard, r)
	_ = r.Close()
	runtime.ReadMemStats(&after)
	if err != nil || written != n || written < size {
		t.Fatalf("copied %d of %d bytes (err=%v)", written, n, err)
	}
	alloc := after.TotalAlloc - before.TotalAlloc
	t.Logf("sent a %d MiB file allocating %d KiB", size>>20, alloc>>10)
	const maxAlloc = 256 << 10
	if alloc > maxAlloc {
		t.Fatalf("allocated %d KiB sending a %d MiB file; want < %d KiB",
			alloc>>10, size>>20, maxAlloc>>10)
	}
}

func TestStreamedFile_VanishedFileFailsTheRequest(t *testing.T) {
	path, _ := writeMedia(t, "gone.png", 1000)
	v := map[string]any{"messages": SerializeMessages(
		[]Message{{Role: "user", Media: []string{NewFileMediaRef("image/png", path)}}})}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(NewStreamingJSONReader(v)); err == nil || !strings.Contains(err.Error(), "gone.png") {
		t.Fatalf("err = %v", err)
	}
}

func TestStreamedFile_FileThatShrinksFailsTheRequest(t *testing.T) {
	path, _ := writeMedia(t, "shrink.mp4", 200<<10)
	v := map[string]any{"messages": SerializeMessages(
		[]Message{{Role: "user", Media: []string{NewFileMediaRef("video/mp4", path)}}})}
	r, _ := jsonBody(v) // length is fixed here
	defer r.Close()
	if err := os.Truncate(path, 10<<10); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(r); err == nil || !strings.Contains(err.Error(), "changed while the request was sent") {
		t.Fatalf("err = %v", err)
	}
}

func TestStreamedFile_CloseReleasesTheFile(t *testing.T) {
	entries := func() int {
		for _, dir := range []string{"/proc/self/fd", "/dev/fd"} {
			if d, err := os.ReadDir(dir); err == nil {
				return len(d)
			}
		}
		return -1
	}
	if entries() < 0 {
		t.Skip("no fd listing on this platform")
	}
	path, _ := writeMedia(t, "fd.mp4", 500<<10)
	v := map[string]any{"messages": SerializeMessages(
		[]Message{{Role: "user", Media: []string{NewFileMediaRef("video/mp4", path)}}})}

	before := entries()
	r, _ := jsonBody(v)
	buf := make([]byte, 64<<10)
	if _, err := io.ReadFull(r, buf); err != nil { // abandon it half way, as an aborted request does
		t.Fatal(err)
	}
	if during := entries(); during <= before {
		t.Fatalf("expected the file to be open while streaming (%d vs %d)", during, before)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if after := entries(); after != before {
		t.Fatalf("file descriptor leaked: %d open before, %d after Close", before, after)
	}
}

func TestMaterializeFileMedia(t *testing.T) {
	path, content := writeMedia(t, "a.png", 3000)
	plain := []Message{{Role: "user", Media: []string{"media://x", "data:image/png;base64,AA"}}}
	if got := MaterializeFileMedia(plain); &got[0] != &plain[0] {
		t.Fatal("messages without file media must be returned as they are")
	}

	in := []Message{
		{Role: "user", Content: "keep"},
		{Role: "user", Media: []string{
			"media://x",
			NewFileMediaRef("image/png", path),
			NewFileMediaRef("image/png", filepath.Join(t.TempDir(), "missing.png")),
		}},
	}
	snapshot := in[1].Media[1]
	out := MaterializeFileMedia(in)
	if want := []string{"media://x", dataURL("image/png", content)}; len(out[1].Media) != 2 ||
		out[1].Media[0] != want[0] || out[1].Media[1] != want[1] {
		t.Fatalf("materialized media = %d entries", len(out[1].Media))
	}
	if out[0].Content != "keep" || in[1].Media[1] != snapshot {
		t.Fatal("input messages must not be modified")
	}
}

// The announced length is fixed when the body is built: a file that grows
// afterwards must not make the body longer than its Content-Length.
func TestStreamedFile_FileThatGrowsKeepsTheAnnouncedLength(t *testing.T) {
	path, _ := writeMedia(t, "grow.mp4", 100<<10)
	v := map[string]any{"messages": SerializeMessages(
		[]Message{{Role: "user", Media: []string{NewFileMediaRef("video/mp4", path)}}})}
	r, n := jsonBody(v)
	defer r.Close()

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write(bytes.Repeat([]byte("x"), 50<<10))
	_ = f.Close()

	got, err := io.ReadAll(r)
	if err != nil || int64(len(got)) != n {
		t.Fatalf("read %d bytes (err=%v), announced %d", len(got), err, n)
	}
	if !json.Valid(got) {
		t.Fatal("body is not valid JSON")
	}
}
