package common

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// streamedStringMin is the smallest string worth streaming. Below it the
// encoder's copy is noise, and small requests keep the exact pre-existing path.
const streamedStringMin = 64 << 10

// streamedMaxDepth bounds the walk for blobs; a blob nested deeper is still
// sent, just encoded normally.
const streamedMaxDepth = 32

var (
	streamedNonce = sync.OnceValue(func() string {
		var b [8]byte
		_, _ = rand.Read(b[:])
		return hex.EncodeToString(b[:])
	})
	streamedSerial atomic.Uint64

	// streamedSafe marks the bytes json.Encoder would copy verbatim: base64,
	// plus the punctuation of a data URL header. No quote, backslash, control,
	// HTML or non-ASCII byte, so the raw text is also its JSON string body.
	streamedSafe = func() (t [256]bool) {
		for _, c := range " ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/=:;,.-_" {
			t[c] = true
		}
		return t
	}()
)

// streamedBlob is a JSON string value too large to encode in memory: the
// request is encoded around a placeholder, and the text between the string's
// quotes is written from open() instead.
type streamedBlob interface {
	json.Marshaler
	// arm switches MarshalJSON between the placeholder (true) and the real
	// string (false). NewJSONRequest arms a blob only while encoding the skeleton.
	arm(on bool)
	placeholder() string
	// prepare fixes what will be sent: the length of the text between the
	// quotes, and a function that opens it. Nothing is opened until the first
	// Read of what open returns, and its Close releases whatever was. The
	// length is read once, so a body can never disagree with it.
	prepare() (length int64, open func() io.ReadCloser, err error)
}

var streamedBlobType = reflect.TypeFor[streamedBlob]()

// blobID is the identity and armed state shared by every streamedBlob.
type blobID struct {
	id    uint64
	armed atomic.Bool
}

func newBlobID() blobID { return blobID{id: streamedSerial.Add(1)} }

func (b *blobID) arm(on bool) { b.armed.Store(on) }

// placeholder is the JSON string (quotes included) the skeleton carries in the
// blob's place. The per-process random nonce keeps request content from ever
// forging it.
func (b *blobID) placeholder() string {
	return `"~pico-stream:` + streamedNonce() + ":" + strconv.FormatUint(b.id, 10) + `~"`
}

// StreamedString is a large base64 payload already held in memory (a data URL,
// or the data of an input_audio part) that NewJSONRequest writes to the wire in
// chunks.
//
// json.Encoder.Encode is not incremental: a 20 MiB string costs another 20 MiB
// buffer while it is encoded. Here the request is encoded around the string,
// which is then written straight from where it already lives, so the extra
// copy never exists and the exact Content-Length is known up front.
//
// Anything that encodes a StreamedString without going through NewJSONRequest
// (json.Marshal in a test, a debug dump) still gets the plain string.
type StreamedString struct {
	blobID
	s string
}

// isStreamedSafe reports whether s can be written verbatim between JSON quotes:
// base64, data URL punctuation and spaces, with no byte json.Encoder escapes.
func isStreamedSafe(s string) bool {
	for i := 0; i < len(s); i++ {
		if !streamedSafe[s[i]] {
			return false
		}
	}
	return true
}

// NewStreamedString returns s wrapped for streaming when it is big and needs no
// JSON escaping, and s itself otherwise.
func NewStreamedString(s string) any {
	if len(s) < streamedStringMin || !isStreamedSafe(s) {
		return s
	}
	return &StreamedString{blobID: newBlobID(), s: s}
}

func (b *StreamedString) prepare() (int64, func() io.ReadCloser, error) {
	return int64(len(b.s)), func() io.ReadCloser { return io.NopCloser(strings.NewReader(b.s)) }, nil
}

func (b *StreamedString) MarshalJSON() ([]byte, error) {
	if b.armed.Load() {
		return []byte(b.placeholder()), nil
	}
	return json.Marshal(b.s)
}

