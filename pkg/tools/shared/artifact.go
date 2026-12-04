package toolshared

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sipeed/picoclaw/pkg/redact"
	"github.com/sipeed/picoclaw/pkg/textutil"
)

// Artifact retention bounds. Artifact directories (for example
// <workspace>/.artifacts/mcp and <workspace>/.artifacts/tool) are pruned on
// write so a long-lived process cannot grow them without bound.
const (
	// DefaultArtifactMaxAge is the default maximum age of an artifact file
	// before it is pruned. SetArtifactRetention overrides it.
	DefaultArtifactMaxAge = 24 * time.Hour
	// DefaultArtifactMaxFiles is the default maximum number of files kept per
	// artifact directory once age-based pruning has run. SetArtifactRetention
	// overrides it.
	DefaultArtifactMaxFiles = 128
)

const (
	// artifactPruneMinInterval bounds how often a directory is scanned. Spills
	// can happen several times per turn, and each scan reads every entry.
	artifactPruneMinInterval = time.Minute
	// artifactPruneMaxWrites forces a scan after this many unpruned writes, so
	// a burst cannot grow the directory far past the configured max-files
	// bound.
	artifactPruneMaxWrites = 8
)

type artifactPruneState struct {
	mu     sync.Mutex
	last   time.Time
	writes int
}

var artifactPruneStates sync.Map // dir -> *artifactPruneState

var (
	artifactRetentionMu sync.RWMutex
	artifactMaxAge      = DefaultArtifactMaxAge
	artifactMaxFiles    = DefaultArtifactMaxFiles
)

// SetArtifactRetention configures how long artifact files are kept and how
// many are kept per directory. A non-positive maxAge disables age-based
// pruning; a non-positive maxFiles disables the count bound. The defaults are
// DefaultArtifactMaxAge and DefaultArtifactMaxFiles.
func SetArtifactRetention(maxAge time.Duration, maxFiles int) {
	artifactRetentionMu.Lock()
	defer artifactRetentionMu.Unlock()
	artifactMaxAge = maxAge
	artifactMaxFiles = maxFiles
}

// ArtifactRetention returns the active artifact retention policy.
func ArtifactRetention() (maxAge time.Duration, maxFiles int) {
	artifactRetentionMu.RLock()
	defer artifactRetentionMu.RUnlock()
	return artifactMaxAge, artifactMaxFiles
}

// pruneArtifactsAfterWrite prunes dir at most once per interval, or after a
// burst of writes, instead of rescanning it on every single spill.
func pruneArtifactsAfterWrite(dir string) {
	value, _ := artifactPruneStates.LoadOrStore(dir, &artifactPruneState{})
	state := value.(*artifactPruneState)

	state.mu.Lock()
	if !state.last.IsZero() &&
		state.writes < artifactPruneMaxWrites &&
		time.Since(state.last) < artifactPruneMinInterval {
		state.writes++
		state.mu.Unlock()
		return
	}
	state.last = time.Now()
	state.writes = 0
	state.mu.Unlock()

	maxAge, maxFiles := ArtifactRetention()
	PruneArtifacts(dir, maxAge, maxFiles)
}

// PersistTextArtifact writes text to a new file in dir using the given
// os.CreateTemp pattern, then prunes the directory (throttled across rapid
// consecutive writes). It returns the created file path. The caller is
// responsible for choosing dir and pattern.
func PersistTextArtifact(dir, pattern, text string) (string, error) {
	return persistTextArtifact(dir, pattern, nil, text)
}

// PersistTextArtifactDigest is PersistTextArtifact for content whose SHA-256
// digest is already known, so a caller that sized a pointer to the artifact
// does not hash the same bytes twice.
func PersistTextArtifactDigest(dir, pattern string, digest []byte, text string) (string, error) {
	return persistTextArtifact(dir, pattern, digest, text)
}

// ArtifactPathFor returns the path PersistTextArtifact would use for text in
// dir with pattern, and the SHA-256 digest that names it, without writing
// anything. The digest covers the source text, before redaction, so the path is
// a pure function of dir, pattern and text and does not move when the registered
// secrets change. A caller can size a pointer to the artifact before deciding to
// create it, instead of writing the file and deleting it again: another result
// with the same content may already point at that path, and removing it would
// leave that pointer dangling. The digest lets PersistTextArtifactDigest write
// the same content without hashing it a second time.
func ArtifactPathFor(dir, pattern, text string) (path string, digest []byte) {
	hasher := sha256.New()
	_, _ = io.WriteString(hasher, text)
	digest = hasher.Sum(nil)
	return filepath.Join(dir, contentArtifactName(pattern, digest)), digest
}

