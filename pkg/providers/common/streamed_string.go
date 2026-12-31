package common

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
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
	streamedType   = reflect.TypeFor[*StreamedString]()

	// streamedSafe marks the bytes json.Encoder would copy verbatim: base64,
	// plus the punctuation of a data URL header. No quote, backslash, control,
	// HTML or non-ASCII byte, so the raw text is also its JSON string body.
	streamedSafe = func() (t [256]bool) {
		for _, c := range "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/=:;,.-_" {
			t[c] = true
		}
		return t
	}()
)

// StreamedString is a large base64 payload (a data URL, or the data of an
// input_audio part) that NewJSONRequest writes to the wire in chunks.
//
// json.Encoder.Encode is not incremental: a 20 MiB string costs another 20 MiB
// buffer while it is encoded. Here the request is encoded around the string,
// which is then written straight from where it already lives, so the extra
// copy never exists and the exact Content-Length is known up front.
//
// Anything that encodes a StreamedString without going through NewJSONRequest
// (json.Marshal in a test, a debug dump) still gets the plain string.
type StreamedString struct {
	s      string
	id     uint64
	stream bool // true only on the private copy made for one skeleton encoding
}

// NewStreamedString returns s wrapped for streaming when it is big and needs no
// JSON escaping, and s itself otherwise.
func NewStreamedString(s string) any {
	if len(s) < streamedStringMin {
		return s
	}
	for i := 0; i < len(s); i++ {
		if !streamedSafe[s[i]] {
			return s
		}
	}
	return &StreamedString{s: s, id: streamedSerial.Add(1)}
}

// placeholder is the JSON string (quotes included) the skeleton carries in the
// blob's place. The per-process random nonce keeps request content from ever
// forging it.
func (b *StreamedString) placeholder() string {
	return `"~pico-stream:` + streamedNonce() + ":" + strconv.FormatUint(b.id, 10) + `~"`
}

func (b *StreamedString) MarshalJSON() ([]byte, error) {
	if b.stream {
		return []byte(b.placeholder()), nil
	}
	return json.Marshal(b.s)
}

// collectStreamed appends every *StreamedString reachable from v that
// json would encode.
func collectStreamed(v reflect.Value, depth int, out []*StreamedString) []*StreamedString {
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
		if v.Type() == streamedType {
			return append(out, v.Interface().(*StreamedString))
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

type visitKey struct {
	kind reflect.Kind
	typ  reflect.Type
	ptr  uintptr
}

// cloneForStreaming rebuilds the containers of v with private copies of the
// StreamedStrings in replacements. Shared values in v are never mutated, so
// concurrent encodings (and a plain json.Marshal) stay independent.
func cloneForStreaming(
	v reflect.Value,
	replacements map[*StreamedString]*StreamedString,
	active map[visitKey]bool,
	depth int,
) reflect.Value {
	if !v.IsValid() || depth > streamedMaxDepth {
		return v
	}
	switch v.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		elem := cloneForStreaming(v.Elem(), replacements, active, depth+1)
		out := reflect.New(v.Type()).Elem()
		out.Set(elem)
		return out
	case reflect.Pointer:
		if v.IsNil() {
			return v
		}
		if v.Type() == streamedType {
			b := v.Interface().(*StreamedString)
			if r, ok := replacements[b]; ok {
				return reflect.ValueOf(r)
			}
		}
		key := visitKey{kind: v.Kind(), typ: v.Type(), ptr: v.Pointer()}
		if active[key] {
			return v
		}
		active[key] = true
		elem := cloneForStreaming(v.Elem(), replacements, active, depth+1)
		delete(active, key)
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(elem)
		return out
	case reflect.Map:
		if v.IsNil() {
			return v
		}
		key := visitKey{kind: v.Kind(), typ: v.Type(), ptr: v.Pointer()}
		if active[key] {
			return v
		}
		active[key] = true
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		for it := v.MapRange(); it.Next(); {
			out.SetMapIndex(it.Key(), cloneForStreaming(it.Value(), replacements, active, depth+1))
		}
		delete(active, key)
		return out
	case reflect.Slice:
		if v.IsNil() || v.Len() == 0 || v.Type().Elem().Kind() == reflect.Uint8 {
			return v
		}
		key := visitKey{kind: v.Kind(), typ: v.Type(), ptr: v.Pointer()}
		if active[key] {
			return v
		}
		active[key] = true
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := 0; i < v.Len(); i++ {
			out.Index(i).Set(cloneForStreaming(v.Index(i), replacements, active, depth+1))
		}
		delete(active, key)
		return out
	case reflect.Array:
		out := reflect.New(v.Type()).Elem()
		for i := 0; i < v.Len(); i++ {
			out.Index(i).Set(cloneForStreaming(v.Index(i), replacements, active, depth+1))
		}
		return out
	case reflect.Struct:
		out := reflect.New(v.Type()).Elem()
		out.Set(v)
		t := v.Type()
		for i := 0; i < v.NumField(); i++ {
			if !t.Field(i).IsExported() {
				continue
			}
			out.Field(i).Set(cloneForStreaming(v.Field(i), replacements, active, depth+1))
		}
		return out
	default:
		return v
	}
}

// jsonBody encodes v as a request body and returns its exact length, or -1
// when it is not known up front.
//
// With no StreamedString inside, it is NewStreamingJSONReader's pipe. With
// some, v is encoded once with a placeholder per blob, and the body is the
// skeleton's pieces interleaved with the blobs themselves, so the payload is
// never copied. If a placeholder cannot be located exactly once, it falls back
// to the pipe, which encodes the real strings.
func jsonBody(v any) (io.ReadCloser, int64) {
	blobs := collectStreamed(reflect.ValueOf(v), 0, nil)
	if len(blobs) == 0 {
		return pipeJSON(v), -1
	}

	replacements := make(map[*StreamedString]*StreamedString, len(blobs))
	for _, b := range blobs {
		replacements[b] = &StreamedString{s: b.s, id: b.id, stream: true}
	}
	skeletonValue := cloneForStreaming(
		reflect.ValueOf(v),
		replacements,
		make(map[visitKey]bool),
		0,
	).Interface()
	var skeleton bytes.Buffer
	err := json.NewEncoder(&skeleton).Encode(skeletonValue)
	if err != nil {
		return pipeJSON(v), -1 // the pipe reports the error on first read
	}

	type cut struct {
		from, to int // the placeholder's text between its quotes
		blob     *StreamedString
	}
	data := skeleton.Bytes()
	cuts := make([]cut, 0, len(blobs))
	length := int64(len(data))
	for _, b := range blobs {
		ph := []byte(b.placeholder())
		i := bytes.Index(data, ph)
		if i < 0 || bytes.Contains(data[i+len(ph):], ph) {
			return pipeJSON(v), -1
		}
		cuts = append(cuts, cut{i + 1, i + len(ph) - 1, b})
		length += int64(len(b.s) - (len(ph) - 2))
	}
	slices.SortFunc(cuts, func(a, b cut) int { return a.from - b.from })

	readers := make([]io.Reader, 0, 2*len(cuts)+1)
	prev := 0
	for _, c := range cuts {
		readers = append(readers, bytes.NewReader(data[prev:c.from]), strings.NewReader(c.blob.s))
		prev = c.to
	}
	readers = append(readers, bytes.NewReader(data[prev:]))
	return io.NopCloser(io.MultiReader(readers...)), length
}
