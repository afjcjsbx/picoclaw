package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sipeed/picoclaw/pkg/redact"
	"github.com/sipeed/picoclaw/pkg/textutil"
	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

// byteRangeReadFile stands in for the bytes and auto read_file modes, which read
// a byte range with offset and length.
type byteRangeReadFile struct{ *mockRegistryTool }

func (byteRangeReadFile) ReadsByteRange() {}

func registerByteRangeReadFile(reg *ToolRegistry) {
	reg.Register(byteRangeReadFile{newMockTool("read_file", "reads files")})
}

func newSpillTool(name string, result *toolshared.ToolResult) *mockRegistryTool {
	tool := newMockTool(name, "spill test tool")
	tool.result = result
	return tool
}

func TestExecuteWithContext_SpillsLargeResultToArtifact(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(32)

	large := strings.Repeat("tool output line\n", 50)
	reg.Register(newSpillTool("big_tool", toolshared.SilentResult(large)))

	result := reg.Execute(context.Background(), "big_tool", nil)

	// The full payload must not be inline, but a bounded preview must be.
	if utf8.RuneCountInString(result.ForLLM) >= utf8.RuneCountInString(strings.TrimSpace(large)) {
		t.Fatalf("expected ForLLM reduced, got %d runes", utf8.RuneCountInString(result.ForLLM))
	}
	if !strings.Contains(result.ForLLM, largeResultSpillSentinel) {
		t.Fatalf("expected spill sentinel, got %q", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "characters truncated") {
		t.Fatalf("expected honest omission marker, got %q", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "Full output saved as a local artifact") {
		t.Fatalf("expected artifact pointer, got %q", result.ForLLM)
	}
	if len(result.ArtifactTags) != 1 {
		t.Fatalf("expected 1 artifact tag, got %+v", result.ArtifactTags)
	}
	tag := result.ArtifactTags[0]
	const prefix = "[file:"
	if !strings.HasPrefix(tag, prefix) || !strings.HasSuffix(tag, "]") {
		t.Fatalf("expected file artifact tag, got %q", tag)
	}
	path := strings.TrimSuffix(strings.TrimPrefix(tag, prefix), "]")
	wantDir := filepath.Join(workspace, ".artifacts", "tool")
	if filepath.Dir(path) != wantDir {
		t.Fatalf("expected artifact in %q, got %q", wantDir, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected artifact file to be readable: %v", err)
	}
	if string(data) != strings.TrimSpace(large) {
		t.Fatalf("expected artifact file contents to match source text")
	}
	content := result.ContentForLLM()
	if !strings.Contains(content, "Local artifact paths: "+tag) {
		t.Fatalf("expected artifact path exposed to the model, got %q", content)
	}
	// The path must reach the model exactly once, not in both prose and tag.
	if n := strings.Count(content, path); n != 1 {
		t.Fatalf("expected artifact path once in model content, got %d times: %q", n, content)
	}
}

func TestExecuteWithContext_SpillRedactsRegisteredSecrets(t *testing.T) {
	const secret = "sk-live-0123456789abcdef"
	redact.SetSecrets([]string{secret})
	t.Cleanup(func() { redact.SetSecrets(nil) })

	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(32)

	large := "HEAD " + secret + "\n" + strings.Repeat("body line\n", 100) + "TAIL"
	reg.Register(newSpillTool("big_tool", toolshared.SilentResult(large)))

	result := reg.Execute(context.Background(), "big_tool", nil)
	if len(result.ArtifactTags) != 1 {
		t.Fatalf("expected 1 artifact tag, got %+v", result.ArtifactTags)
	}
	tag := result.ArtifactTags[0]
	path := strings.TrimSuffix(strings.TrimPrefix(tag, "[file:"), "]")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if strings.Contains(string(data), secret) {
		t.Fatalf("credential leaked to spill artifact: %q", string(data))
	}
	if !strings.Contains(string(data), redact.Marker) {
		t.Fatalf("expected %s in artifact: %q", redact.Marker, string(data))
	}
}

func TestExecuteWithContext_SpillKeepsHeadAndTailPreview(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(4096)

	large := "HEAD_MARKER_ALPHA " +
		strings.Repeat("the quick brown fox jumps over the lazy dog\n", 500) +
		"TAIL_MARKER_OMEGA"
	reg.Register(newSpillTool("big_tool", toolshared.SilentResult(large)))

	result := reg.Execute(context.Background(), "big_tool", nil)

	if !strings.Contains(result.ForLLM, "HEAD_MARKER_ALPHA") {
		t.Fatalf("expected head preview retained, got %q", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "TAIL_MARKER_OMEGA") {
		t.Fatalf("expected tail preview retained, got %q", result.ForLLM)
	}
	if utf8.RuneCountInString(result.ForLLM) >= utf8.RuneCountInString(strings.TrimSpace(large)) {
		t.Fatalf("expected a bounded preview, got %d runes", utf8.RuneCountInString(result.ForLLM))
	}
	if !strings.Contains(result.ForLLM, "characters truncated") {
		t.Fatalf("expected omission marker, got %q", result.ForLLM)
	}
}

func TestSpillLargeResultForcedReducesSubCapResult(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(64 * 1024)

	payload := strings.Repeat("forced spill line\n", 600)
	result := toolshared.SilentResult(payload)
	if !reg.SpillLargeResultForcedWithLimit(result, "exec", 64*1024) {
		t.Fatal("SpillLargeResultForcedWithLimit() = false, want true")
	}
	if !result.LargeResultSpilled {
		t.Fatal("result was not marked as spilled")
	}
	if got := utf8.RuneCountInString(result.ForLLM); got >= utf8.RuneCountInString(payload) {
		t.Fatalf("forced preview = %d runes, want fewer than the %d-rune payload", got, utf8.RuneCountInString(payload))
	}
	if !strings.Contains(result.ForLLM, largeResultSpillSentinel) {
		t.Fatalf("forced preview missing sentinel: %q", result.ForLLM)
	}
	if len(result.ArtifactTags) != 1 {
		t.Fatalf("artifact tags = %v, want one path", result.ArtifactTags)
	}
	path := strings.TrimSuffix(strings.TrimPrefix(result.ArtifactTags[0], "[file:"), "]")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if string(data) != strings.TrimSpace(payload) {
		t.Fatalf("artifact content differs: got %d bytes, want %d", len(data), len(strings.TrimSpace(payload)))
	}
}

func TestExecuteWithContext_UsesActiveModelBudget(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(64 * 1024)

	payload := strings.Repeat("tool output line\n", 1200)
	reg.Register(newSpillTool("exec", toolshared.SilentResult(payload)))

	ctx := toolshared.WithToolResultBudget(context.Background(), 8*1024)
	result := reg.ExecuteWithContext(ctx, "exec", nil, "", "", nil)
	if !result.LargeResultSpilled {
		t.Fatal("the active-model budget must override the larger registry default")
	}
	if got := utf8.RuneCountInString(result.ForLLM); got >= utf8.RuneCountInString(payload) {
		t.Fatalf("result = %d runes, want a bounded preview", got)
	}

	// Without a context budget the registry default applies and the result
	// stays inline.
	inline := reg.Execute(context.Background(), "exec", nil)
	if inline.LargeResultSpilled {
		t.Fatal("the registry default should keep this result inline")
	}
}

func TestSpillGuidanceIncludesOffsetsAndSafePage(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(4096)
	registerByteRangeReadFile(reg)

	payload := strings.Repeat("x", 300*1024)
	result := toolshared.SilentResult(payload)
	reg.SpillLargeResultWithLimit(result, "exec", 4096)

	page := artifactSafePageBytes(4096)
	tailStart := 300*1024 - largeResultPreviewTailRunes
	for _, want := range []string{
		"HOW TO READ THE ARTIFACT",
		fmt.Sprintf("Use length=%d or less", page),
		fmt.Sprintf("Next omitted bytes: read_file(offset=2048, length=%d)", page),
		// The tail is already inline in the preview; the second range covers the
		// last page of the omitted section, right before it.
		fmt.Sprintf("End of the omitted section: read_file(offset=%d, length=%d)", tailStart-page, page),
		"use search_files or exec (grep/sed)",
		"do not read it end-to-end",
	} {
		if !strings.Contains(result.ForLLM, want) {
			t.Fatalf("spill guidance missing %q:\n%.1500s", want, tail(result.ForLLM, 1500))
		}
	}
	if strings.Contains(result.ForLLM, "Tail: read_file") {
		t.Fatal("the tail is inline in the preview and must not be offered as a read")
	}
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// A small omitted section fits the first page: no second range is offered.
func TestArtifactReadGuidanceOmitsEndRangeForSmallGap(t *testing.T) {
	page := artifactSafePageBytes(4096)
	got := artifactReadInstructions(4096, pagingBytes, false, 10_000, 2048, 8976) // gap 6928 > page
	want := fmt.Sprintf("End of the omitted section: read_file(offset=%d, length=%d)", 8976-page, page)
	if !strings.Contains(got, want) {
		t.Fatalf("expected an end range for a gap larger than one page:\n%s", got)
	}
	got = artifactReadInstructions(4096, pagingBytes, false, 5_000, 2048, 3976) // gap 1928 <= page
	if strings.Contains(got, "End of the omitted section") {
		t.Fatalf("a gap that fits one page needs no end range:\n%s", got)
	}
}

// read_file_mode "lines" rejects offset/length, and without read_file there is
// nothing to call: the guidance must not name byte ranges in either case.
func TestSpillGuidanceFollowsTheAvailableReadTool(t *testing.T) {
	tests := []struct {
		name     string
		register func(*ToolRegistry)
		want     string
	}{
		{
			name:     "line mode",
			register: func(reg *ToolRegistry) { reg.Register(newMockTool("read_file", "reads files")) },
			want:     "start_line and max_lines",
		},
		{
			name:     "no read_file",
			register: func(*ToolRegistry) {},
			want:     "read_file is not available",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := NewToolRegistry()
			reg.SetWorkspace(t.TempDir())
			reg.SetMaxInlineResultRunes(4096)
			tt.register(reg)

			result := toolshared.SilentResult(strings.Repeat("x", 300*1024))
			reg.SpillLargeResultWithLimit(result, "exec", 4096)

			if !strings.Contains(result.ForLLM, tt.want) {
				t.Fatalf("guidance missing %q:\n%s", tt.want, tail(result.ForLLM, 1000))
			}
			for _, banned := range []string{"offset=", "length=", "Next omitted bytes"} {
				if strings.Contains(tail(result.ForLLM, 1000), banned) {
					t.Fatalf("guidance must not name %q for this read tool:\n%s", banned, tail(result.ForLLM, 1000))
				}
			}
		})
	}
}

func TestSpillLargeResultReusesContentAddressedPath(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(4096)

	payload := strings.Repeat("same spilled payload\n", 400)
	first := toolshared.SilentResult(payload)
	reg.SpillLargeResultWithLimit(first, "exec", 4096)
	second := toolshared.SilentResult(payload)
	reg.SpillLargeResultWithLimit(second, "exec", 4096)

	if len(first.ArtifactTags) != 1 || len(second.ArtifactTags) != 1 {
		t.Fatalf("artifact tags: first=%v second=%v", first.ArtifactTags, second.ArtifactTags)
	}
	if first.ArtifactTags[0] != second.ArtifactTags[0] {
		t.Fatalf("same content reused different artifacts: %q and %q",
			first.ArtifactTags[0], second.ArtifactTags[0])
	}
}

// The forced spill helper can bypass the self-paged pin when a caller asks for
// it explicitly. The turn budget does not select self-paged results.
func TestSpillLargeResultForcedBypassesReadFilePin(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(64 * 1024)

	result := toolshared.SilentResult(strings.Repeat("read_file aggregate spill\n", 600))
	result.SelfPaged = true
	if !reg.SpillLargeResultForcedWithLimit(result, "read_file", 64*1024) {
		t.Fatal("the explicit forced spill must still work for callers that bypass the pin")
	}
	if !result.LargeResultSpilled || len(result.ArtifactTags) != 1 {
		t.Fatalf("spilled=%v tags=%v, want one artifact", result.LargeResultSpilled, result.ArtifactTags)
	}
}

func TestExecuteWithContext_SpillIsIdempotent(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(32)

	large := strings.Repeat("tool output line\n", 50)
	reg.Register(newSpillTool("big_tool", toolshared.SilentResult(large)))

	result := reg.Execute(context.Background(), "big_tool", nil)
	first := result.ForLLM
	firstTag := result.ArtifactTags[0]

	// Simulate a second normalization pass (for example after an AfterTool hook).
	reg.SpillLargeResultWithLimit(result, "big_tool", 32)

	if result.ForLLM != first {
		t.Fatalf("expected idempotent spill, got %q", result.ForLLM)
	}
	if len(result.ArtifactTags) != 1 || result.ArtifactTags[0] != firstTag {
		t.Fatalf("expected no second artifact, got %+v", result.ArtifactTags)
	}
}

func TestExecuteWithContext_ReadFileIsPinnedFromSpill(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(4096)

	// read_file pages the original file itself. Spilling it would send the
	// model to a formatted copy, where each oversized page spills again.
	large := "[file: big.txt | total: 100000 bytes | read: bytes 0-65535]\n" +
		"[TRUNCATED - file has more content. Call read_file again with offset=1234 to continue.]\n\n" +
		strings.Repeat("body line\n", 5000)

	selfPaged := toolshared.SilentResult(large)
	selfPaged.SelfPaged = true // what the read tools set on their own page
	reg.Register(newSpillTool("read_file", selfPaged))
	result := reg.Execute(context.Background(), "read_file", nil)

	if result.LargeResultSpilled {
		t.Fatal("read_file result must not be spilled")
	}
	if len(result.ArtifactTags) != 0 {
		t.Fatalf("read_file result must not create an artifact, got %v", result.ArtifactTags)
	}
	if result.ForLLM != large {
		t.Fatalf("read_file result was modified: got %d runes, want %d", len([]rune(result.ForLLM)), len([]rune(large)))
	}
	if !strings.Contains(result.ForLLM, "offset=1234") {
		t.Fatalf("expected native read_file offset guidance preserved, got %q", result.ForLLM)
	}
}

// The pin is the tool's own claim about its output, not a property of the name:
// a result under the read_file name that the tool did not mark (for example one
// a hook built in its place) is bounded like any other.
func TestExecuteWithContext_UnmarkedReadFileResultIsSpilled(t *testing.T) {
	reg := NewToolRegistry()
	reg.SetWorkspace(t.TempDir())
	reg.SetMaxInlineResultRunes(4096)

	reg.Register(newSpillTool("read_file", toolshared.SilentResult(strings.Repeat("hooked payload\n", 5000))))
	result := reg.Execute(context.Background(), "read_file", nil)

	if !result.LargeResultSpilled || len(result.ArtifactTags) != 1 {
		t.Fatalf("spilled=%v tags=%v, want an unmarked read_file result spilled",
			result.LargeResultSpilled, result.ArtifactTags)
	}
}

func TestExecuteWithContext_SpillsPreTruncationText(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(4096)

	// What a truncating tool keeps after its own head+tail cut (exec, web_fetch).
	truncatedView := "HEAD_MARKER_ALPHA\n\n" +
		"... [OUTPUT TRUNCATED - 31,500 chars omitted out of 32,000 total] ...\n\n" +
		"TAIL_MARKER_OMEGA"
	full := "HEAD_MARKER_ALPHA\n" +
		strings.Repeat("the omitted middle line\n", 1000) +
		"TAIL_MARKER_OMEGA"
	result := toolshared.SilentResult(truncatedView)
	result.FullText = full

	reg.Register(newSpillTool("truncating_tool", result))

	got := reg.Execute(context.Background(), "truncating_tool", nil)

	if got.FullText != "" {
		t.Fatalf("expected FullText consumed by the spill, got %d runes", utf8.RuneCountInString(got.FullText))
	}
	// The preview must come from the pre-truncation text, not the cut view.
	if !strings.Contains(got.ForLLM, "HEAD_MARKER_ALPHA") ||
		!strings.Contains(got.ForLLM, "TAIL_MARKER_OMEGA") {
		t.Fatalf("expected head+tail of the full text, got %q", got.ForLLM)
	}
	if strings.Contains(got.ForLLM, "[OUTPUT TRUNCATED") {
		t.Fatalf("expected the truncated view replaced by the spill preview, got %q", got.ForLLM)
	}
	if len(got.ArtifactTags) != 1 {
		t.Fatalf("expected one artifact tag, got %+v", got.ArtifactTags)
	}
	path := strings.TrimSuffix(strings.TrimPrefix(got.ArtifactTags[0], "[file:"), "]")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected artifact readable: %v", err)
	}
	if string(data) != strings.TrimSpace(full) {
		t.Fatalf("expected the artifact to hold the pre-truncation text")
	}
}

func TestExecuteWithContext_SmallPreTruncationTextIsNotSpilled(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(4096)

	// The tool cut its output, but the full text fits the inline budget: keep
	// the tool's own (explicitly capped) view, and consume the side channel.
	truncatedView := "short capped view ... [CONTENT TRUNCATED - 20 chars omitted out of 40 total]"
	result := toolshared.SilentResult(truncatedView)
	result.FullText = strings.Repeat("y", 40)

	reg.Register(newSpillTool("small_truncating_tool", result))

	got := reg.Execute(context.Background(), "small_truncating_tool", nil)

	if got.FullText != "" {
		t.Fatalf("expected FullText cleared, got %q", got.FullText)
	}
	if got.ForLLM != truncatedView {
		t.Fatalf("expected the tool view untouched, got %q", got.ForLLM)
	}
	if len(got.ArtifactTags) != 0 {
		t.Fatalf("expected no artifact, got %+v", got.ArtifactTags)
	}
}

// TestExecuteWithContext_ForceArtifactPersistsFullTextBelowInlineBudget pins
// the web_fetch maxChars fix: the tool's requested preview stays inline, but
// the full page is still persisted even when it is smaller than the inline
// budget, because the model was explicitly given a cut view.
func TestExecuteWithContext_ForceArtifactPersistsFullTextBelowInlineBudget(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(4096)

	full := "HEAD_MARKER_ALPHA " + strings.Repeat("m", 1000) + " TAIL_MARKER_OMEGA"
	preview := "HEAD_MARKER_ALPHA ... [CONTENT TRUNCATED - 1,000 chars omitted out of 1,018 total] ... TAIL_MARKER_OMEGA"
	result := toolshared.SilentResult(preview)
	result.FullText = full
	result.ForceArtifact = true
	result.ArtifactMaxRunes = 2048

	reg.Register(newSpillTool("web_fetch", result))

	got := reg.Execute(context.Background(), "web_fetch", nil)

	if got.FullText != "" {
		t.Fatalf("expected FullText consumed, got %d chars", utf8.RuneCountInString(got.FullText))
	}
	if got.ForceArtifact || got.ArtifactMaxRunes != 0 {
		t.Fatalf("expected one-shot artifact fields cleared, got %+v", got)
	}
	if !strings.HasPrefix(got.ForLLM, "WARNING: web_fetch preview truncated;") {
		t.Fatalf("expected a front-loaded warning, got %q", got.ForLLM)
	}
	if !strings.Contains(got.ForLLM, "was saved as a local artifact") {
		t.Fatalf("expected the artifact pointer in the warning, got %q", got.ForLLM)
	}
	if !strings.HasSuffix(got.ForLLM, preview) {
		t.Fatalf("expected the tool's requested preview kept inline, got %q", got.ForLLM)
	}
	if !got.LargeResultSpilled {
		t.Fatal("expected the result marked as spilled so a hook cannot spill the preview again")
	}
	if len(got.ArtifactTags) != 1 {
		t.Fatalf("expected one artifact tag, got %+v", got.ArtifactTags)
	}

	path := strings.TrimSuffix(strings.TrimPrefix(got.ArtifactTags[0], "[file:"), "]")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected artifact readable: %v", err)
	}
	if string(data) != strings.TrimSpace(full) {
		t.Fatalf("expected the artifact to hold the full pre-truncation text")
	}
	content := got.ContentForLLM()
	if n := strings.Count(content, path); n != 1 {
		t.Fatalf("expected artifact path once in model content, got %d times", n)
	}
}

// TestExecuteWithContext_ForceArtifactGuidanceUsesPreviewOffsets pins the exact
// resume offset for a tool preview: the omitted middle starts where the head of
// the preview ends in the artifact, not at the length of the formatted preview.
func TestExecuteWithContext_ForceArtifactGuidanceUsesPreviewOffsets(t *testing.T) {
	var sb strings.Builder
	for i := 0; sb.Len() < 130_000; i++ {
		fmt.Fprintf(&sb, "%06d|", i)
	}
	full := sb.String()

	for _, tt := range []struct {
		name string
		lead string
	}{
		{"plain", ""},
		{"leading whitespace is not in the artifact", "\n\n  "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			workspace := t.TempDir()
			reg := NewToolRegistry()
			reg.SetWorkspace(workspace)
			reg.SetMaxInlineResultRunes(8192)
			registerByteRangeReadFile(reg)

			text := tt.lead + full
			const maxChars = 4000
			preview, truncated := textutil.TruncateHeadTailLabel(text, maxChars, "CONTENT")
			if !truncated {
				t.Fatal("expected the page to be truncated")
			}
			result := toolshared.SilentResult("URL: x\nTruncated: true\n\n" + preview)
			result.FullText = text
			result.ForceArtifact = true
			_, result.FullTextHeadEnd, result.FullTextTailStart, _ = textutil.TruncateHeadTailLabelWithBounds(
				text,
				maxChars,
				"CONTENT",
			)
			reg.Register(newSpillTool("web_fetch", result))

			got := reg.Execute(context.Background(), "web_fetch", nil)

			// The artifact is the trimmed text, while the head the model saw also
			// covers the leading whitespace: the omitted middle starts that much
			// earlier in the artifact.
			headBudget, _ := textutil.HeadTailBudgets(maxChars)
			headEnd := len(textutil.RunePrefix(text, headBudget)) - len(tt.lead)
			want := fmt.Sprintf("Next omitted bytes: read_file(offset=%d,", headEnd)
			if !strings.Contains(got.ForLLM, want) {
				t.Fatalf("guidance missing %q:\n%s", want, got.ForLLM)
			}
			if got.FullTextHeadEnd != 0 || got.FullTextTailStart != 0 {
				t.Fatalf("one-shot offsets not cleared: %d, %d", got.FullTextHeadEnd, got.FullTextTailStart)
			}
		})
	}
}

// TestExecuteWithContext_ForceArtifactWithoutPreviewOffsetsStaysOffsetless keeps
// the honest fallback: no offsets from the tool, no invented read ranges.
func TestExecuteWithContext_ForceArtifactWithoutPreviewOffsetsStaysOffsetless(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(4096)

	result := toolshared.SilentResult("short preview")
	result.FullText = strings.Repeat("m", 10_000)
	result.ForceArtifact = true
	reg.Register(newSpillTool("web_fetch", result))

	got := reg.Execute(context.Background(), "web_fetch", nil)

	if strings.Contains(got.ForLLM, "Next omitted bytes") {
		t.Fatalf("no offsets were provided, guidance must not invent one:\n%s", got.ForLLM)
	}
	if !strings.Contains(got.ForLLM, "HOW TO READ THE ARTIFACT") {
		t.Fatalf("expected the offset-less hint:\n%s", got.ForLLM)
	}
}

// TestExecuteWithContext_ForceArtifactReportsArtifactCap verifies that when the
// server-side cap cuts the artifact too, the model is told explicitly instead
// of being sent to an artifact that also lacks the answer.
func TestExecuteWithContext_ForceArtifactReportsArtifactCap(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(4096)

	full := "HEAD " + strings.Repeat("abcdefghij", 100) + " TAIL"
	preview := "HEAD ... [CONTENT TRUNCATED - 990 chars omitted out of 1,010 total] ... TAIL"
	result := toolshared.SilentResult(preview)
	result.FullText = full
	result.ForceArtifact = true
	result.ArtifactMaxRunes = 64

	reg.Register(newSpillTool("web_fetch", result))

	got := reg.Execute(context.Background(), "web_fetch", nil)

	if !strings.Contains(got.ForLLM, "artifact was truncated at 64 chars") {
		t.Fatalf("expected the artifact cap disclosed, got %q", got.ForLLM)
	}
	if !strings.Contains(got.ForLLM, "Use a structured endpoint or a narrower source") {
		t.Fatalf("expected recovery guidance, got %q", got.ForLLM)
	}
	if !strings.HasSuffix(got.ForLLM, preview) {
		t.Fatalf("expected the preview kept inline, got %q", got.ForLLM)
	}

	path := strings.TrimSuffix(strings.TrimPrefix(got.ArtifactTags[0], "[file:"), "]")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected artifact readable: %v", err)
	}
	stored := string(data)
	if !strings.Contains(stored, "[ARTIFACT TRUNCATED - ") {
		t.Fatalf("expected a truncation notice inside the capped artifact, got %q", stored)
	}
	if !strings.HasPrefix(stored, "HEAD ") || !strings.HasSuffix(stored, " TAIL") {
		t.Fatalf("expected head and tail of the page in the capped artifact, got %q", stored)
	}
	if utf8.RuneCountInString(stored) > 200 {
		t.Fatalf("expected the capped artifact bounded, got %d runes", utf8.RuneCountInString(stored))
	}
}

