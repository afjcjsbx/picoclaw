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
)

// b64 returns a base64-alphabet string of about n bytes.
func b64(n int) string { return strings.Repeat("QUJD", n/4) }

func bigMessages() []Message {
	return []Message{
		{Role: "system", Content: `system "quoted" <b>&</b> é ` + " "},
		{Role: "user", Content: "look", Media: []string{
			"data:image/png;base64," + b64(200<<10),
			"data:audio/wav;base64," + b64(100<<10),
			"data:image/jpeg;base64," + b64(1000), // below the threshold: stays a plain string
		}},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: "again", Media: []string{"data:image/png;base64," + b64(80<<10)}},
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

func TestStreamedString_BodyMatchesPlainEncoding(t *testing.T) {
	v := map[string]any{
		"model":    "m",
		"messages": SerializeMessages(bigMessages()),
		"tools":    []any{map[string]any{"a": 1}},
	}
	got, n := body(t, v)

	// Unarmed, a StreamedString encodes as its plain string: the reference body.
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

func TestSerializeMessages_StreamsOnlyLargeSafeStrings(t *testing.T) {
	big := "data:image/png;base64," + b64(100<<10)
	hostile := "data:image/png;base64," + b64(100<<10) + `"},{"x":"`
	out := SerializeMessages([]Message{{Role: "user", Media: []string{
		big, "data:image/png;base64,AAAA", hostile,
	}}})
	parts := out[0].(map[string]any)["content"].([]map[string]any)
	url := func(i int) any { return parts[i]["image_url"].(map[string]any)["url"] }

	if _, ok := url(0).(*StreamedString); !ok {
		t.Errorf("large base64 data URL should be streamed, got %T", url(0))
	}
	if s, ok := url(1).(string); !ok || s != "data:image/png;base64,AAAA" {
		t.Errorf("small data URL must stay a plain string, got %T", url(1))
	}
	if _, ok := url(2).(string); !ok {
		t.Errorf("a string that needs escaping must stay plain, got %T", url(2))
	}
}

func TestStreamedString_PlainMarshalIsUnaffected(t *testing.T) {
	big := "data:image/png;base64," + b64(100<<10)
	data, err := json.Marshal(SerializeMessages([]Message{{Role: "user", Media: []string{big}}}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), big) || strings.Contains(string(data), "pico-stream") {
		t.Fatal("json.Marshal outside NewJSONRequest must produce the real string")
	}
}

func TestStreamedString_ConcurrentEncodingsAreIndependent(t *testing.T) {
	big := b64(100 << 10)
	v := map[string]any{"blob": NewStreamedString(big), "n": 1}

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
				if err := json.Unmarshal(got, &decoded); err != nil || decoded["blob"] != big {
					errs <- "streamed body has wrong blob"
					return
				}
				plain, err := json.Marshal(v)
				if err != nil || !bytes.Contains(plain, []byte(big)) ||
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

func TestStreamedString_ForgedPlaceholderInContentIsHarmless(t *testing.T) {
	v := map[string]any{
		"text": `"~pico-stream:0000000000000000:1~"`,
		"blob": NewStreamedString(b64(100 << 10)),
	}
	got, n := body(t, v)
	var decoded map[string]string
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatalf("body is not valid JSON: %v", err)
	}
	if decoded["blob"] != b64(100<<10) || decoded["text"] != `"~pico-stream:0000000000000000:1~"` ||
		n != int64(len(got)) {
		t.Fatal("forged placeholder text altered the body")
	}
}

func TestStreamedString_FallsBackWhenPlaceholderIsNotUnique(t *testing.T) {
	blob := NewStreamedString(b64(100 << 10)) // the same blob twice: its placeholder appears twice
	v := map[string]any{"a": blob, "b": blob}
	got, n := body(t, v)
	var decoded map[string]string
	if err := json.Unmarshal(
		got,
		&decoded,
	); err != nil || decoded["a"] != b64(100<<10) ||
		decoded["b"] != decoded["a"] {
		t.Fatalf("fallback body is wrong (err=%v)", err)
	}
	if n != -1 {
		t.Fatalf("fallback length = %d, want -1 (unknown)", n)
	}
}

func TestStreamedString_EncodeErrorStillReachesReader(t *testing.T) {
	v := map[string]any{"blob": NewStreamedString(b64(100 << 10)), "bad": make(chan int)}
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

	req, err := NewJSONRequest(context.Background(), http.MethodPost, srv.URL, v)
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

func TestNewJSONRequest_NoStreamedStringKeepsChunkedPipe(t *testing.T) {
	req, err := NewJSONRequest(context.Background(), http.MethodPost, "http://example.invalid",
		map[string]any{"a": "b"})
	if err != nil {
		t.Fatal(err)
	}
	defer req.Body.Close()
	if req.ContentLength != 0 {
		t.Fatalf("ContentLength = %d, want 0 (unknown) for the pipe path", req.ContentLength)
	}
}

// The point of the change: the encoder no longer holds a second copy.
func TestStreamedString_DoesNotCopyThePayload(t *testing.T) {
	const payload = 20 << 20
	data := "data:image/png;base64," + b64(payload)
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
