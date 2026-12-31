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
)

// streamedSafeByte reports whether encoding/json copies c verbatim inside a
// JSON string with HTML escaping enabled. Printable ASCII other than the quote,
// backslash and HTML-escaped bytes is safe; control, non-ASCII, U+2028/U+2029
// and invalid UTF-8 are rejected.
func streamedSafeByte(c byte) bool {
	return c >= 0x20 && c < 0x7f &&
		c != '"' && c != '\\' && c != '<' && c != '>' && c != '&'
}

type streamedBlob struct {
	placeholder string
	s           string
}

func streamedSafeString(s string) bool {
	if len(s) < streamedStringMin {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !streamedSafeByte(s[i]) {
			return false
		}
	}
	return true
}

type visitKey struct {
	kind reflect.Kind
	typ  reflect.Type
	ptr  uintptr
}

// cloneForStreaming rebuilds the containers of v with each large, escape-free
// string replaced by a placeholder, recording the real string in blobs. It
// returns the original v and false when no string needs streaming.
//
// The traversal mirrors how encoding/json reaches values: exported struct
// fields and map values (never keys, whose sort order must not change).
func cloneForStreaming(
	v reflect.Value,
	active map[visitKey]bool,
	depth int,
	blobs *[]streamedBlob,
) (reflect.Value, bool) {
	if !v.IsValid() || depth > streamedMaxDepth {
		return v, false
	}
	switch v.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			return v, false
		}
		elem, changed := cloneForStreaming(v.Elem(), active, depth+1, blobs)
		if !changed {
			return v, false
		}
		out := reflect.New(v.Type()).Elem()
		out.Set(elem)
		return out, true
	case reflect.Pointer:
		if v.IsNil() {
			return v, false
		}
		key := visitKey{kind: v.Kind(), typ: v.Type(), ptr: v.Pointer()}
		if active[key] {
			return v, false
		}
		active[key] = true
		elem, changed := cloneForStreaming(v.Elem(), active, depth+1, blobs)
		delete(active, key)
		if !changed {
			return v, false
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(elem)
		return out, true
	case reflect.Map:
		if v.IsNil() {
			return v, false
		}
		key := visitKey{kind: v.Kind(), typ: v.Type(), ptr: v.Pointer()}
		if active[key] {
			return v, false
		}
		active[key] = true
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		changed := false
		for it := v.MapRange(); it.Next(); {
			value, valueChanged := cloneForStreaming(it.Value(), active, depth+1, blobs)
			out.SetMapIndex(it.Key(), value)
			changed = changed || valueChanged
		}
		delete(active, key)
		if !changed {
			return v, false
		}
		return out, true
	case reflect.Slice:
		if v.IsNil() || v.Len() == 0 || v.Type().Elem().Kind() == reflect.Uint8 {
			return v, false
		}
		key := visitKey{kind: v.Kind(), typ: v.Type(), ptr: v.Pointer()}
		if active[key] {
			return v, false
		}
		active[key] = true
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		changed := false
		for i := 0; i < v.Len(); i++ {
			elem, elemChanged := cloneForStreaming(v.Index(i), active, depth+1, blobs)
			out.Index(i).Set(elem)
			changed = changed || elemChanged
		}
		delete(active, key)
		if !changed {
			return v, false
		}
		return out, true
	case reflect.Array:
		out := reflect.New(v.Type()).Elem()
		changed := false
		for i := 0; i < v.Len(); i++ {
			elem, elemChanged := cloneForStreaming(v.Index(i), active, depth+1, blobs)
			out.Index(i).Set(elem)
			changed = changed || elemChanged
		}
		if !changed {
			return v, false
		}
		return out, true
	case reflect.Struct:
		out := reflect.New(v.Type()).Elem()
		out.Set(v)
		changed := false
		t := v.Type()
		for i := 0; i < v.NumField(); i++ {
			if !t.Field(i).IsExported() {
				continue
			}
			field, fieldChanged := cloneForStreaming(v.Field(i), active, depth+1, blobs)
			if fieldChanged {
				out.Field(i).Set(field)
				changed = true
			}
		}
		if !changed {
			return v, false
		}
		return out, true
	case reflect.String:
		s := v.String()
		if !streamedSafeString(s) {
			return v, false
		}
		placeholder := `~pico-stream:` + streamedNonce() + ":" +
			strconv.FormatUint(streamedSerial.Add(1), 10) + `~`
		*blobs = append(*blobs, streamedBlob{placeholder: placeholder, s: s})
		return reflect.ValueOf(placeholder).Convert(v.Type()), true
	default:
		return v, false
	}
}

// jsonBody encodes v as a request body and returns its exact length, or -1
// when it is not known up front.
//
// With no large escape-free string inside, it is NewStreamingJSONReader's pipe.
// Otherwise v is encoded once with a placeholder per blob, and the body is the
// skeleton's pieces interleaved with the blobs themselves, so the payload is
// never copied. If a placeholder cannot be located exactly once, it falls back
// to the pipe, which encodes the real strings.
func jsonBody(v any) (io.ReadCloser, int64) {
	var blobs []streamedBlob
	skeletonValue, changed := cloneForStreaming(
		reflect.ValueOf(v),
		make(map[visitKey]bool),
		0,
		&blobs,
	)
	if !changed || len(blobs) == 0 {
		return pipeJSON(v), -1
	}

	var skeleton bytes.Buffer
	err := json.NewEncoder(&skeleton).Encode(skeletonValue.Interface())
	if err != nil {
		return pipeJSON(v), -1 // the pipe reports the error on first read
	}

	type cut struct {
		from, to int // the placeholder's text between its quotes
		blob     streamedBlob
	}
	data := skeleton.Bytes()
	cuts := make([]cut, 0, len(blobs))
	length := int64(len(data))
	for _, b := range blobs {
		ph := []byte(`"` + b.placeholder + `"`)
		i := bytes.Index(data, ph)
		if i < 0 || bytes.Contains(data[i+len(ph):], ph) {
			return pipeJSON(v), -1
		}
		cuts = append(cuts, cut{i + 1, i + len(ph) - 1, b})
		length += int64(len(b.s) - len(b.placeholder))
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