// TestExecuteWithContext_ForceArtifactLargeTextKeepsToolPreview verifies the
// oversized path: when the forced preview is small enough, the tool's requested
// view stays inline instead of being replaced by the generic head+tail preview,
// while the full page is still persisted.
func TestExecuteWithContext_ForceArtifactLargeTextKeepsToolPreview(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(4096)

	full := "HEAD_MARKER_ALPHA " + strings.Repeat("body line\n", 3000) + "TAIL_MARKER_OMEGA"
	preview := "short cut view"
	result := toolshared.SilentResult(preview)
	result.FullText = full
	result.ForceArtifact = true

	reg.Register(newSpillTool("web_fetch", result))

	got := reg.Execute(context.Background(), "web_fetch", nil)

	if !strings.HasPrefix(got.ForLLM, "WARNING: web_fetch preview truncated;") {
		t.Fatalf("expected a front-loaded warning, got %q", got.ForLLM)
	}
	if !strings.HasSuffix(got.ForLLM, preview) {
		t.Fatalf("expected the tool's requested preview kept inline, got %q", got.ForLLM)
	}
	if strings.Contains(got.ForLLM, largeResultSpillSentinel) {
		t.Fatalf("expected no generic spill preview, got %q", got.ForLLM)
	}
	if len(got.ArtifactTags) != 1 {
		t.Fatalf("expected one artifact tag, got %+v", got.ArtifactTags)
	}

	path := strings.TrimSuffix(strings.TrimPrefix(got.ArtifactTags[0], "[file:"), "]")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected artifact readable: %v", err)
	}
	if string(data) != strings.TrimSpace(full) {
		t.Fatalf("expected the artifact to hold the full pre-truncation text")
	}
}

