package fstools

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/media"
)

func TestLoadImage_PathRequired(t *testing.T) {
	tool := NewLoadImageTool("/tmp", false, 0, nil)
	ctx := WithToolContext(context.Background(), "test", "chat1")
	result := tool.Execute(ctx, map[string]any{})
	if !result.IsError {
		t.Fatal("expected error for missing path")
	}
}

func TestLoadImage_NilMediaStore(t *testing.T) {
	tool := NewLoadImageTool("/tmp", false, 0, nil)
	ctx := WithToolContext(context.Background(), "test", "chat1")
	result := tool.Execute(ctx, map[string]any{"path": "test.png"})
	if !result.IsError || result.ForLLM != "media store not configured" {
		t.Fatalf("expected media store error, got: %s", result.ForLLM)
	}
}

func TestLoadImage_NoChannelContext(t *testing.T) {
	store := media.NewFileMediaStore()
	tool := NewLoadImageTool("/tmp", false, 0, store)
	// No WithToolContext — should fail
	result := tool.Execute(context.Background(), map[string]any{"path": "test.png"})
	if !result.IsError || result.ForLLM != "no target channel/chat available" {
		t.Fatalf("expected channel error, got: %s", result.ForLLM)
	}
}

func TestLoadImage_NonImageFile(t *testing.T) {
	dir := t.TempDir()
	txtFile := filepath.Join(dir, "readme.txt")
	os.WriteFile(txtFile, []byte("hello"), 0o644)

	store := media.NewFileMediaStore()
	tool := NewLoadImageTool(dir, false, 0, store)
	ctx := WithToolContext(context.Background(), "test", "chat1")
	result := tool.Execute(ctx, map[string]any{"path": txtFile})
	if !result.IsError {
		t.Fatal("expected error for non-image file")
	}
}

func TestLoadImage_DefaultMaxSize(t *testing.T) {
	tool := NewLoadImageTool("/tmp", false, 0, nil)
	if tool.maxFileSize != config.DefaultMaxMediaSize {
		t.Errorf("expected default max size %d, got %d", config.DefaultMaxMediaSize, tool.maxFileSize)
	}
}

func TestLoadImage_FileTooLarge(t *testing.T) {
	dir := t.TempDir()
	bigFile := filepath.Join(dir, "big.png")
	// Create a file with PNG header but exceeding max size
	data := make([]byte, 1024)
	copy(data, []byte{0x89, 0x50, 0x4E, 0x47}) // PNG magic bytes
	os.WriteFile(bigFile, data, 0o644)

	store := media.NewFileMediaStore()
	tool := NewLoadImageTool(dir, false, 512, store) // maxSize = 512
	ctx := WithToolContext(context.Background(), "test", "chat1")
	result := tool.Execute(ctx, map[string]any{"path": bigFile})
	if !result.IsError {
		t.Fatal("expected error for oversized file")
	}
}

func TestLoadImage_SuccessPath(t *testing.T) {
	dir := t.TempDir()

	// Create a minimal valid PNG file (8-byte signature + minimal IHDR + IEND).
	// The PNG spec requires the 8-byte magic header: 0x89 P N G \r \n 0x1a \n
	pngSignature := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}
	// IHDR chunk: length(13) + "IHDR" + 1x1 px, 8-bit RGB, no interlace + CRC
	ihdr := []byte{
		0x00, 0x00, 0x00, 0x0D, // chunk length = 13
		0x49, 0x48, 0x44, 0x52, // "IHDR"
		0x00, 0x00, 0x00, 0x01, // width = 1
		0x00, 0x00, 0x00, 0x01, // height = 1
		0x08,             // bit depth = 8
		0x02,             // color type = RGB
		0x00, 0x00, 0x00, // compression, filter, interlace
		0x90, 0x77, 0x53, 0xDE, // CRC (valid for this IHDR)
	}
	// IEND chunk
	iend := []byte{
		0x00, 0x00, 0x00, 0x00, // chunk length = 0
		0x49, 0x45, 0x4E, 0x44, // "IEND"
		0xAE, 0x42, 0x60, 0x82, // CRC
	}

	pngData := make([]byte, 0, len(pngSignature)+len(ihdr)+len(iend))
	pngData = append(pngData, pngSignature...)
	pngData = append(pngData, ihdr...)
	pngData = append(pngData, iend...)

	imgPath := filepath.Join(dir, "test_image.png")
	if err := os.WriteFile(imgPath, pngData, 0o644); err != nil {
		t.Fatalf("failed to create test PNG: %v", err)
	}

	store := media.NewFileMediaStore()
	tool := NewLoadImageTool(dir, false, 0, store)
	ctx := WithToolContext(context.Background(), "test", "chat1")

	result := tool.Execute(ctx, map[string]any{"path": imgPath})

	// 1. Must not be an error
	if result.IsError {
		t.Fatalf("expected success, got error: %s", result.ForLLM)
	}

	// 2. Media must contain exactly one media:// ref
	if len(result.Media) != 1 {
		t.Fatalf("expected 1 media ref, got %d", len(result.Media))
	}
	if !strings.HasPrefix(result.Media[0], "media://") {
		t.Errorf("expected media ref to start with 'media://', got: %s", result.Media[0])
	}

	// 3. ForLLM must contain the [image: marker
	if !strings.Contains(result.ForLLM, "[image:") {
		t.Errorf("expected ForLLM to contain '[image:' marker, got: %s", result.ForLLM)
	}

	// 4. ForLLM should contain the generic [image: photo] placeholder
	//    (resolveMediaRefs will replace it with the actual path later)
	if !strings.Contains(result.ForLLM, "[image: photo]") {
		t.Errorf("expected ForLLM to contain '[image: photo]' placeholder, got: %s", result.ForLLM)
	}

	// 5. Verify the ref is resolvable in the store
	resolved, err := store.Resolve(result.Media[0])
	if err != nil {
		t.Fatalf("media ref not resolvable: %v", err)
	}
	if resolved != imgPath {
		t.Errorf("expected resolved path %q, got %q", imgPath, resolved)
	}
}

