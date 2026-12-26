package fstools

import (
	"context"
	"io/fs"
	"path/filepath"
	"sync"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// fileIdentity is the on-disk version a full read observed. A write_file
// overwrite is allowed only while the file still matches this token, so a
// read followed by an external change cannot silently discard the new bytes.
type fileIdentity struct {
	size  int64
	mtime int64
}

// fileLedger tracks, per session, the files the model has fully read or
// written in its current context. It is a process-lifetime ledger shared by
// the file tools because read_file, edit_file and write_file are separate
// instances. Bounded maps keep long-lived gateways from growing without limit.
type fileLedger struct {
	mu       sync.Mutex
	sessions map[string]*ledgerSession
	order    []string
}

type ledgerSession struct {
	files map[string]fileIdentity
	order []string
}

const (
	ledgerDefaultSession = "__default__"
	ledgerMaxSessions    = 256
	ledgerMaxFiles       = 512
)

var sharedFileLedger = &fileLedger{sessions: make(map[string]*ledgerSession)}

func ledgerSessionKey(ctx context.Context) string {
	key := toolshared.ToolSessionKey(ctx)
	if key == "" {
		return ledgerDefaultSession
	}
	return key
}

// ledgerPath normalizes a tool path to the same canonical key for read, write
// and edit even when the caller mixes relative and absolute forms or symlinks.
func ledgerPath(workspace, path string) string {
	p := path
	if workspace != "" && !filepath.IsAbs(p) {
		p = filepath.Join(workspace, p)
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}
	return filepath.Clean(p)
}

func identityFromInfo(info fs.FileInfo) (fileIdentity, bool) {
	if info == nil {
		return fileIdentity{}, false
	}
	return fileIdentity{size: info.Size(), mtime: info.ModTime().UnixNano()}, true
}

func (l *fileLedger) sessionLocked(key string) *ledgerSession {
	if s, ok := l.sessions[key]; ok {
		return s
	}
	s := &ledgerSession{files: make(map[string]fileIdentity)}
	if len(l.order) >= ledgerMaxSessions {
		oldest := l.order[0]
		l.order = l.order[1:]
		delete(l.sessions, oldest)
	}
	l.sessions[key] = s
	l.order = append(l.order, key)
	return s
}

func (l *fileLedger) recordFullRead(ctx context.Context, workspace, path string, info fs.FileInfo) {
	identity, ok := identityFromInfo(info)
	if !ok {
		return
	}
	key := ledgerSessionKey(ctx)
	resolved := ledgerPath(workspace, path)
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.sessionLocked(key)
	if _, exists := s.files[resolved]; !exists {
		if len(s.order) >= ledgerMaxFiles {
			oldest := s.order[0]
			s.order = s.order[1:]
			delete(s.files, oldest)
		}
		s.order = append(s.order, resolved)
	}
	s.files[resolved] = identity
}

func (l *fileLedger) hasCurrentFullRead(ctx context.Context, workspace, path string, info fs.FileInfo) bool {
	identity, ok := identityFromInfo(info)
	if !ok {
		return false
	}
	key := ledgerSessionKey(ctx)
	resolved := ledgerPath(workspace, path)
	l.mu.Lock()
	defer l.mu.Unlock()
	s, ok := l.sessions[key]
	if !ok {
		return false
	}
	recorded, ok := s.files[resolved]
	return ok && recorded == identity
}

func (l *fileLedger) forget(sessionKey string) {
	key := sessionKey
	if key == "" {
		key = ledgerDefaultSession
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.sessions[key]; !ok {
		return
	}
	delete(l.sessions, key)
	for i, existing := range l.order {
		if existing == key {
			l.order = append(l.order[:i], l.order[i+1:]...)
			break
		}
	}
}

func recordFullRead(ctx context.Context, workspace, path string, info fs.FileInfo) {
	sharedFileLedger.recordFullRead(ctx, workspace, path, info)
}

func hasCurrentFullRead(ctx context.Context, workspace, path string, info fs.FileInfo) bool {
	return sharedFileLedger.hasCurrentFullRead(ctx, workspace, path, info)
}

// recordCurrentFile snapshots the file after the tool itself has read or
// written the whole content, so a following write_file in the same session is
// allowed without a redundant read_file round-trip.
func recordCurrentFile(ctx context.Context, sysFs fileSystem, workspace, path string) {
	info, err := sysFs.Stat(path)
	if err != nil {
		return
	}
	recordFullRead(ctx, workspace, path, info)
}