// TestExecuteWithContext_ForceArtifactLargePreviewFallsBackToHeadTail verifies
// the guard: when the forced preview is itself as large as the inline budget,
// the spill keeps the generic bounded preview instead of inlining the whole
// tool envelope.
func TestExecuteWithContext_ForceArtifactLargePreviewFallsBackToHeadTail(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(4096)

	full := "HEAD_MARKER_ALPHA " + strings.Repeat("body line\n", 3000) + "TAIL_MARKER_OMEGA"
	result := toolshared.SilentResult(strings.Repeat("preview line\n", 400))
	result.FullText = full
	result.ForceArtifact = true

	reg.Register(newSpillTool("web_fetch", result))

	got := reg.Execute(context.Background(), "web_fetch", nil)

	if !strings.HasPrefix(got.ForLLM, "WARNING: web_fetch preview truncated;") {
		t.Fatalf("expected a front-loaded warning, got %q", got.ForLLM)
	}
	if !strings.Contains(got.ForLLM, largeResultSpillSentinel) {
		t.Fatalf("expected the generic spill preview, got %q", got.ForLLM)
	}
	if utf8.RuneCountInString(got.ForLLM) >= 5000 {
		t.Fatalf("expected a bounded preview, got %d runes", utf8.RuneCountInString(got.ForLLM))
	}
	if len(got.ArtifactTags) != 1 {
		t.Fatalf("expected one artifact tag, got %+v", got.ArtifactTags)
	}
}

