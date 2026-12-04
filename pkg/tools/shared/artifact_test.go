package toolshared

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sipeed/picoclaw/pkg/redact"
)

func TestPersistTextArtifact_WritesAndReadsBack(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "artifacts")

	path, err := PersistTextArtifact(dir, "sample_*.txt", "hello artifact")
	if err != nil {
		t.Fatalf("PersistTextArtifact: %v", err)
	}
	if filepath.Dir(path) != dir {
		t.Fatalf("artifact dir = %q, want %q", filepath.Dir(path), dir)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if string(data) != "hello artifact" {
		t.Fatalf("artifact contents = %q", string(data))
	}
}

func TestPersistTextArtifact_ContentAddressed(t *testing.T) {
	dir := t.TempDir()

	first, err := PersistTextArtifact(dir, "sample_*.txt", "same content")
	if err != nil {
		t.Fatalf("PersistTextArtifact: %v", err)
	}
	old := time.Now().Add(-time.Hour)
	if err = os.Chtimes(first, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	second, err := PersistTextArtifact(dir, "sample_*.txt", "same content")
	if err != nil {
		t.Fatalf("PersistTextArtifact again: %v", err)
	}
	if first != second {
		t.Fatalf("same content produced different paths: %q and %q", first, second)
	}
	info, err := os.Stat(second)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if !info.ModTime().After(old.Add(time.Minute)) {
		t.Fatalf("deduplicated artifact mtime was not refreshed: %v", info.ModTime())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("artifact directory has %d entries, want 1: %v", len(entries), entries)
	}
	if name := filepath.Base(first); len(name) != len("sample_")+16+len(".txt") {
		t.Fatalf("artifact name %q does not look content-addressed", name)
	}

	different, err := PersistTextArtifact(dir, "sample_*.txt", "other content")
	if err != nil {
		t.Fatalf("PersistTextArtifact different: %v", err)
	}
	if different == first {
		t.Fatal("different content reused the same artifact path")
	}
}

// TestPersistTextArtifactWindow_CapsWithHeadAndTail verifies the server-side
// artifact cap keeps the first and last parts of an oversized page around an
// explicit notice, so a capped artifact still reports what it lost.
func TestPersistTextArtifactWindow_CapsWithHeadAndTail(t *testing.T) {
	dir := t.TempDir()
	text := "HEAD " + strings.Repeat("m", 4000) + " TAIL"

	path, truncated, err := PersistTextArtifactWindow(dir, "window_*.txt", text, 100, "ARTIFACT")
	if err != nil {
		t.Fatalf("PersistTextArtifactWindow: %v", err)
	}
	if !truncated {
		t.Fatal("expected truncated=true for oversized text")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	stored := string(data)
	if !strings.HasPrefix(stored, "HEAD ") {
		t.Fatalf("expected head preserved, got %q", stored[:40])
	}
	if !strings.HasSuffix(stored, " TAIL") {
		t.Fatalf("expected tail preserved, got %q", stored[len(stored)-40:])
	}
	if !strings.Contains(stored, "[ARTIFACT TRUNCATED - ") {
		t.Fatalf("expected artifact truncation notice, got %q", stored)
	}
	if !strings.Contains(stored, "[ARTIFACT TRUNCATED - 3,910 chars omitted out of 4,010 total]") {
		t.Fatalf("expected honest counts in notice, got %q", stored)
	}
}

// TestPersistTextArtifact_RedactsRegisteredSecrets verifies that the artifact
// writer applies the same exact redaction as the model-facing filter, without
// materializing a second copy of the text.
func TestPersistTextArtifact_RedactsRegisteredSecrets(t *testing.T) {
	const secret = "sk-live-0123456789abcdef"
	redact.SetSecrets([]string{secret})
	t.Cleanup(func() { redact.SetSecrets(nil) })

	dir := t.TempDir()
	path, err := PersistTextArtifact(dir, "redacted_*.txt", "before "+secret+" after")
	if err != nil {
		t.Fatalf("PersistTextArtifact: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if strings.Contains(string(data), secret) {
		t.Fatalf("credential leaked to artifact: %q", string(data))
	}
	if !strings.Contains(string(data), redact.Marker) {
		t.Fatalf("expected %s in artifact: %q", redact.Marker, string(data))
	}
}

// TestPersistTextArtifactWindow_DoesNotSplitSecrets keeps a truncation cut from
// leaving a credential fragment in either the head or the tail of a capped
// artifact.
func TestPersistTextArtifactWindow_DoesNotSplitSecrets(t *testing.T) {
	const secret = "sk-live-0123456789abcdef"
	redact.SetSecrets([]string{secret})
	t.Cleanup(func() { redact.SetSecrets(nil) })

	// The secret straddles the 40/60 head/tail cuts in both directions.
	headText := strings.Repeat("a", 35) + secret + strings.Repeat("b", 200) + "TAIL"
	tailText := strings.Repeat("a", 200) + secret + strings.Repeat("b", 45)

	for _, text := range []string{headText, tailText} {
		path, truncated, err := PersistTextArtifactWindow(t.TempDir(), "window_*.txt", text, 100, "ARTIFACT")
		if err != nil {
			t.Fatalf("PersistTextArtifactWindow: %v", err)
		}
		if !truncated {
			t.Fatal("expected truncated=true")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read artifact: %v", err)
		}
		stored := string(data)
		for i := 0; i+4 <= len(secret); i++ {
			if strings.Contains(stored, secret[i:i+4]) {
				t.Fatalf("credential fragment %q leaked to artifact: %q", secret[i:i+4], stored)
			}
		}
	}
}

func TestPersistTextArtifactWindow_KeepsShortTextWhole(t *testing.T) {
	dir := t.TempDir()
	text := "short page"

	path, truncated, err := PersistTextArtifactWindow(dir, "window_*.txt", text, 100, "ARTIFACT")
	if err != nil {
		t.Fatalf("PersistTextArtifactWindow: %v", err)
	}
	if truncated {
		t.Fatal("expected truncated=false for text under the cap")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if string(data) != text {
		t.Fatalf("artifact contents = %q, want %q", string(data), text)
	}
}

// TestPersistTextArtifactWindow_RuneSafe verifies the cap counts characters,
// not bytes, so multibyte content is never cut mid-rune.
func TestPersistTextArtifactWindow_RuneSafe(t *testing.T) {
	dir := t.TempDir()
	text := strings.Repeat("日本語", 100)

	path, truncated, err := PersistTextArtifactWindow(dir, "window_*.txt", text, 20, "ARTIFACT")
	if err != nil {
		t.Fatalf("PersistTextArtifactWindow: %v", err)
	}
	if !truncated {
		t.Fatal("expected truncated=true")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if !utf8.Valid(data) {
		t.Fatal("expected valid UTF-8 artifact")
	}
}

func TestPruneArtifacts_RemovesStaleFiles(t *testing.T) {
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "old.txt")
	freshPath := filepath.Join(dir, "fresh.txt")
	for _, path := range []string{oldPath, freshPath} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(oldPath, old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	PruneArtifacts(dir, 24*time.Hour, 0)

	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("expected stale artifact removed, err=%v", err)
	}
	if _, err := os.Stat(freshPath); err != nil {
		t.Fatalf("expected fresh artifact kept, err=%v", err)
	}
}

func TestPruneArtifacts_EnforcesMaxFiles(t *testing.T) {
	dir := t.TempDir()
	for i := range 6 {
		path := filepath.Join(dir, fmt.Sprintf("a%d.txt", i))
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		mod := time.Now().Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatalf("chtimes: %v", err)
		}
	}

	PruneArtifacts(dir, time.Hour, 2)

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 artifacts after prune, got %d", len(entries))
	}
	for _, name := range []string{"a4.txt", "a5.txt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("expected newest %s kept: %v", name, err)
		}
	}
}

func TestSetArtifactRetention_AppliesToPersistTextArtifact(t *testing.T) {
	oldMaxAge, oldMaxFiles := ArtifactRetention()
	t.Cleanup(func() { SetArtifactRetention(oldMaxAge, oldMaxFiles) })
	SetArtifactRetention(time.Hour, 3)

	if gotAge, gotFiles := ArtifactRetention(); gotAge != time.Hour || gotFiles != 3 {
		t.Fatalf("ArtifactRetention() = (%s, %d), want (1h, 3)", gotAge, gotFiles)
	}

	dir := seedArtifactDir(t, 9)
	forgetArtifactPruneState(t, dir)

	persistArtifact(t, dir)
	if got := countArtifacts(t, dir); got != 3 {
		t.Fatalf("after configured prune: %d artifacts, want 3", got)
	}
}

// seedArtifactDir creates n artifact files with fresh modification times, so
// only the max-files retention rule can remove them.
func seedArtifactDir(t *testing.T, n int) string {
	t.Helper()
	dir := t.TempDir()
	for i := range n {
		path := filepath.Join(dir, fmt.Sprintf("seed_%03d.txt", i))
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", path, err)
		}
	}
	return dir
}

