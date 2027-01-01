package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/providers/common"
)

// toolImageFollowUp resolves one current-turn tool image and returns the media
// of the synthetic user message that carries it.
func toolImageFollowUp(t *testing.T, path string, opts mediaResolveOptions) []string {
	t.Helper()
	store := media.NewFileMediaStore()
	ref, err := store.Store(path, media.MediaMeta{}, "test")
	if err != nil {
		t.Fatal(err)
	}
	result := resolveMediaRefsWithOptions(
		[]providers.Message{toolResultPromptMessage("Image loaded", "call_1", []string{ref})}, store, opts, 0)
	if len(result) != 2 {
		t.Fatalf("want tool message plus follow-up, got %d messages", len(result))
	}
	return result[1].Media
}

func writeTestPNG(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tool-result.png")
	header := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53, 0xDE,
	}
	if err := os.WriteFile(path, header, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestResolveMediaRefs_LazyFilesKeepsImageAsFileRef(t *testing.T) {
	path := writeTestPNG(t)
	opts := mediaResolveOptions{maxSize: 20 << 20, lazyFiles: true}

	got := toolImageFollowUp(t, path, opts)
	if len(got) != 1 {
		t.Fatalf("want 1 media entry, got %d", len(got))
	}
	ref, ok := common.ParseFileMediaRef(got[0])
	if !ok || ref.MIME != "image/png" {
		t.Fatalf("want a file reference to a PNG, got %q", got[0])
	}
	if want, _ := filepath.EvalSymlinks(path); ref.Path != path && ref.Path != want {
		t.Fatalf("reference points at %q, want %q", ref.Path, path)
	}

	// Without the option the image is inlined as before.
	opts.lazyFiles = false
	if got = toolImageFollowUp(t, path, opts); !strings.HasPrefix(got[0], "data:image/png;base64,") {
		t.Fatalf("eager resolution must stay a data URL, got %.40q", got[0])
	}
}

func TestResolveMediaRefs_LazyFilesStillDownscalesAndHonorsMaxSize(t *testing.T) {
	jpg := writeTestJPEG(t, 800, 400)

	opts := testVisionOpts(100)
	opts.lazyFiles = true
	if got := toolImageFollowUp(t, jpg, opts); !strings.HasPrefix(got[0], "data:image/jpeg;base64,") {
		t.Fatalf("an image that needs downscaling is re-encoded in memory, got %.40q", got[0])
	}

	// Too big to send at all: no reference either.
	store := media.NewFileMediaStore()
	png := writeTestPNG(t)
	ref, _ := store.Store(png, media.MediaMeta{}, "test")
	tooBig := mediaResolveOptions{maxSize: 1, lazyFiles: true}
	result := resolveMediaRefsWithOptions(
		[]providers.Message{toolResultPromptMessage("Image loaded", "call_1", []string{ref})}, store, tooBig, 0)
	for _, m := range result {
		if len(m.Media) != 0 {
			t.Fatalf("an oversized image must not be referenced, got %v", m.Media)
		}
	}
}

type captureProvider struct {
	got     []providers.Message
	capable bool
}

func (p *captureProvider) Chat(
	_ context.Context, messages []providers.Message, _ []providers.ToolDefinition, _ string, _ map[string]any,
) (*providers.LLMResponse, error) {
	p.got = messages
	return &providers.LLMResponse{Content: "ok"}, nil
}

func (p *captureProvider) GetDefaultModel() string { return "" }
func (p *captureProvider) AcceptsFileMedia() bool  { return p.capable }

// The LLM call is where a file reference becomes what the provider can take.
func TestChatWithDuration_ConvertsFileMediaPerProvider(t *testing.T) {
	path := writeTestPNG(t)
	ref := common.NewFileMediaRef("image/png", path)
	messages := []providers.Message{{Role: "user", Media: []string{ref}}}

	for _, tc := range []struct {
		name    string
		capable bool
		want    func(string) bool
	}{
		{"streaming provider keeps the reference", true, func(s string) bool { return s == ref }},
		{"other providers get a data URL", false, func(s string) bool { return strings.HasPrefix(s, "data:image/png;base64,") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &captureProvider{capable: tc.capable}
			if _, err := chatWithDuration(context.Background(), p, messages, nil, "m", nil); err != nil {
				t.Fatal(err)
			}
			if len(p.got) != 1 || len(p.got[0].Media) != 1 || !tc.want(p.got[0].Media[0]) {
				t.Fatalf("provider saw %v", p.got)
			}
			if messages[0].Media[0] != ref {
				t.Fatal("the turn's messages must keep the reference for the next iteration")
			}
		})
	}
}

func TestChatRetryingTransient_ConvertsFileMedia(t *testing.T) {
	ref := common.NewFileMediaRef("image/png", writeTestPNG(t))
	for _, capable := range []bool{false, true} {
		p := &captureProvider{capable: capable}
		messages := []providers.Message{{Role: "user", Media: []string{ref}}}
		if _, err := chatRetryingTransient(context.Background(), p,
			messages, nil, "m", nil, llmRetry{}); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(p.got[0].Media[0], "data:image/png;base64,") {
			t.Fatalf("capable=%v: background calls must never see a file reference, got %q",
				capable, p.got[0].Media[0])
		}
		if messages[0].Media[0] != ref {
			t.Fatal("the caller's messages must not be modified")
		}
	}
}