// TestExecuteWithContext_ForceArtifactWithoutWorkspaceIsHonest verifies the
// warning does not claim a saved artifact when persistence is unavailable.
func TestExecuteWithContext_ForceArtifactWithoutWorkspaceIsHonest(t *testing.T) {
	reg := NewToolRegistry()
	reg.SetMaxInlineResultRunes(4096)

	preview := "cut view"
	result := toolshared.SilentResult(preview)
	result.FullText = strings.Repeat("z", 200)
	result.ForceArtifact = true

	reg.Register(newSpillTool("web_fetch", result))

	got := reg.Execute(context.Background(), "web_fetch", nil)

	if !strings.Contains(got.ForLLM, "could not be saved as an artifact") {
		t.Fatalf("expected an honest no-artifact warning, got %q", got.ForLLM)
	}
	if strings.Contains(got.ForLLM, "was saved as a local artifact") {
		t.Fatalf("must not claim an artifact was saved, got %q", got.ForLLM)
	}
	if !strings.HasSuffix(got.ForLLM, preview) {
		t.Fatalf("expected the preview kept inline, got %q", got.ForLLM)
	}
	if len(got.ArtifactTags) != 0 {
		t.Fatalf("expected no artifact tag, got %+v", got.ArtifactTags)
	}
}

