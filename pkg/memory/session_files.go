package memory

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/usage"
)

// MaxSessionMetaBytes bounds one metadata read. Summaries are small, and a
// corrupt or hostile .meta.json must not allocate without a limit.
const MaxSessionMetaBytes = 4 << 20

// SessionFileBase returns the sanitized filename stem shared by a session's
// JSONL history and metadata files.
func SessionFileBase(sessionKey string) string {
	return sanitizeKey(sessionKey)
}

func sessionBasePath(dir, sessionKey string) string {
	return filepath.Join(dir, SessionFileBase(sessionKey))
}

// ReadSessionMeta reads the metadata of sessionKey from dir. A missing file is
// not an error: hasMeta is false. Zero timestamps are filled from the JSONL
// modification time so callers do not need a second stat for sessions written
// before timestamps were tracked.
func ReadSessionMeta(dir, sessionKey string) (SessionMeta, bool, error) {
	base := sessionBasePath(dir, sessionKey)

	data, err := os.ReadFile(base + ".meta.json")
	if err != nil && !os.IsNotExist(err) {
		return SessionMeta{}, false, fmt.Errorf("memory: read meta: %w", err)
	}

	hasMeta := err == nil
	var meta SessionMeta
	if hasMeta {
		if err := json.Unmarshal(data, &meta); err != nil {
			return SessionMeta{}, true, fmt.Errorf("memory: decode meta: %w", err)
		}
	}
	if meta.CreatedAt.IsZero() || meta.UpdatedAt.IsZero() {
		if info, statErr := os.Stat(base + ".jsonl"); statErr == nil {
			if meta.CreatedAt.IsZero() {
				meta.CreatedAt = info.ModTime()
			}
			if meta.UpdatedAt.IsZero() {
				meta.UpdatedAt = info.ModTime()
			}
		}
	}
	return meta, hasMeta, nil
}

// ReadSessionMessages returns the retained messages of sessionKey. found
// reports whether the JSONL file exists: cleared sessions keep an empty file
// and are still found, while a missing file is not an error.
func ReadSessionMessages(
	dir, sessionKey string, skip int,
) ([]providers.Message, bool, error) {
	return readMessagesFile(sessionBasePath(dir, sessionKey)+".jsonl", skip)
}

// SessionUsageFor returns the cumulative usage recorded for sessionKey. It
// reads the counters from metadata or, for sessions written before counters
// existed, streams the JSONL file. It never rewrites the session.
func SessionUsageFor(dir, sessionKey string) (usage.Summary, error) {
	meta, _, err := ReadSessionMeta(dir, sessionKey)
	if err != nil {
		return usage.Summary{}, err
	}

	jsonlPath := sessionBasePath(dir, sessionKey) + ".jsonl"
	if !meta.UsageTracked {
		if _, statErr := os.Stat(jsonlPath); os.IsNotExist(statErr) {
			return usage.Summary{}, nil
		}
	}
	return usageOfDisk(jsonlPath, meta), nil
}

var lineBufPool = sync.Pool{New: func() any {
	b := make([]byte, 0, 64*1024)
	return &b
}}

// EachSessionLine streams the non-empty JSONL lines of the session file at
// path, skipping the first skip of them. i is the 0-based ordinal of the line
// after the skip, the same unit as SessionMeta.Skip and Count. line is only
// valid until fn returns; fn returns false to stop. found reports whether the
// file exists: a missing file is not an error. Memory stays bounded by the
// longest line (MaxSessionJSONLLineSize), never by the session length.
func EachSessionLine(path string, skip int, fn func(i int, line []byte) bool) (bool, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("memory: open jsonl: %w", err)
	}
	defer f.Close()

	buf := lineBufPool.Get().(*[]byte)
	defer lineBufPool.Put(buf)
	scanner := bufio.NewScanner(f)
	// Tool results (read_file, web search, etc.) can be large, so the scanner
	// starts at 64 KB and grows only as needed up to the store's line cap.
	scanner.Buffer((*buf)[:0], maxLineSize)

	seen := 0
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		seen++
		if seen <= skip {
			continue
		}
		if !fn(seen-skip-1, line) {
			return true, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return true, fmt.Errorf("memory: scan jsonl: %w", err)
	}
	return true, nil
}

// EachSessionMeta visits the sessions of dir from their metadata files, one at
// a time, so a caller never holds every summary in memory. stem is the file
// base shared by the session's JSONL and metadata files. Unreadable or corrupt
// metadata is logged and skipped; a missing directory holds no sessions. fn
// returns false to stop.
func EachSessionMeta(dir string, fn func(stem string, meta SessionMeta) bool) error {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("memory: read session directory: %w", err)
	}

	for _, entry := range entries {
		stem, ok := strings.CutSuffix(entry.Name(), ".meta.json")
		if !ok || entry.IsDir() {
			continue
		}
		if info, infoErr := entry.Info(); infoErr == nil && info.Size() > MaxSessionMetaBytes {
			log.Printf("memory: skipping oversized meta %s (%d bytes)", entry.Name(), info.Size())
			continue
		}
		data, readErr := os.ReadFile(filepath.Join(dir, entry.Name()))
		if readErr != nil {
			log.Printf("memory: skipping unreadable meta %s: %v", entry.Name(), readErr)
			continue
		}
		var meta SessionMeta
		if err := json.Unmarshal(data, &meta); err != nil || meta.Key == "" {
			log.Printf("memory: skipping corrupt meta %s", entry.Name())
			continue
		}
		if !fn(stem, meta) {
			return nil
		}
	}
	return nil
}
