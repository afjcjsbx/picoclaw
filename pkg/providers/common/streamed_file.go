package common

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
)

// FileMediaScheme starts a Message.Media entry that names a local file instead
// of carrying its bytes. It exists only in memory, for the request being built;
// sessions keep media:// references.
//
// Chat-completions providers (see providers.FileMediaCapable) write such a file
// to the socket as base64 without ever holding it, so a request's memory no
// longer depends on the size of its media. For any other provider the entry is
// turned back into a data URL by MaterializeFileMedia before the call.
const FileMediaScheme = "pico-file:"

// fileMediaKey signs refs minted by this process. A literal "pico-file:" entry
// read from a session, import, hook, or any other untrusted input cannot carry
// a valid signature, so it can never make a provider open an arbitrary path.
var fileMediaKey = sync.OnceValue(func() []byte {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return key
})

func fileMediaSignature(mime, path string) string {
	mac := hmac.New(sha256.New, fileMediaKey())
	_, _ = mac.Write([]byte(mime))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(path))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

// FileMediaRef is a verified reference to a local file carried in Message.Media
// while a request is being built.
type FileMediaRef struct {
	MIME string
	Path string
}

// String returns the signed Media entry for the reference:
// "pico-file:<signature>:<mime>:<path>". The signature is per-process, so the
// entry is valid only in the process that minted it.
func (r FileMediaRef) String() string {
	return FileMediaScheme + fileMediaSignature(r.MIME, r.Path) + ":" + r.MIME + ":" + r.Path
}

// NewFileMediaRef builds the signed Media entry for a local file of the given
// MIME type.
func NewFileMediaRef(mime, path string) string {
	return FileMediaRef{MIME: mime, Path: path}.String()
}

// ParseFileMediaRef verifies and parses a FileMediaRef entry. A MIME type never
// contains a colon, so the first one ends it and the rest, colons included, is
// the path.
func ParseFileMediaRef(entry string) (ref FileMediaRef, ok bool) {
	rest, found := strings.CutPrefix(entry, FileMediaScheme)
	if !found {
		return FileMediaRef{}, false
	}
	sig, rest, found := strings.Cut(rest, ":")
	if !found || sig == "" {
		return FileMediaRef{}, false
	}
	mime, path, found := strings.Cut(rest, ":")
	if !found || mime == "" || path == "" {
		return FileMediaRef{}, false
	}
	if !hmac.Equal([]byte(sig), []byte(fileMediaSignature(mime, path))) {
		return FileMediaRef{}, false
	}
	return FileMediaRef{MIME: mime, Path: path}, true
}

// fileChunk is the raw bytes read per step; a multiple of 3 so only the last
// chunk is padded and the pieces concatenate into valid base64.
const fileChunk = 3 * 8192

// StreamedFile is a local file sent as base64 text, optionally behind a fixed
// header such as "data:image/png;base64,". The file is opened when the body is
// first read and read once through a fixed buffer: memory use does not depend
// on its size. Like StreamedString, it encodes as the real string anywhere but
// in NewJSONRequest, which here means reading the whole file.
//
// Its raw size is captured once, when the media ref is serialized, so the body
// and any replay carry exactly that many raw bytes whatever happens to the file
// afterwards. If the file shrinks or disappears while the request is in flight,
// reading fails and so does the request.
type StreamedFile struct {
	blobID
	path   string
	header string
	raw    int64
	sized  bool
}

func newStreamedFile(path, header string) *StreamedFile {
	return &StreamedFile{blobID: newBlobID(), path: path, header: header}
}

// newStreamedFileSized is newStreamedFile with the file's raw size already
// captured by the caller, so preparing the request never stats the file again.
func newStreamedFileSized(path, header string, raw int64) *StreamedFile {
	return &StreamedFile{blobID: newBlobID(), path: path, header: header, raw: raw, sized: true}
}