// PersistTextArtifactWindow is PersistTextArtifact with an optional rune cap.
// When text is longer than maxRunes, it stores the first 40% and the last 60%
// of the budget around an "[LABEL TRUNCATED - N chars omitted out of T total]"
// notice and reports truncated=true. A non-positive maxRunes stores the whole
// text.
//
// The head and tail are written straight from the source string, so capping a
// multi-megabyte page does not allocate a second copy of the kept window.
func PersistTextArtifactWindow(dir, pattern, text string, maxRunes int, label string) (string, bool, error) {
	if maxRunes <= 0 {
		path, err := persistTextArtifact(dir, pattern, nil, text)
		return path, false, err
	}

	total := utf8.RuneCountInString(text)
	if total <= maxRunes {
		path, err := persistTextArtifact(dir, pattern, nil, text)
		return path, false, err
	}

	headBudget, tailBudget := textutil.HeadTailBudgets(maxRunes)
	headEnd, tailStart := textutil.HeadTailOffsets(text, headBudget, tailBudget)
	// Never leave an unmatchable fragment of a registered credential at a
	// truncation boundary: widen each kept window by the longest credential so
	// a crossing secret stays whole in the head or in the tail.
	padding := redact.MaxSecretLen()
	headEnd = min(headEnd+padding, len(text))
	tailStart = max(tailStart-padding, 0)
	if tailStart < headEnd {
		tailStart = headEnd
	}
	omitted := total - utf8.RuneCountInString(text[:headEnd]) - utf8.RuneCountInString(text[tailStart:])
	if omitted < 0 {
		omitted = 0
	}
	notice := textutil.HeadTailNotice(label, omitted, total)

	path, err := persistTextArtifact(
		dir,
		pattern,
		nil,
		text[:headEnd],
		notice,
		text[tailStart:],
	)
	return path, true, err
}

// persistTextArtifact creates one artifact file and writes the parts in order.
// Writing a bounded window as separate parts keeps the kept content as views
// into the original string instead of a concatenated copy. A nil digest is
// computed from the source parts while the content is written; otherwise the
// caller's digest names the file and the bytes are not hashed again.
//
// The final name is content-addressed over the source text. Persisting the same
// source again reuses the same path instead of minting a new file, so the loop
// detector can see a repeated result and artifact-heavy turns do not fill the
// directory with duplicates.
func persistTextArtifact(dir, pattern string, digest []byte, parts ...string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}

	tmpFile, err := os.CreateTemp(dir, ".artifact-*")
	if err != nil {
		return "", err
	}
	tmpPath := tmpFile.Name()
	hasher := sha256.New()
	// Stream through the redaction writer so configured credentials never reach
	// disk. Only the longest-registered-secret tail is buffered, never the
	// payload; SafeCut/SafeStart keep truncation cuts from splitting a secret.
	// The digest is taken from the source parts, matching ArtifactPathFor, so
	// the path does not change when redaction changes the stored bytes.
	out := redact.Writer(tmpFile)
	for _, part := range parts {
		if digest == nil {
			_, _ = io.WriteString(hasher, part)
		}
		if _, err = io.WriteString(out, part); err != nil {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
			return "", err
		}
		// Parts are not contiguous source text (the notice separates head and
		// tail), so flush the carry buffer between them instead of letting a
		// partial credential from one part join the next.
		if flusher, ok := out.(interface{ Flush() error }); ok {
			if err = flusher.Flush(); err != nil {
				_ = tmpFile.Close()
				_ = os.Remove(tmpPath)
				return "", err
			}
		}
	}
	if err = out.Close(); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err = tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if digest == nil {
		digest = hasher.Sum(nil)
	}

	path := filepath.Join(dir, contentArtifactName(pattern, digest))
	if _, err := os.Stat(path); err == nil {
		reuseArtifact(tmpPath, path, dir)
		return path, nil
	}
	if err := os.Rename(tmpPath, path); err != nil {
		// Another writer may have created the same content between the stat
		// and the rename (notably on Windows, where rename does not replace).
		if _, statErr := os.Stat(path); statErr == nil {
			reuseArtifact(tmpPath, path, dir)
			return path, nil
		}
		_ = os.Remove(tmpPath)
		return "", err
	}

	pruneArtifactsAfterWrite(dir)
	return path, nil
}

// reuseArtifact drops the temp copy and keeps an existing content-addressed
// file alive. The retention clock is refreshed because a still-referenced
// artifact must not be pruned while a fresh result points at it.
func reuseArtifact(tmpPath, path, dir string) {
	_ = os.Remove(tmpPath)
	touchArtifact(path)
	pruneArtifactsAfterWrite(dir)
}

// touchArtifact refreshes the retention clock when a deduplicated write reuses
// an existing content-addressed file. Without it, a reused artifact could be
// pruned while a fresh result still points at it.
func touchArtifact(path string) {
	now := time.Now()
	_ = os.Chtimes(path, now, now)
}

// contentArtifactName names an artifact after the SHA-256 of its content.
func contentArtifactName(pattern string, sum []byte) string {
	return artifactName(pattern, hex.EncodeToString(sum)[:16])
}

// artifactName replaces the first '*' in an os.CreateTemp-style pattern with
// the content digest. Patterns without a '*' get a digest suffix.
func artifactName(pattern, digest string) string {
	if i := strings.IndexByte(pattern, '*'); i >= 0 {
		return pattern[:i] + digest + pattern[i+1:]
	}
	return pattern + "_" + digest
}

// PruneArtifacts bounds an artifact directory: it removes files older than
// maxAge and, if the directory still exceeds maxFiles, the oldest ones.
// Cleanup is best-effort and never fails the tool call.
func PruneArtifacts(dir string, maxAge time.Duration, maxFiles int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}

	type artifact struct {
		path    string
		modTime time.Time
	}
	files := make([]artifact, 0, len(entries))
	cutoff := time.Now().Add(-maxAge)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if maxAge > 0 && info.ModTime().Before(cutoff) {
			_ = os.Remove(path)
			continue
		}
		files = append(files, artifact{path: path, modTime: info.ModTime()})
	}

	if maxFiles <= 0 || len(files) <= maxFiles {
		return
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].modTime.Before(files[j].modTime)
	})
	for _, file := range files[:len(files)-maxFiles] {
		_ = os.Remove(file.path)
	}
}
