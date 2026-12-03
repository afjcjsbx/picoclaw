package toolshared

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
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
	return writeArtifactParts(dir, pattern, text)
}

// artifactDirName is the directory spills and archives live in, under the
// workspace or under an exec working directory.
const artifactDirName = ".artifacts"

// IsArtifactPath reports whether path points into a spill artifact directory.
// It is a property of the path, not of one root: exec writes its spills under
// its own working directory and the workspace holds the rest, so a check against
// a single <workspace>/.artifacts would miss the first kind. The path is cleaned
// first, so ".artifacts/../notes.txt" is not an artifact.
func IsArtifactPath(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(filepath.Clean(path)), "/") {
		if part == artifactDirName {
			return true
		}
	}
	return false
}

// ArtifactPathFor returns the path PersistTextArtifact would use for text in dir
// with pattern, without writing anything. Names are content-addressed, so the
// path is a pure function of dir, pattern and text. A caller can size a pointer
// to the artifact before deciding to create it, instead of writing the file and
// deleting it again: another result with the same content may already point at
// that path, and removing it would leave that pointer dangling.
func ArtifactPathFor(dir, pattern, text string) string {
	hasher := sha256.New()
	_, _ = io.WriteString(hasher, text)
	return filepath.Join(dir, contentArtifactName(pattern, hasher.Sum(nil)))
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
		path, err := writeArtifactParts(dir, pattern, text)
		return path, false, err
	}

	total := utf8.RuneCountInString(text)
	if total <= maxRunes {
		path, err := writeArtifactParts(dir, pattern, text)
		return path, false, err
	}

	headBudget, tailBudget := HeadTailBudgets(maxRunes)
	notice := fmt.Sprintf(
		"\n\n... [%s TRUNCATED - %s chars omitted out of %s total] ...\n\n",
		label, formatCount(total-headBudget-tailBudget), formatCount(total),
	)

	path, err := writeArtifactParts(
		dir,
		pattern,
		text[:runePrefixBytes(text, headBudget)],
		notice,
		text[runeSuffixStart(text, tailBudget):],
	)
	return path, true, err
}

// writeArtifactParts creates one artifact file and writes the parts in order.
// Writing a bounded window as separate parts keeps the kept content as views
// into the original string instead of a concatenated copy.
//
// The final name is content-addressed. Persisting the same bytes again reuses
// the same path instead of minting a new file, so the loop detector can see a
// repeated result and artifact-heavy turns do not fill the directory with
// duplicates. The content is hashed while it is written, so this adds one hash
// pass rather than buffering a second copy.
func writeArtifactParts(dir, pattern string, parts ...string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}

	tmpFile, err := os.CreateTemp(dir, ".artifact-*")
	if err != nil {
		return "", err
	}
	tmpPath := tmpFile.Name()
	hasher := sha256.New()
	writer := io.MultiWriter(tmpFile, hasher)
	for _, part := range parts {
		if _, err = io.WriteString(writer, part); err != nil {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
			return "", err
		}
	}
	if err = tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}

	path := filepath.Join(dir, contentArtifactName(pattern, hasher.Sum(nil)))
	if _, err := os.Stat(path); err == nil {
		_ = os.Remove(tmpPath)
		touchArtifact(path)
		pruneArtifactsAfterWrite(dir)
		return path, nil
	}
	if err := os.Rename(tmpPath, path); err != nil {
		// Another writer may have created the same content between the stat
		// and the rename (notably on Windows, where rename does not replace).
		if _, statErr := os.Stat(path); statErr == nil {
			_ = os.Remove(tmpPath)
			touchArtifact(path)
			pruneArtifactsAfterWrite(dir)
			return path, nil
		}
		_ = os.Remove(tmpPath)
		return "", err
	}

	pruneArtifactsAfterWrite(dir)
	return path, nil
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