// TestExecuteWithContext_WebFetchTruncatedPreviewPersistsFullArtifact lives in
// normalization_webfetch_e2e_test.go so it can import the integration tool
// without an in-package test import cycle.

func TestSpillLargeResult_AppliesToPostHookResult(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(64)

	// A hook-provided result that never went through tool execution.
	hookResult := toolshared.SilentResult(strings.Repeat("hook payload line\n", 100))
	reg.SpillLargeResultWithLimit(hookResult, "hooked_tool", 64)

	if !strings.Contains(hookResult.ForLLM, largeResultSpillSentinel) {
		t.Fatalf("expected post-hook result spilled, got %q", hookResult.ForLLM)
	}
	if len(hookResult.ArtifactTags) != 1 {
		t.Fatalf("expected one artifact tag, got %+v", hookResult.ArtifactTags)
	}
	source := strings.TrimSpace(strings.Repeat("hook payload line\n", 100))
	if utf8.RuneCountInString(hookResult.ForLLM) >= utf8.RuneCountInString(source) {
		t.Fatalf("expected post-hook result reduced")
	}
}

func TestExecuteWithContext_KeepsSmallResultInline(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(4096)

	reg.Register(newSpillTool("small_tool", toolshared.SilentResult("short output")))

	result := reg.Execute(context.Background(), "small_tool", nil)

	if result.ForLLM != "short output" {
		t.Fatalf("expected small result untouched, got %q", result.ForLLM)
	}
	if len(result.ArtifactTags) != 0 {
		t.Fatalf("expected no artifact tags, got %+v", result.ArtifactTags)
	}
}

