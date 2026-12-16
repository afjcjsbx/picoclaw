package tools

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/fileutil"
)

// execSessionStoreDir is the directory under the PicoClaw state root that
// holds the durable background-session journal.
const execSessionStoreDir = "exec-sessions"

// sessionIDPattern keeps a persisted id from becoming a path component.
var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// sessionRecord is the durable form of one background session. A record that
// was running when the previous process exited is restored as interrupted, not
// as completed.
type sessionRecord struct {
	ID        string `json:"id"`
	Command   string `json:"command"`
	PID       int    `json:"pid,omitempty"`
	StartTime int64  `json:"startTime,omitempty"`
	ExitTime  int64  `json:"exitTime,omitempty"`
	ExitCode  *int   `json:"exitCode,omitempty"`
	Status    string `json:"status"`

	OwnerAgentID string `json:"ownerAgentId,omitempty"`
	OwnerChannel string `json:"ownerChannel,omitempty"`
	OwnerChatID  string `json:"ownerChatId,omitempty"`
}

// sessionStore writes one JSON record and one output log per background
// session. Persistence is best-effort: a write failure must never stop a
// running command or its output pump.
type sessionStore struct {
	dir string
}

func newSessionStore(dir string) (*sessionStore, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("exec session store directory is empty")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create exec session store: %w", err)
	}
	return &sessionStore{dir: dir}, nil
}

// ExecSessionStorePath returns the default durable session directory for a
// PicoClaw home. Callers pass it to ConfigureExecSessionStore during startup.
func ExecSessionStorePath(home string) string {
	return filepath.Join(home, "state", execSessionStoreDir)
}

func (s *sessionStore) recordPath(id string) string {
	return filepath.Join(s.dir, id+".json")
}

func (s *sessionStore) logPath(id string) string {
	return filepath.Join(s.dir, id+".log")
}

func (s *sessionStore) save(rec sessionRecord) error {
	if s == nil {
		return nil
	}
	if !sessionIDPattern.MatchString(rec.ID) {
		return fmt.Errorf("invalid exec session id %q", rec.ID)
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("marshal exec session %s: %w", rec.ID, err)
	}
	if err := fileutil.WriteFileAtomicNoSync(s.recordPath(rec.ID), data, 0o600); err != nil {
		return fmt.Errorf("write exec session record: %w", err)
	}
	return nil
}

func (s *sessionStore) remove(id string) {
	if s == nil || !sessionIDPattern.MatchString(id) {
		return
	}
	_ = os.Remove(s.recordPath(id))
	_ = os.Remove(s.logPath(id))
}

func (s *sessionStore) load() ([]sessionRecord, error) {
	if s == nil {
		return nil, nil
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read exec session store: %w", err)
	}
	records := make([]sessionRecord, 0, len(entries))
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !sessionIDPattern.MatchString(id) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, entry.Name()))
		if err != nil {
			continue
		}
		var rec sessionRecord
		if json.Unmarshal(data, &rec) == nil && rec.ID == id {
			records = append(records, rec)
		}
	}
	return records, nil
}

// recordFromSession snapshots a live session for persistence.
func recordFromSession(s *ProcessSession) sessionRecord {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec := sessionRecord{
		ID:           s.ID,
		Command:      s.Command,
		PID:          s.PID,
		StartTime:    s.StartTime,
		ExitTime:     s.ExitTime,
		Status:       s.Status,
		OwnerAgentID: s.ownerAgentID,
		OwnerChannel: s.ownerChannel,
		OwnerChatID:  s.ownerChatID,
	}
	if s.Status == "done" || s.Status == "exited" {
		code := s.ExitCode
		rec.ExitCode = &code
	}
	return rec
}

// loadSession restores one record. A session that was running when the gateway
// died becomes interrupted: its process is not attached to the new gateway, so
// its exit status is unknown and must not be reported as success.
func (s *sessionStore) loadSession(rec sessionRecord, manager *SessionManager) *ProcessSession {
	status := rec.Status
	if status != "done" && status != "exited" && status != "interrupted" {
		status = "interrupted"
	}

	session := &ProcessSession{
		ID:           rec.ID,
		PID:          rec.PID,
		Command:      rec.Command,
		StartTime:    rec.StartTime,
		ExitTime:     rec.ExitTime,
		Status:       status,
		persistent:   true,
		ownerAgentID: rec.OwnerAgentID,
		ownerChannel: rec.OwnerChannel,
		ownerChatID:  rec.OwnerChatID,
		manager:      manager,
	}
	if status == "interrupted" {
		if session.ExitTime == 0 {
			session.ExitTime = time.Now().Unix()
		}
	} else if rec.ExitCode != nil {
		session.ExitCode = *rec.ExitCode
	}

	path := s.logPath(rec.ID)
	data, readErr := os.ReadFile(path)
	size := int64(len(data))
	if readErr != nil {
		data, size = nil, 0
	}
	if size > maxOutputBufferSize {
		data = data[size-maxOutputBufferSize:]
	}
	session.spill = spillFile{path: path, size: size, capped: size >= maxOutputSpillBytes, off: true}
	if len(data) > 0 {
		session.outputBuffer = bytes.NewBuffer(data)
	}
	session.totalOutput = size
	session.outputBase = size - int64(len(data))
	return session
}

// ConfigureExecSessionStore enables durable exec sessions on the shared
// manager and restores the records from dir. It is safe to call more than
// once; a store failure is returned to the caller, which can log it and
// continue with in-memory sessions.
func ConfigureExecSessionStore(dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil
	}

	globalSessionManager.mu.RLock()
	sameStore := globalSessionManager.store != nil && globalSessionManager.store.dir == dir
	globalSessionManager.mu.RUnlock()
	if sameStore {
		return nil
	}

	store, err := newSessionStore(dir)
	if err != nil {
		return err
	}

	sessionManagerMu.Lock()
	defer sessionManagerMu.Unlock()
	return globalSessionManager.UseStore(store)
}