// TestLoadImage_Directory verifies the directory error shared with send_file.
func TestLoadImage_Directory(t *testing.T) {
	dir := t.TempDir()

	store := media.NewFileMediaStore()
	tool := NewLoadImageTool(dir, false, 0, store)
	ctx := WithToolContext(context.Background(), "test", "chat1")
	result := tool.Execute(ctx, map[string]any{"path": dir})
	if !result.IsError || !strings.Contains(result.ForLLM, "path is a directory, expected an image file") {
		t.Fatalf("expected directory error, got: %s", result.ForLLM)
	}
}

// urlTestTool returns a tool with the SSRF guard off (httptest binds to
// loopback) and a private TMPDIR so media leftovers can be inspected.
func urlTestTool(t *testing.T, maxSize int) (*LoadImageTool, *media.FileMediaStore, string) {
	t.Helper()
	tmp := t.TempDir()
	for _, k := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(k, tmp)
	}
	store := media.NewFileMediaStore()
	tool := NewLoadImageTool(t.TempDir(), false, maxSize, store)
	tool.allowPrivateHosts = func() bool { return true }
	return tool, store, tmp
}

func TestLoadImage_URL_Success(t *testing.T) {
	png := append([]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}, make([]byte, 64)...)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain") // header must be ignored; bytes are sniffed
		w.Write(png)
	}))
	defer srv.Close()

	tool, store, tmp := urlTestTool(t, 0)
	result := tool.Execute(WithToolContext(context.Background(), "test", "chat1"), map[string]any{"path": srv.URL})
	if result.IsError || len(result.Media) != 1 {
		t.Fatalf("expected 1 media ref, got err=%v: %s", result.IsError, result.ForLLM)
	}
	path, meta, err := store.ResolveWithMeta(result.Media[0])
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, png) {
		t.Fatal("stored bytes differ from served bytes")
	}
	if meta.ContentType != "image/png" || filepath.Ext(path) != ".png" {
		t.Errorf("unexpected type/ext: %q %q", meta.ContentType, path)
	}
	if info, _ := os.Stat(path); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("expected mode 0600, got %v", info.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(tmp, "picoclaw-img-*")); len(left) != 0 {
		t.Errorf("unexpected staging file: %v", left)
	}
	// Store-owned file: released with its scope.
	if err := store.ReleaseAll("tool:load_image:test:chat1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("expected media file removed on release")
	}
}

func TestLoadImage_URL_Rejected(t *testing.T) {
	png := append([]byte{0x89, 0x50, 0x4E, 0x47}, make([]byte, 600)...)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/missing":
			http.NotFound(w, r)
		case "/text":
			w.Write([]byte("<html>not an image</html>"))
		case "/chunked": // no Content-Length: exercises the streaming cap + partial-file removal
			w.(http.Flusher).Flush()
			w.Write(png)
		default:
			w.Write(png) // Content-Length known: rejected before touching disk
		}
	}))
	defer srv.Close()

	for _, tc := range []struct {
		name, url string
		guardOn   bool
	}{
		{"too large (content-length)", srv.URL + "/big", false},
		{"too large (chunked)", srv.URL + "/chunked", false},
		{"not an image", srv.URL + "/text", false},
		{"http error", srv.URL + "/missing", false},
		{"redirect loop", srv.URL + "/loop", false},
		{"loopback blocked", srv.URL, true},
		{"cloud metadata blocked", "http://169.254.169.254/latest/meta-data", true},
		{"localhost blocked", "http://localhost/x.png", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool, _, tmp := urlTestTool(t, 512)
			if tc.guardOn {
				tool.allowPrivateHosts = nil
			}
			result := tool.Execute(
				WithToolContext(context.Background(), "test", "chat1"), map[string]any{"path": tc.url},
			)
			if !result.IsError {
				t.Fatalf("expected error, got: %s", result.ForLLM)
			}
			t.Log(result.ForLLM)
			var left []string
			filepath.WalkDir(tmp, func(p string, d os.DirEntry, _ error) error {
				if d != nil && !d.IsDir() {
					left = append(left, p)
				}
				return nil
			})
			if len(left) != 0 {
				t.Errorf("files left behind: %v", left)
			}
		})
	}
}
