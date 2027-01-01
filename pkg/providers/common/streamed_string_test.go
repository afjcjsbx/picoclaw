package common

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/providers/internal/providerstest"
)

func bigMessages() []Message {
	return []Message{
		{Role: "system", Content: `system "quoted" <b>&</b> é ` + " "},
		{Role: "user", Content: "look", Media: []string{
			"data:image/png;base64," + providerstest.Base64(200<<10),
			"data:audio/wav;base64," + providerstest.Base64(100<<10),
			"data:image/jpeg;base64," + providerstest.Base64(1000), // below the threshold: stays a plain string
		}},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: "again", Media: []string{"data:image/png;base64," + providerstest.Base64(80<<10)}},
	}
}

func body(t *testing.T, v any) ([]byte, int64) {
	t.Helper()
	r, n := jsonBody(v)
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return data, n
}

func TestStreamedBody_BodyMatchesPlainEncoding(t *testing.T) {
	v := map[string]any{
		"model":    "m",
		"messages": SerializeMessages(bigMessages()),
		"tools":    []any{map[string]any{"a": 1}},
	}
	got, n := body(t, v)

	var want bytes.Buffer
	if err := json.NewEncoder(&want).Encode(v); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want.Bytes()) {
		t.Fatalf("streamed body differs from the plain encoding (%d vs %d bytes)", len(got), want.Len())
	}
	if n != int64(len(got)) {
		t.Fatalf("length = %d, body = %d bytes", n, len(got))
	}
	if !json.Valid(got) {
		t.Fatal("body is not valid JSON")
	}
}

func TestStreamedBody_StreamsOnlyLargeEscapeFreeStrings(t *testing.T) {
	big := "data:image/png;base64," + providerstest.Base64(100<<10)
	hostile := "data:image/png;base64," + providerstest.Base64(100<<10) + `"},{"x":"`
	small := "data:image/png;base64,AAAA"
	out := SerializeMessages([]Message{{Role: "user", Media: []string{big, small, hostile}}})
	parts := out[0].(map[string]any)["content"].([]map[string]any)
	url := func(i int) any { return parts[i]["image_url"].(map[string]any)["url"] }

	if s, ok := url(0).(string); !ok || s != big {
		t.Errorf("SerializeMessages must keep plain strings, got %T", url(0))
	}
	if s, ok := url(1).(string); !ok || s != small {
		t.Errorf("small data URL must stay a plain string, got %T", url(1))
	}
	if s, ok := url(2).(string); !ok || s != hostile {
		t.Errorf("escapable data URL must stay a plain string, got %T", url(2))
	}

	if got, n := body(t, map[string]any{"messages": out}); n != int64(len(got)) {
		t.Errorf("large safe string was not streamed: length = %d", n)
	}
	plain := SerializeMessages([]Message{{Role: "user", Media: []string{small, hostile}}})
	if _, n := body(t, map[string]any{"messages": plain}); n != -1 {
		t.Errorf("plain-only request should stay on the pipe, length = %d", n)
	}
}

func TestStreamedBody_WiderSafeHeaderAndBase64Characters(t *testing.T) {
	big := "data:image/svg+xml;charset=utf-8;name=a@b?c[1]!$'()*^|%20~,base64," +
		strings.Repeat("QUJD+/=", 20<<10)
	got, n := body(t, map[string]any{"s": big})
	if n != int64(len(got)) {
		t.Fatalf("safe header characters were not streamed: length = %d", n)
	}
	var decoded map[string]string
	if err := json.Unmarshal(got, &decoded); err != nil || decoded["s"] != big {
		t.Fatalf("streamed body changed the string (err=%v)", err)
	}
}

