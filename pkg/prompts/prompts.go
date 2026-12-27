// Package prompts loads optional user prompt templates and guardrail files
// from the PicoClaw home directory. Files are cached by path, mtime and size,
// so a stat is the only cost while a file is unchanged.
package prompts

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

const (
	// DirName is the directory under PICOCLAW_HOME containing overrides.
	DirName = "prompts"
	// GuardrailsFile is the optional persistent instruction file.
	GuardrailsFile = "guardrails.md"

	maxTemplateFileBytes = 256 * 1024
	maxGuardrailsBytes   = 16 * 1024
	maxCachedFiles       = 32
)

type cacheEntry struct {
	modTime time.Time
	size    int64
	content string
	limit   int64
}

var fileCache = struct {
	mu    sync.Mutex
	files map[string]cacheEntry
}{files: make(map[string]cacheEntry)}

// Dir returns the prompt override directory under the PicoClaw home.
func Dir() string {
	return filepath.Join(config.GetHome(), DirName)
}

// GuardrailsPath returns the path of the persistent guardrails file.
func GuardrailsPath() string {
	return filepath.Join(config.GetHome(), GuardrailsFile)
}

// MaxGuardrailsBytes is the maximum number of bytes read from guardrails.md.
func MaxGuardrailsBytes() int {
	return maxGuardrailsBytes
}

// Render loads <PICOCLAW_HOME>/prompts/<name>.md when present, falling back to
// defaultTemplate, then replaces simple {{var}} placeholders from vars.
// Unknown placeholders are left untouched so template mistakes stay visible.
func Render(name, defaultTemplate string, vars map[string]string) string {
	if name != "" {
		if data, ok := ReadCached(filepath.Join(Dir(), name+".md"), maxTemplateFileBytes); ok {
			if content := strings.TrimSpace(data); content != "" {
				return Substitute(content, vars)
			}
		}
	}
	return Substitute(defaultTemplate, vars)
}

// Substitute replaces {{key}} tokens in template with vars in one pass.
func Substitute(template string, vars map[string]string) string {
	if template == "" || len(vars) == 0 {
		return template
	}
	oldnew := make([]string, 0, len(vars)*2)
	for key, value := range vars {
		if key == "" {
			continue
		}
		oldnew = append(oldnew, "{{"+key+"}}", value)
	}
	if len(oldnew) == 0 {
		return template
	}
	return strings.NewReplacer(oldnew...).Replace(template)
}

// ReadCached returns the content of path bounded to maxBytes. The file is
// re-read only when its mtime or size changes; a missing file clears the entry.
func ReadCached(path string, maxBytes int64) (string, bool) {
	if path == "" {
		return "", false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		dropCache(path)
		return "", false
	}
	if maxBytes <= 0 {
		maxBytes = maxTemplateFileBytes
	}

	fileCache.mu.Lock()
	defer fileCache.mu.Unlock()

	if entry, ok := fileCache.files[path]; ok &&
		entry.modTime.Equal(info.ModTime()) &&
		entry.size == info.Size() {
		switch {
		case entry.limit == maxBytes:
			return entry.content, true
		case entry.limit > maxBytes:
			return truncateUTF8(entry.content, maxBytes), true
		case entry.size <= entry.limit:
			// The cached copy holds the whole file, so no larger read is needed.
			return entry.content, true
		}
	}

	content, err := readFileBounded(path, maxBytes)
	if err != nil {
		delete(fileCache.files, path)
		return "", false
	}
	if len(fileCache.files) >= maxCachedFiles {
		// The set of prompt overrides is tiny; resetting is cheaper than an LRU
		// and only happens after many distinct paths have been requested.
		fileCache.files = make(map[string]cacheEntry)
	}
	fileCache.files[path] = cacheEntry{
		modTime: info.ModTime(),
		size:    info.Size(),
		content: content,
		limit:   maxBytes,
	}
	return content, true
}

func readFileBounded(path string, maxBytes int64) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) <= maxBytes {
		return string(data), nil
	}
	return truncateUTF8(string(data[:maxBytes]), maxBytes), nil
}

func truncateUTF8(s string, maxBytes int64) string {
	if maxBytes <= 0 {
		return ""
	}
	if int64(len(s)) <= maxBytes {
		return s
	}
	return strings.ToValidUTF8(s[:maxBytes], "")
}

func dropCache(path string) {
	fileCache.mu.Lock()
	delete(fileCache.files, path)
	fileCache.mu.Unlock()
}