func TestExecuteWithContext_SpillDisabledWithoutWorkspace(t *testing.T) {
	// SetWorkspace trims, so a blank workspace must behave like an unset one.
	for name, workspace := range map[string]string{"unset": "", "blank": "  \t "} {
		t.Run(name, func(t *testing.T) {
			reg := NewToolRegistry()
			reg.SetWorkspace(workspace)
			reg.SetMaxInlineResultRunes(8)

			large := strings.Repeat("tool output line\n", 50)
			reg.Register(newSpillTool("big_tool", toolshared.SilentResult(large)))

			result := reg.Execute(context.Background(), "big_tool", nil)

			if !strings.Contains(result.ForLLM, "tool output line") {
				t.Fatalf("expected large result inline when workspace is unset, got %q", result.ForLLM)
			}
			if len(result.ArtifactTags) != 0 {
				t.Fatalf("expected no artifact tags, got %+v", result.ArtifactTags)
			}
		})
	}
}

func TestExecuteWithContext_SpillDisabledByNonPositiveThreshold(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(0)

	large := strings.Repeat("tool output line\n", 50)
	reg.Register(newSpillTool("big_tool", toolshared.SilentResult(large)))

	result := reg.Execute(context.Background(), "big_tool", nil)

	if !strings.Contains(result.ForLLM, "tool output line") {
		t.Fatalf("expected large result inline when spill disabled, got %q", result.ForLLM)
	}
	if len(result.ArtifactTags) != 0 {
		t.Fatalf("expected no artifact tags, got %+v", result.ArtifactTags)
	}
}

func TestExecuteWithContext_DoesNotSpillResponseHandledResults(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(8)

	large := strings.Repeat("tool output line\n", 50)
	reg.Register(newSpillTool("send_tool", toolshared.SilentResult(large).WithResponseHandled()))

	result := reg.Execute(context.Background(), "send_tool", nil)

	if !strings.Contains(result.ForLLM, "tool output line") {
		t.Fatalf("expected handled result left inline, got %q", result.ForLLM)
	}
	if len(result.ArtifactTags) != 0 {
		t.Fatalf("expected no artifact tags, got %+v", result.ArtifactTags)
	}
}

func TestExecuteWithContext_SpillPreservesExistingArtifactTags(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(8)

	large := strings.Repeat("tool output line\n", 50)
	toolResult := toolshared.SilentResult(large)
	toolResult.ArtifactTags = []string{"[file:/tmp/existing.png]"}
	reg.Register(newSpillTool("big_tool", toolResult))

	result := reg.Execute(context.Background(), "big_tool", nil)

	if len(result.ArtifactTags) != 2 {
		t.Fatalf("expected existing tag preserved plus new tag, got %+v", result.ArtifactTags)
	}
	if result.ArtifactTags[0] != "[file:/tmp/existing.png]" {
		t.Fatalf("expected original tag first, got %+v", result.ArtifactTags)
	}
}