func TestStreamedBody_RejectsStringsNeedingEscaping(t *testing.T) {
	for _, bad := range []string{"<", ">", "&", `"`, `\`, "\t", "\x01", "é", "\u2028"} {
		s := strings.Repeat("A", 100<<10) + bad
		got, n := body(t, map[string]any{"s": s})
		if n != -1 {
			t.Errorf("string with %q was streamed (length = %d)", bad, n)
		}
		if !json.Valid(got) {
			t.Errorf("body for %q is not valid JSON", bad)
		}
	}
}

func TestStreamedBody_StreamsStringsAtAnyNestingDepth(t *testing.T) {
	big := providerstest.Base64(100 << 10)
	var v any = map[string]any{"s": big}
	for range 64 {
		v = map[string]any{"nested": v}
	}
	got, n := body(t, v)
	if n != int64(len(got)) {
		t.Fatalf("deeply nested string was not streamed: length = %d", n)
	}
	var want bytes.Buffer
	if err := json.NewEncoder(&want).Encode(v); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want.Bytes()) {
		t.Fatal("deeply nested streamed body differs from the plain encoding")
	}
}

func TestStreamedBody_CycleFallsBackAndReportsError(t *testing.T) {
	v := map[string]any{"s": providerstest.Base64(100 << 10)}
	v["self"] = v
	r, n := jsonBody(v)
	defer r.Close()
	if n != -1 {
		t.Fatalf("cyclic request length = %d, want -1", n)
	}
	if _, err := io.ReadAll(r); err == nil ||
		!strings.Contains(err.Error(), "serializing request body") {
		t.Fatalf("cyclic request err = %v", err)
	}
}

func TestSerializeMessages_PlainMarshalIsUnaffected(t *testing.T) {
	big := "data:image/png;base64," + providerstest.Base64(100<<10)
	data, err := json.Marshal(SerializeMessages([]Message{{Role: "user", Media: []string{big}}}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), big) || strings.Contains(string(data), "pico-stream") {
		t.Fatal("json.Marshal must produce the real string, never a placeholder")
	}
}

func TestStreamedBody_ConcurrentEncodingsAreIndependent(t *testing.T) {
	big := providerstest.Base64(100 << 10)
	v := map[string]any{"blob": big, "n": 1}

	var wg sync.WaitGroup
	errs := make(chan string, 32)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 {
				r, n := jsonBody(v)
				got, err := io.ReadAll(r)
				_ = r.Close()
				if err != nil || n != int64(len(got)) {
					errs <- "streamed body failed"
					return
				}
				var decoded map[string]any
				if decodeErr := json.Unmarshal(got, &decoded); decodeErr != nil || decoded["blob"] != big {
					errs <- "streamed body has wrong blob"
					return
				}
				plain, plainErr := json.Marshal(v)
				if plainErr != nil || !bytes.Contains(plain, []byte(big)) ||
					bytes.Contains(plain, []byte("pico-stream")) {
					errs <- "plain json.Marshal saw a placeholder"
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}
}

func TestStreamedBody_StreamsLargeInputAudioData(t *testing.T) {
	audioData := providerstest.Base64(100 << 10)
	audioURL := "data:audio/ogg;base64," + audioData
	v := map[string]any{
		"messages": SerializeMessages([]Message{{Role: "user", Content: "hi", Media: []string{audioURL}}}),
	}
	got, n := body(t, v)
	if n != int64(len(got)) {
		t.Fatalf("large input_audio data was not streamed: length = %d", n)
	}
	var decoded struct {
		Messages []struct {
			Content []struct {
				Type       string `json:"type"`
				InputAudio struct {
					Data   string `json:"data"`
					Format string `json:"format"`
				} `json:"input_audio"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatalf("body is not valid JSON: %v", err)
	}
	part := decoded.Messages[0].Content[1]
	if part.Type != "input_audio" || part.InputAudio.Data != audioData || part.InputAudio.Format != "ogg" {
		t.Fatalf("audio part did not survive intact")
	}
}