// forgetArtifactPruneState drops the process-global throttle entry for dir so
// the test does not inherit a prune from an earlier PersistTextArtifact call.
func forgetArtifactPruneState(t *testing.T, dir string) {
	t.Helper()
	t.Cleanup(func() { artifactPruneStates.Delete(dir) })
}

var artifactTestContent atomic.Uint64

func persistArtifact(t *testing.T, dir string) {
	t.Helper()
	content := fmt.Sprintf("payload-%d", artifactTestContent.Add(1))
	if _, err := PersistTextArtifact(dir, "artifact_*.txt", content); err != nil {
		t.Fatalf("PersistTextArtifact: %v", err)
	}
}

func countArtifacts(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	return len(entries)
}

// TestPersistTextArtifact_PrunesAfterBurstWrite covers the write-count arm of
// the throttle: the first write prunes, the next artifactPruneMaxWrites writes
// skip the scan, and the following write clears the backlog.
func TestPersistTextArtifact_PrunesAfterBurstWrite(t *testing.T) {
	dir := seedArtifactDir(t, DefaultArtifactMaxFiles+72)
	forgetArtifactPruneState(t, dir)

	persistArtifact(t, dir)
	if got := countArtifacts(t, dir); got != DefaultArtifactMaxFiles {
		t.Fatalf("after first write: %d artifacts, want %d", got, DefaultArtifactMaxFiles)
	}

	for i := 1; i <= artifactPruneMaxWrites; i++ {
		persistArtifact(t, dir)
		want := DefaultArtifactMaxFiles + i
		if got := countArtifacts(t, dir); got != want {
			t.Fatalf("write %d after prune: %d artifacts, want %d (scan should be skipped)", i+1, got, want)
		}
	}

	persistArtifact(t, dir)
	if got := countArtifacts(t, dir); got != DefaultArtifactMaxFiles {
		t.Fatalf("burst prune: %d artifacts, want %d", got, DefaultArtifactMaxFiles)
	}
}

