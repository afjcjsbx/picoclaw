package memory

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/usage"
)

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
	return usageOf(jsonlPath, meta), nil
}