func TestExecuteWithContext_SpillFailureKeepsPreview(t *testing.T) {
	workspaceRoot := t.TempDir()
	workspaceFile := filepath.Join(workspaceRoot, "not-a-directory")
	if err := os.WriteFile(workspaceFile, []byte("x"), 0o600); err != nil {
		t.Fatalf("failed to create workspace file: %v", err)
	}

	reg := NewToolRegistry()
	reg.SetWorkspace(workspaceFile)
	reg.SetMaxInlineResultRunes(8)

	large := strings.Repeat("tool output line\n", 50)
	reg.Register(newSpillTool("big_tool", toolshared.SilentResult(large)))

	result := reg.Execute(context.Background(), "big_tool", nil)

	if utf8.RuneCountInString(result.ForLLM) >= utf8.RuneCountInString(strings.TrimSpace(large)) {
		t.Fatalf("expected ForLLM reduced on persistence failure, got %q", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, largeResultSpillSentinel) {
		t.Fatalf("expected spill sentinel on failure path, got %q", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "persistence failed") {
		t.Fatalf("expected persistence failure note, got %q", result.ForLLM)
	}
	if len(result.ArtifactTags) != 0 {
		t.Fatalf("expected no artifact tags on persistence failure, got %+v", result.ArtifactTags)
	}
}

func TestToolRegistry_CloneCopiesSpillSettings(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(1234)

	clone := reg.Clone()
	if clone.workspace != workspace {
		t.Fatalf("clone workspace = %q, want %q", clone.workspace, workspace)
	}
	if clone.maxInlineResultRunes != 1234 {
		t.Fatalf("clone maxInlineResultRunes = %d, want 1234", clone.maxInlineResultRunes)
	}
}

func TestExecuteWithContext_SpillNotBypassedByForgedSentinel(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(32)

	// Tool-controlled output that happens to contain the spill marker must not
	// be mistaken for an already-spilled result.
	large := largeResultSpillSentinel + "\n" + strings.Repeat("tool output line\n", 50)
	reg.Register(newSpillTool("big_tool", toolshared.SilentResult(large)))

	result := reg.Execute(context.Background(), "big_tool", nil)

	if len(result.ArtifactTags) != 1 {
		t.Fatalf("expected forged sentinel to still spill, got tags %+v", result.ArtifactTags)
	}
	if utf8.RuneCountInString(result.ForLLM) >= utf8.RuneCountInString(strings.TrimSpace(large)) {
		t.Fatalf("expected ForLLM reduced, got %d runes", utf8.RuneCountInString(result.ForLLM))
	}
}

func TestBuildLargeResultPreview_MultibyteBoundaries(t *testing.T) {
	// 'é' is 2 bytes, '世' is 3 bytes: slicing by byte instead of rune would
	// split a character and produce invalid UTF-8.
	text := strings.Repeat("é", 40) + strings.Repeat("世", 40) + strings.Repeat("x", 40)
	total := utf8.RuneCountInString(text)

	preview, omitted, headRunes, tailRunes := buildLargeResultPreview(text, total, 30)

	if !utf8.ValidString(preview) {
		t.Fatalf("preview is not valid UTF-8: %q", preview)
	}
	if headRunes+tailRunes != 30 || omitted != total-30 {
		t.Fatalf("unexpected budgets: head=%d tail=%d omitted=%d", headRunes, tailRunes, omitted)
	}
	if !strings.HasPrefix(preview, strings.Repeat("é", headRunes)) {
		t.Fatalf("expected preview to start with %d head runes, got %q", headRunes, preview)
	}
	if !strings.HasSuffix(preview, strings.Repeat("x", tailRunes)) {
		t.Fatalf("expected preview to end with %d tail runes, got %q", tailRunes, preview)
	}
}

func TestBuildLargeResultPreview_BudgetInvariants(t *testing.T) {
	// For any oversized input (total > maxRunes > 0) the preview must omit at
	// least one rune and keep a non-empty tail; the builder relies on this
	// instead of re-checking it.
	caps := []int{1, 2, 3, 7, 30, 3071, 3072, 3073, 16 * 1024}
	for _, maxRunes := range caps {
		for _, extra := range []int{1, 2, 5000} {
			total := maxRunes + extra
			text := strings.Repeat("é", total)

			preview, omitted, headRunes, tailRunes := buildLargeResultPreview(text, total, maxRunes)

			if headRunes < 0 || tailRunes < 1 {
				t.Fatalf("max=%d total=%d: bad budgets head=%d tail=%d", maxRunes, total, headRunes, tailRunes)
			}
			if headRunes+tailRunes > maxRunes {
				t.Fatalf("max=%d total=%d: preview %d+%d exceeds cap", maxRunes, total, headRunes, tailRunes)
			}
			if omitted != total-headRunes-tailRunes || omitted < 1 {
				t.Fatalf("max=%d total=%d: omitted=%d", maxRunes, total, omitted)
			}
			if !utf8.ValidString(preview) {
				t.Fatalf("max=%d total=%d: invalid UTF-8 preview", maxRunes, total)
			}
		}
	}
}

func TestBuildLargeResultPreview_DoesNotCopyWholeText(t *testing.T) {
	text := strings.Repeat("a", 4<<20)
	total := utf8.RuneCountInString(text)

	// A []rune copy of the input would allocate ~4x its size (16MB here); the
	// preview itself only needs a few KB.
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	buildLargeResultPreview(text, total, 16*1024)
	runtime.ReadMemStats(&after)
	if grown := after.TotalAlloc - before.TotalAlloc; grown > 64<<10 {
		t.Fatalf("preview allocated %d bytes for a %d byte input", grown, len(text))
	}
}

func TestPageableToolResultText_TextOnlyPayloadIsVerbatim(t *testing.T) {
	// Non-MCP tools return their content unchanged regardless of shape.
	content := `{"text": "line one\nline two"}`
	if got := pageableToolResultText(content, "exec"); got != content {
		t.Fatalf("pageableToolResultText() = %q, want verbatim %q", got, content)
	}
}

func TestPageableToolResultText_NonMCPContentIsAlwaysVerbatim(t *testing.T) {
	// Non-MCP tools always get their content back unchanged, regardless of
	// whether it looks like a JSON envelope or a recognizable shape.
	cases := []struct {
		name    string
		content string
	}{
		{"ordinary tool JSON", `{"output": "line\n", "exit_code": 0}`},
		{"mcp shape from exec", `{"result": "line\n"}`},
		{"plain text", "line one\nline two"},
		{"array payload", `[1, 2, 3]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := pageableToolResultText(tc.content, "exec"); got != tc.content {
				t.Fatalf("pageableToolResultText() = %q, want verbatim %q", got, tc.content)
			}
		})
	}
}

func TestExecuteWithContext_SpillUnwrapsMCPServerEnvelope(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(512)

	body := strings.Repeat("pageable content line\n", 200)
	envelope, err := json.Marshal(map[string]any{
		"result":            body,
		"structuredContent": map[string]any{"answer": 42},
	})
	if err != nil {
		t.Fatalf("failed to build envelope: %v", err)
	}
	reg.Register(newSpillTool("mcp_github_get_file", toolshared.SilentResult(string(envelope))))

	result := reg.Execute(context.Background(), "mcp_github_get_file", nil)

	if !strings.Contains(result.ForLLM, "pageable content line\n") {
		t.Fatalf("expected real newlines in preview, got %q", result.ForLLM)
	}
	if strings.Contains(result.ForLLM, `\npageable`) {
		t.Fatalf("expected no escaped newlines in preview, got %q", result.ForLLM)
	}
	if len(result.ArtifactTags) != 1 {
		t.Fatalf("expected 1 artifact tag, got %+v", result.ArtifactTags)
	}
	path := strings.TrimSuffix(strings.TrimPrefix(result.ArtifactTags[0], "[file:"), "]")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected artifact file to be readable: %v", err)
	}
	artifact := string(data)
	if !strings.Contains(artifact, "pageable content line\n") {
		t.Fatalf("expected artifact to keep real newlines, got %q", artifact[:min(200, len(artifact))])
	}
	if !strings.Contains(artifact, toolshared.MCPResultMetadataTag) {
		t.Fatalf("expected the mcp-result-metadata block in artifact")
	}
	if !strings.Contains(artifact, `"structuredContent"`) {
		t.Fatalf("expected structuredContent preserved as metadata, got %q", artifact[max(0, len(artifact)-300):])
	}
}

// TestExecuteWithContext_WebFetchPlainTextArtifactIsPageable verifies that a
// large web_fetch result (new plain-text header + content format) spills an
// artifact with real newlines, so read_file paging works. This covers the
// non-truncated path where ForLLM itself exceeds the inline budget.
func TestExecuteWithContext_WebFetchPlainTextArtifactIsPageable(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(512)

	body := strings.Repeat("line of content\n", 200)
	header := "URL: https://example.com/page\nStatus: 200\nExtractor: markdown\nTruncated: false\nLength: 3200\n\n"
	reg.Register(newSpillTool("web_fetch", toolshared.SilentResult(header+body)))

	result := reg.Execute(context.Background(), "web_fetch", nil)

	if len(result.ArtifactTags) != 1 {
		t.Fatalf("expected 1 artifact tag, got %+v", result.ArtifactTags)
	}
	path := strings.TrimSuffix(strings.TrimPrefix(result.ArtifactTags[0], "[file:"), "]")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected artifact file to be readable: %v", err)
	}
	// Artifact must have real newlines so read_file paging works.
	if !strings.Contains(string(data), "line of content\n") {
		t.Fatalf("expected real newlines in artifact, got %q", string(data)[:min(200, len(string(data)))])
	}
	if strings.Contains(string(data), `\nline`) {
		t.Fatalf("expected no escaped newlines in artifact")
	}
}

func TestExecuteWithContext_SpillKeepsOpaqueJSONVerbatim(t *testing.T) {
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(32)

	opaque := "{\"output\": \"" + strings.Repeat(`x\n`, 100) + "\", \"exit_code\": 0}"
	reg.Register(newSpillTool("exec", toolshared.SilentResult(opaque)))

	result := reg.Execute(context.Background(), "exec", nil)

	if len(result.ArtifactTags) != 1 {
		t.Fatalf("expected 1 artifact tag, got %+v", result.ArtifactTags)
	}
	path := strings.TrimSuffix(strings.TrimPrefix(result.ArtifactTags[0], "[file:"), "]")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected artifact file to be readable: %v", err)
	}
	if string(data) != strings.TrimSpace(opaque) {
		t.Fatalf("expected opaque JSON artifact verbatim, got %q", string(data))
	}
}

func TestExecuteWithContext_SpillKeepsTextOnlyJSONVerbatim(t *testing.T) {
	// Non-MCP tools return their JSON content verbatim; {"text": "..."} from
	// exec is not an MCP envelope and must stay byte-for-byte unchanged.
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(32)

	opaque := "{\"text\": \"" + strings.Repeat(`x\n`, 100) + "\"}"
	reg.Register(newSpillTool("exec", toolshared.SilentResult(opaque)))

	result := reg.Execute(context.Background(), "exec", nil)

	if len(result.ArtifactTags) != 1 {
		t.Fatalf("expected 1 artifact tag, got %+v", result.ArtifactTags)
	}
	path := strings.TrimSuffix(strings.TrimPrefix(result.ArtifactTags[0], "[file:"), "]")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected artifact file to be readable: %v", err)
	}
	if string(data) != strings.TrimSpace(opaque) {
		t.Fatalf("expected text-only JSON artifact verbatim, got %q", string(data))
	}
}

func TestExecuteWithContext_SpillKeepsExecResultOnlyJSONVerbatim(t *testing.T) {
	// {"result": "..."} is a generic JSON shape, not proof of an MCP payload.
	// Non-MCP results must keep their exact bytes so jq workflows survive.
	workspace := t.TempDir()
	reg := NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(32)

	opaque := "{\"result\": \"" + strings.Repeat(`x\n`, 100) + "\"}"
	reg.Register(newSpillTool("exec", toolshared.SilentResult(opaque)))

	result := reg.Execute(context.Background(), "exec", nil)

	if len(result.ArtifactTags) != 1 {
		t.Fatalf("expected 1 artifact tag, got %+v", result.ArtifactTags)
	}
	path := strings.TrimSuffix(strings.TrimPrefix(result.ArtifactTags[0], "[file:"), "]")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected artifact file to be readable: %v", err)
	}
	if string(data) != strings.TrimSpace(opaque) {
		t.Fatalf("expected exec result-only JSON artifact verbatim, got %q", string(data))
	}
}
