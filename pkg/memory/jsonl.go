package memory

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/fileutil"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/providers/messageutil"
	"github.com/afjcjsbx/picoclaw/pkg/usage"
)

const (
	// numLockShards is the fixed number of mutexes used to serialize
	// per-session access. Using a sharded array instead of a map keeps
	// memory bounded regardless of how many sessions are created over
	// the lifetime of the process — important for a long-running daemon.
	numLockShards = 64

	// maxLineSize is the maximum size of a single JSON line in a .jsonl
	// file. Tool results (read_file, web search, etc.) can be large, so
	// we set a generous limit. The scanner starts at 64 KB and grows
	// only as needed up to this cap.
	maxLineSize = 10 * 1024 * 1024 // 10 MB
)

// MaxSessionJSONLLineSize is the maximum size of a single JSONL record. Web
// readers that stream session files themselves use it so their limit matches
// the store instead of keeping a second copy.
const MaxSessionJSONLLineSize = maxLineSize

// SessionMeta holds per-session metadata stored in a .meta.json file.
//
// Scope is stored as raw JSON so pkg/memory can stay decoupled from the
// higher-level session package while still preserving structured scope data.
type SessionMeta struct {
	Key        string          `json:"key"`
	Summary    string          `json:"summary"`
	ForkedFrom string          `json:"forked_from,omitempty"`
	ForkIndex  int             `json:"fork_index,omitempty"`
	ForkTitle  string          `json:"fork_title,omitempty"`
	ForkDepth  int             `json:"fork_depth,omitempty"`
	Skip       int             `json:"skip"`
	Count      int             `json:"count"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
	Scope      json.RawMessage `json:"scope,omitempty"`
	Aliases    []string        `json:"aliases,omitempty"`

	// Usage is the cumulative provider-reported usage of the session. Truncation,
	// compaction, and clearing do not reduce it. See usage.go.
	Usage *usage.Summary `json:"usage,omitempty"`
	// UsageTracked reports whether Usage is authoritative. Metadata written
	// before usage was tracked stays false until its counters are initialized
	// from the session file.
	UsageTracked bool `json:"usage_tracked,omitempty"`
	// UsageLines is the number of leading non-empty JSONL records whose usage
	// is already included in Usage. It lets startup repair account for records
	// appended after the last metadata checkpoint. Nil on metadata written
	// before the field existed; those counters are assumed to cover Count.
	UsageLines *int `json:"usage_lines,omitempty"`
}

func (m *SessionMeta) usageLinesValue() int {
	if m.UsageLines == nil {
		return 0
	}
	return *m.UsageLines
}

func (m *SessionMeta) setUsageLines(lines int) {
	if m.UsageLines != nil && *m.UsageLines == lines {
		return
	}
	value := lines
	m.UsageLines = &value
}

func cloneUsageSummary(summary *usage.Summary) *usage.Summary {
	if summary == nil {
		return nil
	}
	cloned := *summary
	if len(summary.Models) > 0 {
		cloned.Models = append([]usage.ModelTotals(nil), summary.Models...)
	}
	return &cloned
}

func cloneSessionMeta(meta SessionMeta) SessionMeta {
	cloned := meta
	cloned.Scope = cloneRawJSON(meta.Scope)
	if len(meta.Aliases) > 0 {
		cloned.Aliases = append([]string(nil), meta.Aliases...)
	}
	cloned.Usage = cloneUsageSummary(meta.Usage)
	if meta.UsageLines != nil {
		lines := *meta.UsageLines
		cloned.UsageLines = &lines
	}
	return cloned
}

// sessionIndex caches canonical session keys and their aliases. The index is
// built lazily from the metadata files and kept in sync by metadata writes so
// ResolveSessionKey does not scan the whole sessions directory on every call.
type sessionIndex struct {
	mu        sync.RWMutex
	canonical map[string]string
	loaded    bool
}

func (ix *sessionIndex) lookup(key string) (string, bool) {
	ix.mu.RLock()
	defer ix.mu.RUnlock()

	if !ix.loaded {
		return "", false
	}
	canonical, ok := ix.canonical[key]
	return canonical, ok
}

// store updates an already-built index after metadata for canonical changed.
// It removes stale aliases before inserting the new ones.
func (ix *sessionIndex) store(canonical string, aliases []string) {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	if !ix.loaded {
		return
	}
	for key, value := range ix.canonical {
		if value == canonical {
			delete(ix.canonical, key)
		}
	}
	ix.canonical[canonical] = canonical
	for _, alias := range aliases {
		if alias != "" && alias != canonical {
			ix.canonical[alias] = canonical
		}
	}
}

func (ix *sessionIndex) remove(canonical string) {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	if !ix.loaded {
		return
	}
	for key, value := range ix.canonical {
		if key == canonical || value == canonical {
			delete(ix.canonical, key)
		}
	}
}

func (ix *sessionIndex) invalidate() {
	ix.mu.Lock()
	ix.loaded = false
	ix.canonical = nil
	ix.mu.Unlock()
}

func (ix *sessionIndex) load(dir, key string) (string, bool, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	if ix.loaded {
		canonical, ok := ix.canonical[key]
		return canonical, ok, nil
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false, fmt.Errorf("memory: read sessions dir: %w", err)
	}

	metas := make([]SessionMeta, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".meta.json") {
			continue
		}

		data, readErr := os.ReadFile(filepath.Join(dir, entry.Name()))
		if readErr != nil {
			log.Printf("memory: skipping unreadable meta %s: %v", entry.Name(), readErr)
			continue
		}

		var meta SessionMeta
		if err := json.Unmarshal(data, &meta); err != nil {
			log.Printf("memory: skipping corrupt meta %s: %v", entry.Name(), err)
			continue
		}
		if meta.Key == "" {
			continue
		}
		metas = append(metas, meta)
	}

	canonical := make(map[string]string, len(metas))
	for _, meta := range metas {
		canonical[meta.Key] = meta.Key
	}
	// Aliases take precedence over direct keys so an explicit metadata
	// mapping wins over a legacy file with the same name.
	for _, meta := range metas {
		for _, alias := range meta.Aliases {
			if alias != "" && alias != meta.Key {
				canonical[alias] = meta.Key
			}
		}
	}

	ix.canonical = canonical
	ix.loaded = true

	resolved, ok := canonical[key]
	return resolved, ok, nil
}

// JSONLStore implements Store using append-only JSONL files.
//
// Each session is stored as two files:
//
//	{sanitized_key}.jsonl      — one JSON-encoded message per line, append-only
//	{sanitized_key}.meta.json  — session metadata (summary, logical truncation offset)
//
// Messages are never physically deleted from the JSONL file. Instead,
// TruncateHistory records a "skip" offset in the metadata file and
// GetHistory ignores lines before that offset. This keeps all writes
// append-only, which is both fast and crash-safe.
type JSONLStore struct {
	dir   string
	locks [numLockShards]sync.Mutex
	index sessionIndex

	// durableWrites keeps the original fsync-per-write durability. When
	// false, message appends skip fsync and metadata files are replaced
	// without fsync (still atomically, via temp + rename): files stay
	// consistent after a crash, but the most recent writes may be lost on
	// power failure. Intended for flash-constrained devices where the
	// per-message fsync cost and flash wear are not acceptable.
	durableWrites bool

	// Metadata changes caused by appending messages (count, timestamps,
	// usage) are derived from the JSONL file and are normally recovered by
	// repairSessionMetadata on startup. They are coalesced in memory and
	// checkpointed to .meta.json periodically instead of being rewritten on
	// every message. Structural changes (summary, skip, scope, aliases,
	// history rewrites) still call writeMeta immediately. A pending entry is
	// flushed after metaCheckpointEvery appends or, via a one-shot timer armed
	// by its first append, after metaCheckpointInterval, so an idle session
	// does not stay stale for readers of the metadata file.
	metaCheckpointEvery    int
	metaCheckpointInterval time.Duration

	pendingMu sync.Mutex
	pending   map[string]*pendingMetaEntry
}

type pendingMetaEntry struct {
	meta    SessionMeta
	timer   *time.Timer
	appends int
}

const (
	defaultMetaCheckpointEvery    = 32
	defaultMetaCheckpointInterval = 30 * time.Second
)

// StoreOption configures a JSONLStore created by NewJSONLStore.
type StoreOption func(*JSONLStore)

// WithDurableWrites controls whether writes are fsynced before they are
// acknowledged. It defaults to true; see JSONLStore.durableWrites for the
// trade-off when it is disabled.
func WithDurableWrites(durable bool) StoreOption {
	return func(s *JSONLStore) {
		s.durableWrites = durable
	}
}

// NewJSONLStore creates a new JSONL-backed store rooted at dir.
func NewJSONLStore(dir string, opts ...StoreOption) (*JSONLStore, error) {
	err := os.MkdirAll(dir, 0o755)
	if err != nil {
		return nil, fmt.Errorf("memory: create directory: %w", err)
	}
	s := &JSONLStore{
		dir:                    dir,
		durableWrites:          true,
		metaCheckpointEvery:    defaultMetaCheckpointEvery,
		metaCheckpointInterval: defaultMetaCheckpointInterval,
		pending:                make(map[string]*pendingMetaEntry),
	}
	for _, opt := range opts {
		opt(s)
	}
	if err := s.repairSessionMetadata(); err != nil {
		return nil, err
	}
	return s, nil
}

// repairSessionMetadata reconciles .meta.json files with the JSONL files they
// describe. addMsg appends to the JSONL and updates metadata afterwards; a
// crash between those writes leaves Count behind the real line count. Repairing
// at startup keeps that drift from surviving the restart.
func (s *JSONLStore) repairSessionMetadata() error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("memory: read session directory: %w", err)
	}
	var files []sessionFile
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".meta.json") {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join(s.dir, entry.Name()))
		if readErr != nil {
			log.Printf("memory: skipping unreadable meta %s during repair: %v", entry.Name(), readErr)
			continue
		}
		var meta SessionMeta
		if err := json.Unmarshal(data, &meta); err != nil {
			log.Printf("memory: skipping corrupt meta %s during repair: %v", entry.Name(), err)
			continue
		}
		if meta.Key == "" {
			continue
		}
		repaired, err := s.repairSessionMeta(meta.Key, meta)
		if err != nil {
			log.Printf("memory: repairing session %q failed: %v", meta.Key, err)
		}
		files = append(files, sessionFile{key: meta.Key, meta: repaired, jsonlPath: s.jsonlPath(meta.Key)})
	}
	s.backfillUsage(files)
	return nil
}

// repairSessionMeta rewrites metadata when its Count or Skip no longer match
// the JSONL file. Callers must hold the session lock (or own the store before
// it is shared). It returns the repaired metadata.
func (s *JSONLStore) repairSessionMeta(key string, meta SessionMeta) (SessionMeta, error) {
	rawCount, _, err := scanRetainedMessageLines(s.jsonlPath(key))
	if err != nil {
		return meta, err
	}

	changed := false
	previousCount := meta.Count

	if meta.UsageTracked {
		if meta.UsageLines == nil {
			// Metadata written before UsageLines existed: Usage covered the
			// records counted by Count. Any later appended records are added
			// below.
			start := previousCount
			if start < 0 {
				start = 0
			}
			if start > rawCount {
				start = rawCount
			}
			meta.setUsageLines(start)
			changed = true
		}
		usageStart := meta.usageLinesValue()
		if usageStart < 0 {
			usageStart = 0
			meta.setUsageLines(0)
			changed = true
		}
		switch {
		case rawCount > usageStart:
			delta, _, sumErr := sumUsageFileFrom(s.jsonlPath(key), usageStart)
			if sumErr != nil {
				return meta, sumErr
			}
			merged := usage.Summary{}
			if meta.Usage != nil {
				merged = *cloneUsageSummary(meta.Usage)
			}
			merged.Merge(delta)
			meta.Usage = nonEmptyUsage(merged)
			meta.setUsageLines(rawCount)
			changed = true
		case usageStart > rawCount:
			meta.setUsageLines(rawCount)
			changed = true
		}
	}

	if meta.Key == "" {
		meta.Key = key
		changed = true
	}
	if meta.Count != rawCount {
		meta.Count = rawCount
		changed = true
	}
	if meta.Skip > meta.Count {
		meta.Skip = meta.Count
		changed = true
	}
	if meta.Skip < 0 {
		meta.Skip = 0
		changed = true
	}
	if rawCount > 0 {
		if info, statErr := os.Stat(s.jsonlPath(key)); statErr == nil {
			if meta.CreatedAt.IsZero() {
				meta.CreatedAt = info.ModTime()
				changed = true
			}
			if meta.UpdatedAt.IsZero() || (previousCount != rawCount && info.ModTime().After(meta.UpdatedAt)) {
				meta.UpdatedAt = info.ModTime()
				changed = true
			}
		}
	}
	if !changed {
		return meta, nil
	}
	if err := s.writeMeta(key, meta); err != nil {
		return meta, err
	}
	return meta, nil
}

// sessionLock returns a mutex for the given session key.
// Keys are mapped to a fixed pool of shards via FNV hash, so
// memory usage is O(1) regardless of total session count.
func (s *JSONLStore) sessionLock(key string) *sync.Mutex {
	h := fnv.New32a()
	h.Write([]byte(key))
	return &s.locks[h.Sum32()%numLockShards]
}

func (s *JSONLStore) jsonlPath(key string) string {
	return sessionBasePath(s.dir, key) + ".jsonl"
}

func (s *JSONLStore) metaPath(key string) string {
	return sessionBasePath(s.dir, key) + ".meta.json"
}

// sanitizeKey converts a session key to a safe filename component.
// Mirrors pkg/session.sanitizeFilename so that migration paths match.
// Replaces ':' with '_' (session key separator) and '/' and '\' with '_'
// so composite IDs (e.g. Telegram forum "chatID/threadID", Slack "channel/thread_ts")
// do not create subdirectories or break on Windows.
func sanitizeKey(key string) string {
	s := strings.ReplaceAll(key, ":", "_")
	s = strings.ReplaceAll(s, "/", "_")
	s = strings.ReplaceAll(s, "\\", "_")
	return s
}

// readMeta loads the metadata for a session, preferring the coalesced
// in-memory checkpoint over the on-disk file. Returns a zero-value
// SessionMeta if neither exists. Callers hold the session lock.
func (s *JSONLStore) readMeta(key string) (SessionMeta, error) {
	if meta, ok := s.pendingMeta(key); ok {
		return meta, nil
	}
	return s.readMetaFile(key)
}

func (s *JSONLStore) readMetaFile(key string) (SessionMeta, error) {
	data, err := os.ReadFile(s.metaPath(key))
	if os.IsNotExist(err) {
		return SessionMeta{Key: key}, nil
	}
	if err != nil {
		return SessionMeta{}, fmt.Errorf("memory: read meta: %w", err)
	}
	var meta SessionMeta
	err = json.Unmarshal(data, &meta)
	if err != nil {
		return SessionMeta{}, fmt.Errorf("memory: decode meta: %w", err)
	}
	if meta.Key == "" {
		meta.Key = key
	}
	return meta, nil
}

// writeMeta atomically writes the metadata file using the project's
// standard WriteFileAtomic (temp + fsync + rename). When durable writes are
// disabled the file is still replaced atomically, but without fsync.
// Any pending coalesced update is included and cleared on success.
func (s *JSONLStore) writeMeta(key string, meta SessionMeta) error {
	if err := s.writeMetaFile(key, meta); err != nil {
		return err
	}
	s.clearPendingMeta(key)
	return nil
}

func (s *JSONLStore) writeMetaFile(key string, meta SessionMeta) error {
	if strings.TrimSpace(meta.Key) == "" {
		meta.Key = key
	}
	data, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("memory: encode meta: %w", err)
	}
	if !s.durableWrites {
		return fileutil.WriteFileAtomicNoSync(s.metaPath(key), data, 0o644)
	}
	return fileutil.WriteFileAtomic(s.metaPath(key), data, 0o644)
}

func (s *JSONLStore) pendingMeta(key string) (SessionMeta, bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	entry, ok := s.pending[key]
	if !ok {
		return SessionMeta{}, false
	}
	return cloneSessionMeta(entry.meta), true
}

// storePendingMeta records meta as the coalesced state of key and returns how
// many appends it now covers. The first append arms the time-based checkpoint.
func (s *JSONLStore) storePendingMeta(key string, meta SessionMeta) int {
	cloned := cloneSessionMeta(meta)
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	entry, ok := s.pending[key]
	if !ok {
		entry = &pendingMetaEntry{}
		s.pending[key] = entry
		s.armPendingTimerLocked(key, entry)
	}
	entry.meta = cloned
	entry.appends++
	return entry.appends
}

// armPendingTimerLocked schedules the time-based checkpoint of entry. Callers
// hold pendingMu. The timer is one-shot, so an idle store runs no goroutine.
func (s *JSONLStore) armPendingTimerLocked(key string, entry *pendingMetaEntry) {
	entry.timer = time.AfterFunc(s.metaCheckpointInterval, func() {
		s.checkpointOnTimer(key, entry)
	})
}

// checkpointOnTimer flushes key when its checkpoint interval elapsed without a
// count-based flush. On failure it retries after another interval.
func (s *JSONLStore) checkpointOnTimer(key string, entry *pendingMetaEntry) {
	err := s.flushPendingMeta(key)
	if err == nil {
		return
	}
	log.Printf("memory: checkpoint metadata of %q: %v", key, err)
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.pending[key] == entry {
		s.armPendingTimerLocked(key, entry)
	}
}

func (s *JSONLStore) clearPendingMeta(key string) {
	s.pendingMu.Lock()
	if entry, ok := s.pending[key]; ok {
		entry.timer.Stop()
		delete(s.pending, key)
	}
	s.pendingMu.Unlock()
}

func (s *JSONLStore) pendingKeys() []string {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	keys := make([]string, 0, len(s.pending))
	for key := range s.pending {
		keys = append(keys, key)
	}
	return keys
}

// flushPendingMetaLocked writes the coalesced metadata for key. Callers hold
// the session lock. On failure the pending entry is retained for a later
// retry.
func (s *JSONLStore) flushPendingMetaLocked(key string) error {
	meta, ok := s.pendingMeta(key)
	if !ok {
		return nil
	}
	if err := s.writeMetaFile(key, meta); err != nil {
		return err
	}
	s.clearPendingMeta(key)
	return nil
}

func (s *JSONLStore) flushPendingMeta(key string) error {
	l := s.sessionLock(key)
	l.Lock()
	defer l.Unlock()
	return s.flushPendingMetaLocked(key)
}

func (s *JSONLStore) writeSessionFileAtomic(path string, data []byte) error {
	if s.durableWrites {
		return fileutil.WriteFileAtomic(path, data, 0o644)
	}
	return fileutil.WriteFileAtomicNoSync(path, data, 0o644)
}

func cloneRawJSON(data json.RawMessage) json.RawMessage {
	if len(data) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), data...)
}

func normalizeAliases(canonicalKey string, aliases []string) []string {
	if len(aliases) == 0 {
		return nil
	}
	normalized := make([]string, 0, len(aliases))
	seen := make(map[string]struct{}, len(aliases))
	canonicalKey = strings.TrimSpace(canonicalKey)
	for _, alias := range aliases {
		alias = strings.TrimSpace(alias)
		if alias == "" || alias == canonicalKey {
			continue
		}
		if _, ok := seen[alias]; ok {
			continue
		}
		seen[alias] = struct{}{}
		normalized = append(normalized, alias)
	}
	if len(normalized) == 0 {
		return nil
	}
	return normalized
}

func (s *JSONLStore) sessionExists(key string) bool {
	if key == "" {
		return false
	}
	if _, err := os.Stat(s.jsonlPath(key)); err == nil {
		return true
	}
	if _, err := os.Stat(s.metaPath(key)); err == nil {
		return true
	}
	return false
}

// DeleteSession removes a session's JSONL data and metadata files. Missing
// files are ignored, so deleting an unknown session is a no-op. Used by
// automatic session pruning.
func (s *JSONLStore) DeleteSession(_ context.Context, sessionKey string) error {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return nil
	}
	l := s.sessionLock(sessionKey)
	l.Lock()
	defer l.Unlock()

	var firstErr error
	for _, path := range []string{s.jsonlPath(sessionKey), s.metaPath(sessionKey)} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = fmt.Errorf("memory: delete session file %s: %w", path, err)
		}
	}
	if firstErr == nil {
		s.clearPendingMeta(sessionKey)
		s.index.remove(sessionKey)
	}
	return firstErr
}

// LastActivity returns when the session was last written: the newest of the
// metadata update time and the modification time of its files. It returns the
// zero time when the session is unknown. Used by automatic session pruning,
// where the JSONL store (not the seahorse index) is the source of truth.
func (s *JSONLStore) LastActivity(sessionKey string) time.Time {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return time.Time{}
	}
	l := s.sessionLock(sessionKey)
	l.Lock()
	defer l.Unlock()

	var last time.Time
	if meta, err := s.readMeta(sessionKey); err == nil {
		last = meta.UpdatedAt
	}
	for _, path := range []string{s.jsonlPath(sessionKey), s.metaPath(sessionKey)} {
		if info, err := os.Stat(path); err == nil && info.ModTime().After(last) {
			last = info.ModTime()
		}
	}
	return last
}

// GetSessionMeta returns the current metadata snapshot for sessionKey.
func (s *JSONLStore) GetSessionMeta(_ context.Context, sessionKey string) (SessionMeta, error) {
	l := s.sessionLock(sessionKey)
	l.Lock()
	defer l.Unlock()

	if meta, ok := s.pendingMeta(sessionKey); ok {
		return meta, nil
	}
	meta, err := s.readMetaFile(sessionKey)
	if err != nil {
		return SessionMeta{}, err
	}
	if meta, err = s.repairSessionMeta(sessionKey, meta); err != nil {
		return SessionMeta{}, err
	}
	meta.Scope = cloneRawJSON(meta.Scope)
	if len(meta.Aliases) > 0 {
		meta.Aliases = append([]string(nil), meta.Aliases...)
	}
	return meta, nil
}

// UpsertSessionMeta stores structured session metadata while preserving
// summary/count/skip timestamps maintained by the core JSONL store.
func (s *JSONLStore) UpsertSessionMeta(
	_ context.Context,
	sessionKey string,
	scope json.RawMessage,
	aliases []string,
) error {
	l := s.sessionLock(sessionKey)
	l.Lock()
	defer l.Unlock()

	meta, err := s.readMeta(sessionKey)
	if err != nil {
		return err
	}
	normalizedAliases := normalizeAliases(sessionKey, aliases)
	if bytes.Equal(meta.Scope, scope) && slices.Equal(meta.Aliases, normalizedAliases) {
		return nil
	}
	meta.Scope = cloneRawJSON(scope)
	meta.Aliases = normalizedAliases
	now := time.Now()
	if meta.CreatedAt.IsZero() {
		meta.CreatedAt = now
	}
	meta.UpdatedAt = now

	if err := s.writeMeta(sessionKey, meta); err != nil {
		return err
	}
	s.index.store(sessionKey, meta.Aliases)
	return nil
}

// PromoteAliasHistory atomically promotes the first non-empty alias session
// into the canonical session when the canonical session is still empty.
//
// Main-session aliases (e.g. "agent:main:main" or its opaque form) are
// skipped during promotion.  The main session is a shared global fallback
// and promoting its history into individual sessions would attach stale
// messages to every new Web UI session (issue #2972).
func (s *JSONLStore) PromoteAliasHistory(
	_ context.Context,
	sessionKey string,
	scope json.RawMessage,
	aliases []string,
) (bool, error) {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return false, nil
	}

	aliases = normalizeAliases(sessionKey, aliases)

	// Fast path for the common case: the canonical session already has
	// visible content, so promotion cannot do anything. This avoids reading
	// the canonical JSONL and repeating the check for every alias.
	hasContent, err := s.canonicalHasVisibleContent(sessionKey)
	if err != nil {
		return false, err
	}
	if hasContent {
		return false, nil
	}

	for _, alias := range aliases {
		if isMainSessionAlias(alias) {
			continue
		}
		unlock := s.lockSessionPair(sessionKey, alias)
		promoted, err := s.promoteAliasHistoryLocked(sessionKey, alias, scope, aliases)
		unlock()
		if promoted {
			// The canonical metadata and its aliases changed.
			s.index.invalidate()
		}
		if err != nil || promoted {
			return promoted, err
		}
	}

	return false, nil
}

// isMainSessionAlias reports whether alias is the legacy or opaque main-session
// key.  The main session ("agent:<agent>:main") is a shared fallback and should
// not have its history promoted into individual per-channel sessions.
func isMainSessionAlias(alias string) bool {
	if alias == "" {
		return false
	}
	// Legacy form: "agent:main:main" (exactly 3 colon-separated parts)
	// Must not match "agent:sales:direct:main" etc.
	if strings.HasPrefix(alias, "agent:") && strings.HasSuffix(alias, ":main") {
		parts := strings.SplitN(alias, ":", 4)
		if len(parts) == 3 {
			return true
		}
	}
	// Opaque form: "sk_v1_" + SHA256("agent:main:main")
	if strings.HasPrefix(alias, "sk_v1_") {
		for _, agentID := range []string{"main", "Main", "MAIN"} {
			legacy := "agent:" + agentID + ":main"
			hash := sha256.Sum256([]byte(legacy))
			if "sk_v1_"+hex.EncodeToString(hash[:]) == alias {
				return true
			}
		}
	}
	return false
}

// ResolveSessionKey returns the canonical session key for a candidate key.
// It short-circuits direct canonical keys when possible, then scans metadata
// once to resolve aliases or canonical metadata keys.
func (s *JSONLStore) ResolveSessionKey(_ context.Context, sessionKey string) (string, bool, error) {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return "", false, nil
	}

	if canonical, ok := s.index.lookup(sessionKey); ok {
		return canonical, true, nil
	}

	canonical, found, err := s.index.load(s.dir, sessionKey)
	if err != nil {
		return "", false, err
	}
	if found {
		return canonical, true, nil
	}

	// Preserve direct sessions that predate metadata files. This also covers
	// keys created while the index was being built.
	if s.sessionExists(sessionKey) {
		s.index.store(sessionKey, nil)
		return sessionKey, true, nil
	}

	return "", false, nil
}

func (s *JSONLStore) lockSessionPair(keyA, keyB string) func() {
	lockA := s.sessionLock(keyA)
	lockB := s.sessionLock(keyB)
	if lockA == lockB {
		lockA.Lock()
		return func() { lockA.Unlock() }
	}
	if keyA <= keyB {
		lockA.Lock()
		lockB.Lock()
		return func() {
			lockB.Unlock()
			lockA.Unlock()
		}
	}
	lockB.Lock()
	lockA.Lock()
	return func() {
		lockA.Unlock()
		lockB.Unlock()
	}
}

func (s *JSONLStore) promoteAliasHistoryLocked(
	sessionKey string,
	alias string,
	scope json.RawMessage,
	aliases []string,
) (bool, error) {
	canonicalMeta, err := s.readMeta(sessionKey)
	if err != nil {
		return false, err
	}
	canonicalHasContent, err := s.canonicalMetaHasVisibleContent(sessionKey, canonicalMeta)
	if err != nil {
		return false, err
	}
	if canonicalHasContent {
		return false, nil
	}

	aliasMeta, err := s.readMeta(alias)
	if err != nil {
		return false, err
	}
	aliasHistory, err := readMessages(s.jsonlPath(alias), aliasMeta.Skip)
	if err != nil {
		return false, err
	}
	aliasSummary := strings.TrimSpace(aliasMeta.Summary)
	if len(aliasHistory) == 0 && aliasSummary == "" {
		return false, nil
	}

	previousJSONL, hadPreviousJSONL, err := s.readRawJSONL(sessionKey)
	if err != nil {
		return false, err
	}

	now := time.Now()
	if canonicalMeta.CreatedAt.IsZero() {
		canonicalMeta.CreatedAt = now
	}
	canonicalMeta.Scope = cloneRawJSON(scope)
	canonicalMeta.Aliases = normalizeAliases(sessionKey, aliases)
	canonicalMeta.ForkedFrom = aliasMeta.ForkedFrom
	canonicalMeta.ForkIndex = aliasMeta.ForkIndex
	canonicalMeta.ForkTitle = aliasMeta.ForkTitle
	canonicalMeta.ForkDepth = aliasMeta.ForkDepth
	canonicalMeta.Skip = 0
	canonicalMeta.Count = len(aliasHistory)
	canonicalMeta.UpdatedAt = now
	if aliasSummary != "" {
		canonicalMeta.Summary = aliasSummary
	}
	// The copied messages keep their usage fields, so the spend moves with the
	// counters instead of being summed again from the copy. The alias stops
	// reporting it once the canonical session holds it.
	moved := usageOf(s.jsonlPath(alias), aliasMeta)
	canonicalMeta.Usage = nonEmptyUsage(mergeUsage(usageOf(s.jsonlPath(sessionKey), canonicalMeta), moved))
	canonicalMeta.UsageTracked = true
	canonicalMeta.setUsageLines(len(aliasHistory))

	if err := s.rewriteJSONL(sessionKey, aliasHistory); err != nil {
		return false, err
	}
	if err := s.writeMeta(sessionKey, canonicalMeta); err != nil {
		if rollbackErr := s.restoreRawJSONL(sessionKey, previousJSONL, hadPreviousJSONL); rollbackErr != nil {
			return false, fmt.Errorf("memory: write promoted meta: %w (rollback jsonl: %v)", err, rollbackErr)
		}
		return false, err
	}

	aliasMeta.Usage = nil
	aliasMeta.UsageTracked = true
	// The alias records were counted into the canonical session; mark them as
	// accounted in the alias metadata so startup repair does not add them again.
	aliasMeta.setUsageLines(aliasMeta.Count)
	if err := s.writeMeta(alias, aliasMeta); err != nil {
		return true, fmt.Errorf("memory: clear promoted alias usage: %w", err)
	}
	return true, nil
}

func (s *JSONLStore) canonicalHasVisibleContent(sessionKey string) (bool, error) {
	meta, err := s.readMeta(sessionKey)
	if err != nil {
		return false, err
	}
	return s.canonicalMetaHasVisibleContent(sessionKey, meta)
}

// canonicalMetaHasVisibleContent reports whether the canonical session has any
// visible content without reading the whole JSONL. Count/Skip cover sessions
// with current metadata; the file-size check keeps legacy metadata (where
// Count may be missing) safe.
func (s *JSONLStore) canonicalMetaHasVisibleContent(
	sessionKey string,
	meta SessionMeta,
) (bool, error) {
	if meta.Count > meta.Skip || strings.TrimSpace(meta.Summary) != "" {
		return true, nil
	}

	info, err := os.Stat(s.jsonlPath(sessionKey))
	if err == nil {
		return info.Size() > 0, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, fmt.Errorf("memory: stat canonical jsonl: %w", err)
}

func (s *JSONLStore) readRawJSONL(sessionKey string) ([]byte, bool, error) {
	data, err := os.ReadFile(s.jsonlPath(sessionKey))
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("memory: read jsonl: %w", err)
	}
	return data, true, nil
}

func (s *JSONLStore) restoreRawJSONL(sessionKey string, data []byte, existed bool) error {
	path := s.jsonlPath(sessionKey)
	if !existed {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("memory: remove jsonl rollback: %w", err)
		}
		return nil
	}
	if err := s.writeSessionFileAtomic(path, data); err != nil {
		return fmt.Errorf("memory: restore jsonl rollback: %w", err)
	}
	return nil
}

// readMessages reads valid JSON lines from a .jsonl file, skipping
// the first `skip` lines without unmarshaling them. This avoids the
// cost of json.Unmarshal on logically truncated messages.
// Malformed trailing lines (e.g. from a crash) are silently skipped.
func readMessages(path string, skip int) ([]providers.Message, error) {
	msgs, _, err := readMessagesFile(path, skip)
	return msgs, err
}

// readMessagesFile is readMessages plus whether the file exists, so callers
// can distinguish a cleared session (empty file) from a missing one.
func readMessagesFile(path string, skip int) ([]providers.Message, bool, error) {
	msgs := []providers.Message{}
	found, err := EachSessionLine(path, skip, func(i int, line []byte) bool {
		var msg providers.Message
		if err := json.Unmarshal(line, &msg); err != nil {
			// Corrupt line — likely a partial write from a crash.
			// Log so operators know data was skipped, but don't
			// fail the entire read; this is the standard JSONL
			// recovery pattern.
			log.Printf("memory: skipping corrupt line %d in %s: %v",
				skip+i+1, filepath.Base(path), err)
			return true
		}
		if !messageutil.IsTransientAssistantThoughtMessage(msg) {
			msgs = append(msgs, msg)
		}
		return true
	})
	if err != nil {
		return nil, found, err
	}
	return msgs, found, nil
}

// scanRetainedMessageLines returns the total number of non-empty raw JSONL
// lines plus the raw line numbers that survive readMessages filtering.
// TruncateHistory uses this to compute keepLast against retained messages
// while preserving the raw-line skip offset stored in metadata.
func scanRetainedMessageLines(path string) (int, []int, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return 0, []int{}, nil
	}
	if err != nil {
		return 0, nil, fmt.Errorf("memory: open jsonl: %w", err)
	}
	defer f.Close()

	rawCount := 0
	retained := make([]int, 0)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		rawCount++

		var msg providers.Message
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		if messageutil.IsTransientAssistantThoughtMessage(msg) {
			continue
		}
		retained = append(retained, rawCount)
	}
	if err := scanner.Err(); err != nil {
		return 0, nil, err
	}
	return rawCount, retained, nil
}

func (s *JSONLStore) AddMessage(
	_ context.Context, sessionKey, role, content string,
) error {
	return s.addMsg(sessionKey, providers.Message{
		Role:    role,
		Content: content,
	})
}

func (s *JSONLStore) AddFullMessage(
	_ context.Context, sessionKey string, msg providers.Message,
) error {
	return s.addMsg(sessionKey, msg)
}

// addMsg is the shared implementation for AddMessage and AddFullMessage.
func (s *JSONLStore) addMsg(sessionKey string, msg providers.Message) error {
	if messageutil.IsTransientAssistantThoughtMessage(msg) {
		return nil
	}

	l := s.sessionLock(sessionKey)
	l.Lock()
	defer l.Unlock()

	now := time.Now()

	if msg.CreatedAt == nil {
		msg.CreatedAt = &now
	}

	// Append the message as a single JSON line.
	line, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("memory: marshal message: %w", err)
	}
	line = append(line, '\n')

	f, err := os.OpenFile(
		s.jsonlPath(sessionKey),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND,
		0o644,
	)
	if err != nil {
		return fmt.Errorf("memory: open jsonl for append: %w", err)
	}
	_, writeErr := f.Write(line)
	if writeErr != nil {
		f.Close()
		return fmt.Errorf("memory: append message: %w", writeErr)
	}
	// Flush to physical storage before closing. This matches the
	// durability guarantee of writeMeta and rewriteJSONL (which use
	// WriteFileAtomic with fsync). Without Sync, a power loss could
	// leave the append in the kernel page cache only — lost on reboot.
	// The store drops the Sync when durable writes are disabled.
	if s.durableWrites {
		if syncErr := f.Sync(); syncErr != nil {
			f.Close()
			return fmt.Errorf("memory: sync jsonl: %w", syncErr)
		}
	}
	if closeErr := f.Close(); closeErr != nil {
		return fmt.Errorf("memory: close jsonl: %w", closeErr)
	}

	// Update metadata in memory. Count, UpdatedAt, and Usage are derived from
	// the JSONL file, so they are checkpointed to .meta.json in batches instead
	// of paying a temp-file rewrite plus two fsyncs on every single message.
	// Startup repair reconstructs any fields lost in a crash from the JSONL.
	meta, err := s.readMeta(sessionKey)
	if err != nil {
		return err
	}
	if meta.CreatedAt.IsZero() {
		meta.CreatedAt = now
	}
	meta.Count++
	meta.UpdatedAt = now
	s.recordUsage(sessionKey, &meta, msg)
	if meta.UsageTracked {
		meta.setUsageLines(meta.Count)
	}

	// Create the metadata file immediately for a brand-new session so it is
	// visible to ListSessions/EachSessionMeta without waiting for a checkpoint.
	if _, statErr := os.Stat(s.metaPath(sessionKey)); os.IsNotExist(statErr) {
		return s.writeMeta(sessionKey, meta)
	}

	if s.storePendingMeta(sessionKey, meta) < s.metaCheckpointEvery {
		return nil
	}
	if flushErr := s.flushPendingMetaLocked(sessionKey); flushErr != nil {
		// The message append already succeeded and the pending metadata will be
		// retried by a later checkpoint or Close. Do not report a false append
		// failure that could make callers retry and duplicate the message.
		log.Printf("memory: checkpoint metadata of %q: %v", sessionKey, flushErr)
	}
	return nil
}

func (s *JSONLStore) GetHistory(
	_ context.Context, sessionKey string,
) ([]providers.Message, error) {
	l := s.sessionLock(sessionKey)
	l.Lock()
	defer l.Unlock()

	meta, err := s.readMeta(sessionKey)
	if err != nil {
		return nil, err
	}

	// Pass meta.Skip so readMessages skips those lines without
	// unmarshaling them — avoids wasted CPU on truncated messages.
	msgs, err := readMessages(s.jsonlPath(sessionKey), meta.Skip)
	if err != nil {
		return nil, err
	}

	return msgs, nil
}

func (s *JSONLStore) GetSummary(
	_ context.Context, sessionKey string,
) (string, error) {
	l := s.sessionLock(sessionKey)
	l.Lock()
	defer l.Unlock()

	meta, err := s.readMeta(sessionKey)
	if err != nil {
		return "", err
	}
	return meta.Summary, nil
}

func (s *JSONLStore) SetSummary(
	_ context.Context, sessionKey, summary string,
) error {
	l := s.sessionLock(sessionKey)
	l.Lock()
	defer l.Unlock()

	meta, err := s.readMeta(sessionKey)
	if err != nil {
		return err
	}
	now := time.Now()
	if meta.CreatedAt.IsZero() {
		meta.CreatedAt = now
	}
	meta.Summary = summary
	meta.UpdatedAt = now

	return s.writeMeta(sessionKey, meta)
}

func (s *JSONLStore) TruncateHistory(
	_ context.Context, sessionKey string, keepLast int,
) error {
	l := s.sessionLock(sessionKey)
	l.Lock()
	defer l.Unlock()

	meta, err := s.readMeta(sessionKey)
	if err != nil {
		return err
	}

	rawCount, retainedRawLines, scanErr := scanRetainedMessageLines(s.jsonlPath(sessionKey))
	if scanErr != nil {
		return scanErr
	}
	meta.Count = rawCount
	if meta.UsageTracked {
		meta.setUsageLines(rawCount)
	}
	if meta.Skip > meta.Count {
		meta.Skip = meta.Count
	}

	activeStart := sort.Search(len(retainedRawLines), func(i int) bool {
		return retainedRawLines[i] > meta.Skip
	})
	activeRetainedCount := len(retainedRawLines) - activeStart

	switch {
	case keepLast <= 0 || activeRetainedCount == 0:
		meta.Skip = meta.Count
	case keepLast < activeRetainedCount:
		activeRawLines := retainedRawLines[activeStart:]
		meta.Skip = activeRawLines[activeRetainedCount-keepLast-1]
	}
	meta.UpdatedAt = time.Now()

	return s.writeMeta(sessionKey, meta)
}

func (s *JSONLStore) SetHistory(
	_ context.Context,
	sessionKey string,
	history []providers.Message,
) error {
	history = messageutil.FilterInvalidHistoryMessages(history)

	l := s.sessionLock(sessionKey)
	l.Lock()
	defer l.Unlock()

	meta, err := s.readMeta(sessionKey)
	if err != nil {
		return err
	}
	now := time.Now()
	if meta.CreatedAt.IsZero() {
		meta.CreatedAt = now
	}
	// The counters are left alone: they already cover every message appended
	// before this call. Initializing them first keeps the spend of the messages
	// this call drops.
	s.ensureUsageTracked(sessionKey, &meta)
	oldCount := meta.Count
	if meta.UsageLines != nil {
		oldCount = meta.usageLinesValue()
	}
	meta.Count = oldCount
	meta.Skip = 0
	meta.UpdatedAt = now
	if meta.UsageTracked {
		meta.setUsageLines(oldCount)
	}

	for i := range history {
		if history[i].CreatedAt == nil {
			history[i].CreatedAt = &now
		}
	}

	// Phase 1: make Skip=0 durable while the old file is still intact. If we
	// crash before the rewrite, GetHistory returns "too many" messages rather
	// than losing data, and metadata still matches the file on disk.
	err = s.writeMeta(sessionKey, meta)
	if err != nil {
		return err
	}

	// Phase 2: replace the JSONL, then record the new line count. If we crash
	// between the rewrite and this write, startup repair reconciles Count from
	// the new file and Usage already covers every surviving/dropped record.
	if err := s.rewriteJSONL(sessionKey, history); err != nil {
		return err
	}
	meta.Count = len(history)
	meta.UpdatedAt = now
	if meta.UsageTracked {
		meta.setUsageLines(len(history))
	}
	return s.writeMeta(sessionKey, meta)
}

// Compact physically rewrites the JSONL file, dropping all logically
// skipped lines. This reclaims disk space that accumulates after
// repeated TruncateHistory calls.
//
// It is safe to call at any time; if there is nothing to compact
// (skip == 0) the method returns immediately.
func (s *JSONLStore) Compact(
	_ context.Context, sessionKey string,
) error {
	l := s.sessionLock(sessionKey)
	l.Lock()
	defer l.Unlock()

	meta, err := s.readMeta(sessionKey)
	if err != nil {
		return err
	}
	if meta.Skip == 0 {
		return nil
	}

	// Read only the active messages, skipping truncated lines
	// without unmarshaling them.
	active, err := readMessages(s.jsonlPath(sessionKey), meta.Skip)
	if err != nil {
		return err
	}

	// Phase 1: make Skip=0 durable while the old (uncompacted) file is still
	// intact. If we crash before the rewrite, GetHistory returns previously
	// truncated messages rather than losing data, and metadata still matches
	// the file on disk.
	s.ensureUsageTracked(sessionKey, &meta)
	oldCount := meta.Count
	if meta.UsageLines != nil {
		oldCount = meta.usageLinesValue()
	}
	meta.Count = oldCount
	meta.Skip = 0
	meta.UpdatedAt = time.Now()
	if meta.UsageTracked {
		meta.setUsageLines(oldCount)
	}

	err = s.writeMeta(sessionKey, meta)
	if err != nil {
		return err
	}

	// Phase 2: replace the JSONL with only retained messages, then record the
	// new line count. Usage keeps the cumulative spend of dropped records.
	if err := s.rewriteJSONL(sessionKey, active); err != nil {
		return err
	}
	meta.Count = len(active)
	meta.UpdatedAt = time.Now()
	if meta.UsageTracked {
		meta.setUsageLines(len(active))
	}
	return s.writeMeta(sessionKey, meta)
}

// rewriteJSONL atomically replaces the JSONL file with the given messages.
// Durable stores use WriteFileAtomic (temp + fsync + rename); non-durable
// stores use the same atomic replacement without fsync, matching the
// durable_writes contract for message appends and metadata.
func (s *JSONLStore) rewriteJSONL(
	sessionKey string, msgs []providers.Message,
) error {
	msgs = messageutil.FilterInvalidHistoryMessages(msgs)

	var buf bytes.Buffer
	for i, msg := range msgs {
		line, err := json.Marshal(msg)
		if err != nil {
			return fmt.Errorf("memory: marshal message %d: %w", i, err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	return s.writeSessionFileAtomic(s.jsonlPath(sessionKey), buf.Bytes())
}

// ListSessions returns all known session keys by reading .meta.json files.
func (s *JSONLStore) ListSessions() []string {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	var keys []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".meta.json") {
			continue
		}
		// Read the meta file to get the original key
		data, err := os.ReadFile(filepath.Join(s.dir, entry.Name()))
		if err != nil {
			continue
		}
		var meta SessionMeta
		if err := json.Unmarshal(data, &meta); err != nil {
			continue
		}
		if meta.Key != "" {
			keys = append(keys, meta.Key)
		}
	}
	return keys
}

func (s *JSONLStore) Close() error {
	var firstErr error
	for _, key := range s.pendingKeys() {
		if err := s.flushPendingMeta(key); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