// TestPersistTextArtifact_PrunesAfterInterval covers the time arm of the
// throttle: a directory that grew while the scan was skipped is pruned again
// once artifactPruneMinInterval has elapsed.
func TestPersistTextArtifact_PrunesAfterInterval(t *testing.T) {
	dir := seedArtifactDir(t, DefaultArtifactMaxFiles+72)
	forgetArtifactPruneState(t, dir)

	persistArtifact(t, dir)
	if got := countArtifacts(t, dir); got != DefaultArtifactMaxFiles {
		t.Fatalf("after first write: %d artifacts, want %d", got, DefaultArtifactMaxFiles)
	}

	// Within the interval the scan is skipped even when the directory is over
	// the retention target.
	for i := range 10 {
		path := filepath.Join(dir, fmt.Sprintf("extra_%02d.txt", i))
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	persistArtifact(t, dir)
	if got, want := countArtifacts(t, dir), DefaultArtifactMaxFiles+11; got != want {
		t.Fatalf("within interval: %d artifacts, want %d (scan should be skipped)", got, want)
	}

	// Pretend the interval elapsed instead of sleeping for a minute.
	value, ok := artifactPruneStates.Load(dir)
	if !ok {
		t.Fatal("missing prune state for the test directory")
	}
	state := value.(*artifactPruneState)
	state.mu.Lock()
	state.last = time.Now().Add(-2 * artifactPruneMinInterval)
	state.mu.Unlock()

	persistArtifact(t, dir)
	if got := countArtifacts(t, dir); got != DefaultArtifactMaxFiles {
		t.Fatalf("after interval: %d artifacts, want %d", got, DefaultArtifactMaxFiles)
	}
}

func TestArtifactPathFor_MatchesPersistedPathWithoutWriting(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "artifacts")

	predicted, digest := ArtifactPathFor(dir, "sample_*.txt", "hello artifact")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("ArtifactPathFor must not create %q (stat err = %v)", dir, err)
	}

	path, err := PersistTextArtifactDigest(dir, "sample_*.txt", digest, "hello artifact")
	if err != nil {
		t.Fatalf("PersistTextArtifactDigest: %v", err)
	}
	if path != predicted {
		t.Fatalf("persisted path = %q, predicted %q", path, predicted)
	}
	other, _ := ArtifactPathFor(dir, "sample_*.txt", "other content")
	if other == predicted {
		t.Fatal("different content must map to a different path")
	}
}