// prepare returns the fixed length and opener for the body. An unsized file
// (created outside request serialization) stats once here.
func (b *StreamedFile) prepare() (int64, func() io.ReadCloser, error) {
	raw := b.raw
	if !b.sized {
		info, err := os.Stat(b.path)
		if err != nil {
			return 0, nil, err
		}
		raw = info.Size()
	}
	length := int64(len(b.header)) + int64(base64.StdEncoding.EncodedLen(int(raw)))
	return length, func() io.ReadCloser {
		return &headedReader{header: b.header, body: &base64FileReader{path: b.path, left: raw}}
	}, nil
}

func (b *StreamedFile) MarshalJSON() ([]byte, error) {
	if b.armed.Load() {
		return []byte(b.placeholder()), nil
	}
	text, err := readDataURL(b)
	if err != nil {
		return nil, err
	}
	return json.Marshal(text)
}

// headedReader is a fixed header followed by a reader.
type headedReader struct {
	header string
	body   *base64FileReader
}

func (r *headedReader) Read(p []byte) (int, error) {
	if r.header != "" {
		n := copy(p, r.header)
		r.header = r.header[n:]
		return n, nil
	}
	return r.body.Read(p)
}

func (r *headedReader) Close() error { return r.body.Close() }

// base64FileReader reads size bytes of a file as base64, chunk by chunk.
type base64FileReader struct {
	path string
	f    *os.File
	left int64 // raw bytes still to read, fixed from the size at open time
	raw  []byte
	enc  []byte
	out  []byte // encoded bytes not yet handed out
	err  error
}

func (r *base64FileReader) Read(p []byte) (int, error) {
	for len(r.out) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		if r.f == nil {
			f, err := os.Open(r.path)
			if err != nil {
				r.err = err
				continue
			}
			r.f = f
			r.raw = make([]byte, fileChunk)
			r.enc = make([]byte, base64.StdEncoding.EncodedLen(fileChunk))
		}
		if r.left == 0 {
			r.err = io.EOF
			continue
		}
		n := min(int64(len(r.raw)), r.left)
		if _, err := io.ReadFull(r.f, r.raw[:n]); err != nil {
			r.err = fmt.Errorf("media file %s changed while the request was sent: %w", r.path, err)
			continue
		}
		r.left -= n
		base64.StdEncoding.Encode(r.enc, r.raw[:n])
		r.out = r.enc[:base64.StdEncoding.EncodedLen(int(n))]
	}
	n := copy(p, r.out)
	r.out = r.out[n:]
	return n, nil
}

func (r *base64FileReader) Close() error {
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}

type mediaWireKind int

const (
	mediaWireImage mediaWireKind = iota
	mediaWireVideo
	mediaWireAudio
)

// classifyMediaMIME maps a MIME type to the chat-completions content kind and,
// for audio, the normalized format name expected by input_audio.
func classifyMediaMIME(mime string) (kind mediaWireKind, audioFormat string, ok bool) {
	lower := strings.ToLower(strings.TrimSpace(mime))
	switch {
	case strings.HasPrefix(lower, "image/"):
		return mediaWireImage, "", true
	case strings.HasPrefix(lower, "video/"):
		return mediaWireVideo, "", true
	case strings.HasPrefix(lower, "audio/"):
		format, _, _ := strings.Cut(strings.TrimPrefix(lower, "audio/"), ";")
		format = normalizeAudioFormat(format)
		if format == "" {
			return 0, "", false
		}
		return mediaWireAudio, format, true
	}
	return 0, "", false
}

// mediaWirePart builds the chat-completions content part for a classified
// media item; payload is the streamed URL or base64 value.
func mediaWirePart(kind mediaWireKind, audioFormat string, payload any) map[string]any {
	switch kind {
	case mediaWireImage:
		return map[string]any{"type": "image_url", "image_url": map[string]any{"url": payload}}
	case mediaWireVideo:
		return map[string]any{"type": "video_url", "video_url": map[string]any{"url": payload}}
	default:
		return map[string]any{
			"type":        "input_audio",
			"input_audio": map[string]any{"data": payload, "format": audioFormat},
		}
	}
}