func TestStreamedBody_ForgedPlaceholderInContentIsHarmless(t *testing.T) {
	v := map[string]any{
		"text": `"~pico-stream:0000000000000000:1~"`,
		"blob": providerstest.Base64(100 << 10),
	}
	got, n := body(t, v)
	var decoded map[string]string
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatalf("body is not valid JSON: %v", err)
	}
	if decoded["blob"] != providerstest.Base64(100<<10) || decoded["text"] != `"~pico-stream:0000000000000000:1~"` ||
		n != int64(len(got)) {
		t.Fatal("forged placeholder text altered the body")
	}
}

type duplicatingString struct{ S string }

func (d duplicatingString) MarshalJSON() ([]byte, error) {
	quoted, err := json.Marshal(d.S)
	if err != nil {
		return nil, err
	}
	return []byte(`{"a":` + string(quoted) + `,"b":` + string(quoted) + `}`), nil
}

func TestStreamedBody_FallsBackWhenPlaceholderIsNotUnique(t *testing.T) {
	big := providerstest.Base64(100 << 10)
	v := map[string]any{"dup": duplicatingString{S: big}}
	got, n := body(t, v)
	var decoded map[string]map[string]string
	if err := json.Unmarshal(got, &decoded); err != nil ||
		decoded["dup"]["a"] != big || decoded["dup"]["b"] != big {
		t.Fatalf("fallback body is wrong (err=%v)", err)
	}
	if n != -1 {
		t.Fatalf("fallback length = %d, want -1 (unknown)", n)
	}
}

func TestStreamedBody_EncodeErrorStillReachesReader(t *testing.T) {
	v := map[string]any{"blob": providerstest.Base64(100 << 10), "bad": make(chan int)}
	if _, err := io.ReadAll(NewStreamingJSONReader(v)); err == nil ||
		!strings.Contains(err.Error(), "serializing request body") {
		t.Fatalf("err = %v", err)
	}
}

func TestNewJSONRequest_StreamedBodyHasExactLengthAndReplays(t *testing.T) {
	v := map[string]any{"messages": SerializeMessages(bigMessages())}
	want, _ := body(t, v)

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
	if req.ContentLength != int64(len(want)) {
		t.Fatalf("req.ContentLength = %d, want %d", req.ContentLength, len(want))
	}
	replay, err := req.GetBody()
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := io.ReadAll(replay); !bytes.Equal(again, want) {
		t.Fatal("GetBody replay differs from the original body")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if gotChunked || gotLen != int64(len(want)) || !bytes.Equal(gotBody, want) {
		t.Fatalf("server saw chunked=%v length=%d (want %d), body equal=%v",
			gotChunked, gotLen, len(want), bytes.Equal(gotBody, want))
	}
}

func TestNewJSONRequest_ReplaysStreamedBodyOn307And308(t *testing.T) {
	v := map[string]any{"messages": SerializeMessages(bigMessages())}
	want, _ := body(t, v)
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		var gotBody []byte
		var gotLen int64
		var chunked bool
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotLen, chunked = r.ContentLength, len(r.TransferEncoding) > 0
			gotBody, _ = io.ReadAll(r.Body)
		}))
		redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			http.Redirect(w, r, target.URL, status)
		}))

		req, err := NewJSONRequest(context.Background(), http.MethodPost, redirect.URL, v, WithStreamedStrings())
		if err != nil {
			t.Fatal(err)
		}
		resp, err := redirect.Client().Do(req)
		if err != nil {
			redirect.Close()
			target.Close()
			t.Fatalf("status %d: %v", status, err)
		}
		_ = resp.Body.Close()
		redirect.Close()
		target.Close()
		if chunked || gotLen != int64(len(want)) || !bytes.Equal(gotBody, want) {
			t.Fatalf("status %d: target saw chunked=%v length=%d (want %d), body equal=%v",
				status, chunked, gotLen, len(want), bytes.Equal(gotBody, want))
		}
	}
}