// collectStreamed appends every streamedBlob reachable from v that json would
// encode.
func collectStreamed(v reflect.Value, depth int, out []streamedBlob) []streamedBlob {
	if depth > streamedMaxDepth {
		return out
	}
	switch v.Kind() {
	case reflect.Interface:
		if !v.IsNil() {
			out = collectStreamed(v.Elem(), depth+1, out)
		}
	case reflect.Pointer:
		if v.IsNil() {
			return out
		}
		if v.Type().Implements(streamedBlobType) {
			return append(out, v.Interface().(streamedBlob))
		}
		out = collectStreamed(v.Elem(), depth+1, out)
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			out = collectStreamed(it.Value(), depth+1, out)
		}
	case reflect.Slice, reflect.Array:
		switch v.Type().Elem().Kind() {
		case reflect.Interface, reflect.Map, reflect.Slice, reflect.Array, reflect.Pointer, reflect.Struct:
			for i := 0; i < v.Len(); i++ {
				out = collectStreamed(v.Index(i), depth+1, out)
			}
		}
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < v.NumField(); i++ {
			if t.Field(i).IsExported() {
				out = collectStreamed(v.Field(i), depth+1, out)
			}
		}
	}
	return out
}

// bodyPlan is a serialized request body: the JSON skeleton with placeholders
// replaced by cuts, plus the opener for each streamed blob. A plan is reusable:
// open() builds a fresh body for the original request and for each GetBody
// replay, reopening files at the fixed size captured when the plan was built.
type bodyPlan struct {
	data     []byte
	cuts     []bodyCut
	length   int64
	openPipe func() io.ReadCloser
}

// bodyCut is one placeholder's span in the skeleton and how to open its blob.
type bodyCut struct {
	from, to int // the placeholder's text between its quotes
	open     func() io.ReadCloser
}

func pipeBodyPlan(v any) bodyPlan {
	return bodyPlan{
		length:   -1,
		openPipe: func() io.ReadCloser { return pipeJSON(v) },
	}
}

func (p *bodyPlan) open() io.ReadCloser {
	if p.openPipe != nil {
		return p.openPipe()
	}
	body := &multiBody{}
	body.parts = make([]io.Reader, 0, 2*len(p.cuts)+1)
	prev := 0
	for _, c := range p.cuts {
		r := c.open()
		body.parts = append(body.parts, bytes.NewReader(p.data[prev:c.from]), r)
		body.closers = append(body.closers, r)
		prev = c.to
	}
	body.parts = append(body.parts, bytes.NewReader(p.data[prev:]))
	body.Reader = io.MultiReader(body.parts...)
	return body
}

// buildBodyPlan encodes v once with a placeholder per streamed blob, so the
// body interleaves the skeleton pieces with the blobs themselves and the
// payload is never copied. Without blobs, or when a placeholder cannot be
// located exactly once or a blob cannot report its size, it falls back to the
// pipe, which encodes the real strings and reports any error on first read.
func buildBodyPlan(v any) bodyPlan {
	blobs := collectStreamed(reflect.ValueOf(v), 0, nil)
	if len(blobs) == 0 {
		return pipeBodyPlan(v)
	}

	for _, b := range blobs {
		b.arm(true)
	}
	var skeleton bytes.Buffer
	err := json.NewEncoder(&skeleton).Encode(v)
	for _, b := range blobs {
		b.arm(false)
	}
	if err != nil {
		return pipeBodyPlan(v) // the pipe reports the error on first read
	}

	data := skeleton.Bytes()
	cuts := make([]bodyCut, 0, len(blobs))
	length := int64(len(data))
	for _, b := range blobs {
		ph := []byte(b.placeholder())
		i := bytes.Index(data, ph)
		n, open, prepErr := b.prepare()
		if i < 0 || bytes.Contains(data[i+len(ph):], ph) || prepErr != nil {
			return pipeBodyPlan(v)
		}
		cuts = append(cuts, bodyCut{from: i + 1, to: i + len(ph) - 1, open: open})
		length += n - int64(len(ph)-2)
	}
	slices.SortFunc(cuts, func(a, b bodyCut) int { return a.from - b.from })
	return bodyPlan{data: data, cuts: cuts, length: length}
}

// jsonBody encodes v as a request body and returns its exact length, or -1
// when it is not known up front.
func jsonBody(v any) (io.ReadCloser, int64) {
	plan := buildBodyPlan(v)
	return plan.open(), plan.length
}

// multiBody is a request body made of several readers; closing it closes the
// blobs among them.
type multiBody struct {
	io.Reader
	parts   []io.Reader
	closers []io.Closer
}

func (b *multiBody) Close() error {
	var err error
	for _, c := range b.closers {
		err = errors.Join(err, c.Close())
	}
	return err
}
