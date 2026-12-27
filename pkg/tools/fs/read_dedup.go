package fstools

import (
	"context"
	"fmt"
	"io/fs"
	"sync"
	"time"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

const (
	// readDedupTTL bounds how long an identical read is remembered. Loops
	// happen within a turn (seconds), while a read after context compaction
	// should usually be allowed again.
	readDedupTTL = 2 * time.Minute
	// readDedupMaxEntries bounds the per-tool cache. It is intentionally tiny:
	// this is a loop breaker, not a read cache.
	readDedupMaxEntries = 32
	// readDedupBlockHits is the repeat count that turns a stub into a hard
	// instruction to stop. The first repeat returns a stub; the second blocks.
	readDedupBlockHits = 2
)

type readDedupStatus uint8

const (
	readDedupNone readDedupStatus = iota
	readDedupStub
	readDedupBlock
)

type readDedupEntry struct {
	hits   int
	seenAt time.Time // when the read was recorded; repeats do not move it
}

// readDedupKey identifies one read of one file version. The zero value is
// invalid: a read always has a path, and without one it is not deduplicated.
type readDedupKey struct {
	session string
	mode    string
	path    string
	offset  int64
	limit   int64
	page    int64
	size    int64
	mtime   int64
}

func (k readDedupKey) valid() bool { return k.path != "" }

// readDedup remembers exact (session, mode, path, range, file version) reads
// and stops a model that repeats one unchanged read. It uses a fixed-size map
// with lazy expiry: no goroutine, no janitor, and at most readDedupMaxEntries
// short keys alive at once.
type readDedup struct {
	mu      sync.Mutex
	entries map[readDedupKey]readDedupEntry
	now     func() time.Time // overridden in tests
}

func newReadDedup() *readDedup {
	return &readDedup{
		entries: make(map[readDedupKey]readDedupEntry, readDedupMaxEntries),
		now:     time.Now,
	}
}

// lookup reports whether key repeats an unchanged read. The first repeat is a
// stub; the next is a block. A miss is not recorded until the read succeeds, so
// a transient read error can be retried. An invalid key (no file version) is
// never deduplicated.
func (d *readDedup) lookup(key readDedupKey) (readDedupStatus, int) {
	if d == nil || !key.valid() {
		return readDedupNone, 0
	}
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()

	entry, ok := d.entries[key]
	if !ok {
		return readDedupNone, 0
	}
	if now.Sub(entry.seenAt) > readDedupTTL {
		delete(d.entries, key)
		return readDedupNone, 0
	}
	// A repeat does not refresh seenAt: the TTL runs from the read itself, so a
	// model that keeps repeating a read cannot keep the entry (and its claim that
	// the earlier result is still in context) alive indefinitely.
	entry.hits++
	d.entries[key] = entry
	if entry.hits >= readDedupBlockHits {
		return readDedupBlock, entry.hits
	}
	return readDedupStub, entry.hits
}

// record stores a successful read. An existing entry is left alone so a
// concurrent duplicate cannot reset the repeat count.
func (d *readDedup) record(key readDedupKey) {
	if d == nil || !key.valid() {
		return
	}
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, exists := d.entries[key]; exists {
		return
	}
	if len(d.entries) >= readDedupMaxEntries {
		d.evictOldestLocked()
	}
	d.entries[key] = readDedupEntry{seenAt: now}
}

// forget drops every remembered read of one session. The agent calls it when
// the session's earlier tool results may have left the model's context.
func (d *readDedup) forget(sessionKey string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for key := range d.entries {
		if key.session == sessionKey {
			delete(d.entries, key)
		}
	}
}

func (d *readDedup) evictOldestLocked() {
	var oldestKey readDedupKey
	var oldest time.Time
	found := false
	for key, entry := range d.entries {
		if !found || entry.seenAt.Before(oldest) {
			oldestKey, oldest, found = key, entry.seenAt, true
		}
	}
	if found {
		delete(d.entries, oldestKey)
	}
}

// readDedupResult turns a dedup status into a tool result. The block is a
// normal result, not an error, so it does not feed the failure-loop counter.
func readDedupResult(status readDedupStatus, hits int, path string) *ToolResult {
	if status == readDedupNone {
		return nil
	}
	if status == readDedupBlock {
		return NewToolResult(fmt.Sprintf(
			"BLOCKED: this exact range of %q was already read %d times and the file has not changed. "+
				"STOP calling read_file for this range; the content from the earlier result is still current. "+
				"If that result was reduced to an artifact preview, page the artifact path shown there. "+
				"If you need a later part, use a different offset/start_line or limit.",
			path, hits,
		))
	}
	return NewToolResult(fmt.Sprintf(
		"read_file: unchanged. This exact range of %q was already read and the file has not changed "+
			"(repeat %d). Use the content from the earlier result; if that result was reduced to an "+
			"artifact preview, page the artifact path shown there. To read further, change "+
			"offset/start_line or limit.",
		path, hits,
	))
}

// readDedupKey identifies one read of one file version. Without file info (Stat
// failed) a change cannot be detected, so it returns the invalid zero key and
// the read is not deduplicated.
func newReadDedupKey(
	ctx context.Context,
	mode, path string,
	offset, limit, pageSize int64,
	info fs.FileInfo,
) readDedupKey {
	if info == nil {
		return readDedupKey{}
	}
	return readDedupKey{
		session: toolshared.ToolSessionKey(ctx),
		mode:    mode,
		path:    path,
		offset:  offset,
		limit:   limit,
		page:    pageSize,
		size:    info.Size(),
		mtime:   info.ModTime().UnixNano(),
	}
}