// readableMediaFile stats path and verifies it is a readable regular file, so
// an unusable media entry is skipped at serialization instead of failing the
// request mid-body. It returns the stat info for the fixed raw size.
func readableMediaFile(path string) (os.FileInfo, bool) {
	info, err := os.Stat(path)
	if err != nil {
		log.Printf("common: skipping media file: %v", err)
		return nil, false
	}
	if !info.Mode().IsRegular() {
		log.Printf("common: skipping media file %s: not a regular file", path)
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		log.Printf("common: skipping unreadable media file: %v", err)
		return nil, false
	}
	_ = f.Close()
	return info, true
}

// fileMediaPart is the chat-completions content part for a file media ref, or
// nil when the type is unsupported or the file is unreadable.
func fileMediaPart(ref FileMediaRef) map[string]any {
	info, ok := readableMediaFile(ref.Path)
	if !ok {
		return nil
	}
	kind, format, ok := classifyMediaMIME(ref.MIME)
	if !ok {
		log.Printf("common: skipping media file of unsupported type %q", ref.MIME)
		return nil
	}
	if kind == mediaWireAudio {
		if info.Size() == 0 {
			log.Printf("common: skipping empty audio file %q", ref.Path)
			return nil
		}
		return mediaWirePart(kind, format, newStreamedFileSized(ref.Path, "", info.Size()))
	}
	header := "data:" + ref.MIME + ";base64,"
	if !isStreamedSafe(header) {
		log.Printf("common: skipping media file with unsafe MIME type %q", ref.MIME)
		return nil
	}
	return mediaWirePart(kind, format, newStreamedFileSized(ref.Path, header, info.Size()))
}

// FileMediaData returns a streamed bare-base64 blob for ref, or nil when the
// file is missing or unreadable. Providers whose wire format carries base64
// directly (for example Gemini inlineData) use it to stream file media too.
func FileMediaData(ref FileMediaRef) *StreamedFile {
	info, ok := readableMediaFile(ref.Path)
	if !ok {
		return nil
	}
	return newStreamedFileSized(ref.Path, "", info.Size())
}

// MaterializeFileMedia replaces every file media entry with the equivalent data
// URL, reading the file in full: what providers without FileMediaCapable need.
// Entries whose file cannot be read are dropped. Messages are copied, never
// modified, and the input slice itself is returned when it has no such entry.
func MaterializeFileMedia(messages []Message) []Message {
	var out []Message
	for i, m := range messages {
		if !hasFileMedia(m.Media) {
			continue
		}
		if out == nil {
			out = append([]Message(nil), messages...)
		}
		media := make([]string, 0, len(m.Media))
		for _, entry := range m.Media {
			ref, ok := ParseFileMediaRef(entry)
			if !ok {
				if strings.HasPrefix(entry, FileMediaScheme) {
					log.Printf("common: dropping invalid media file reference")
					continue
				}
				media = append(media, entry)
				continue
			}
			dataURL, err := readDataURL(newStreamedFile(ref.Path, "data:"+ref.MIME+";base64,"))
			if err != nil {
				log.Printf("common: dropping media file: %v", err)
				continue
			}
			media = append(media, dataURL)
		}
		out[i].Media = media
	}
	if out == nil {
		return messages
	}
	return out
}

// readDataURL reads a StreamedFile into one string, sized up front so the
// result is the only copy.
func readDataURL(b *StreamedFile) (string, error) {
	n, open, err := b.prepare()
	if err != nil {
		return "", err
	}
	r := open()
	defer r.Close()
	var sb strings.Builder
	sb.Grow(int(n))
	if _, err = io.Copy(&sb, r); err != nil {
		return "", err
	}
	return sb.String(), nil
}

func hasFileMedia(media []string) bool {
	for _, entry := range media {
		if strings.HasPrefix(entry, FileMediaScheme) {
			return true
		}
	}
	return false
}