func TestNewJSONRequest_GetBodyUpdatesContentLength(t *testing.T) {
	v := map[string]any{"s": providerstest.Base64(100 << 10)}
	req, err := NewJSONRequest(
		context.Background(), http.MethodPost, "http://example.invalid", v, WithStreamedStrings(),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer req.Body.Close()
	first := req.ContentLength
	if first <= 0 {
		t.Fatalf("initial ContentLength = %d, want a known length", first)
	}

	v["s"] = providerstest.Base64(80 << 10)
	replay, err := req.GetBody()
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(replay)
	_ = replay.Close()
	if err != nil {
		t.Fatal(err)
	}
	if req.ContentLength != int64(len(got)) || req.ContentLength == first {
		t.Fatalf("ContentLength = %d after replay of %d bytes (first %d)",
			req.ContentLength, len(got), first)
	}

	v["s"] = "small"
	replay, err = req.GetBody()
	if err != nil {
		t.Fatal(err)
	}
	got, err = io.ReadAll(replay)
	_ = replay.Close()
	if err != nil {
		t.Fatal(err)
	}
	if req.ContentLength != 0 || !json.Valid(got) {
		t.Fatalf("fallback replay ContentLength = %d, valid=%v", req.ContentLength, json.Valid(got))
	}
}

func TestNewJSONRequest_DefaultDoesNotStreamLargeStrings(t *testing.T) {
	big := providerstest.Base64(100 << 10)
	req, err := NewJSONRequest(context.Background(), http.MethodPost, "http://example.invalid",
		map[string]any{"s": big})
	if err != nil {
		t.Fatal(err)
	}
	defer req.Body.Close()
	if req.ContentLength != 0 {
		t.Fatalf("default ContentLength = %d, want 0 (chunked pipe)", req.ContentLength)
	}
	replay, err := req.GetBody()
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(replay)
	_ = replay.Close()
	if err != nil || !bytes.Contains(got, []byte(big)) || req.ContentLength != 0 {
		t.Fatalf("default replay differs (err=%v, ContentLength=%d)", err, req.ContentLength)
	}
}

func TestNewJSONRequest_NoStreamedStringKeepsChunkedPipe(t *testing.T) {
	v := map[string]any{"a": "b"}
	var want bytes.Buffer
	if err := json.NewEncoder(&want).Encode(v); err != nil {
		t.Fatal(err)
	}
	var gotBody []byte
	var serverSawChunked bool
	var serverContentLength int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serverSawChunked = len(r.TransferEncoding) > 0
		serverContentLength = r.ContentLength
		gotBody, _ = io.ReadAll(r.Body)
	}))
	defer srv.Close()

	req, err := NewJSONRequest(context.Background(), http.MethodPost, srv.URL, v)
	if err != nil {
		t.Fatal(err)
	}
	if req.ContentLength != 0 {
		t.Fatalf("ContentLength = %d, want 0 (unknown) for the pipe path", req.ContentLength)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if !serverSawChunked || serverContentLength != -1 {
		t.Fatalf("server saw chunked=%v ContentLength=%d, want chunked with unknown length",
			serverSawChunked, serverContentLength)
	}
	if !bytes.Equal(gotBody, want.Bytes()) {
		t.Fatal("chunked pipe body differs from plain encoding")
	}
}

// The point of the change: the encoder no longer holds a second copy.
func TestStreamedBody_DoesNotCopyThePayload(t *testing.T) {
	const payload = 20 << 20
	data := "data:image/png;base64," + providerstest.Base64(payload)
	v := map[string]any{"messages": SerializeMessages([]Message{{Role: "user", Content: "q", Media: []string{data}}})}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	r, n := jsonBody(v)
	written, err := io.Copy(io.Discard, r)
	runtime.ReadMemStats(&after)
	if err != nil || written != n || written < payload {
		t.Fatalf("copied %d of %d bytes (err=%v)", written, n, err)
	}
	alloc := after.TotalAlloc - before.TotalAlloc
	t.Logf("streamed a %d MiB payload allocating %d KiB", payload>>20, alloc>>10)
	if alloc > 1<<20 {
		t.Fatalf("allocated %d KiB streaming a %d MiB payload; want < 1 MiB", alloc>>10, payload>>20)
	}
}
