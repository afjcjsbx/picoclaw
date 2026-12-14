package tools

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sipeed/picoclaw/pkg/constants"
	"github.com/sipeed/picoclaw/pkg/logger"
	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

// PtyKeyMode represents arrow key encoding mode for PTY sessions.
// Programs send smkx/rmkx sequences to switch between CSI and SS3 modes.
type PtyKeyMode uint8

const (
	PtyKeyModeCSI PtyKeyMode = iota // triggered by rmkx (\x1b[?1l)
	PtyKeyModeSS3                   // triggered by smkx (\x1b[?1h)
)

const PtyKeyModeNotFound PtyKeyMode = 255

var (
	ErrSessionNotFound = errors.New("session not found")
	ErrSessionDone     = errors.New("session already completed")
	ErrPTYNotSupported = errors.New("PTY is not supported on this platform")
	ErrNoStdin         = errors.New("no stdin available")
)

type ProcessSession struct {
	mu              sync.Mutex
	ID              string
	PID             int
	Command         string
	PTY             bool
	Background      bool
	StartTime       int64
	ExitTime        int64
	ExitCode        int
	Status          string
	ownerAgentID    string
	ownerChannel    string
	ownerChatID     string
	ownerSessionKey string
	// movedFromForeground marks a session created by promoting a running
	// foreground command. /stop kills these sessions for the conversation;
	// explicit background runs are left alone.
	movedFromForeground bool
	stdinWriter         io.Writer
	stdoutPipe          io.Reader
	outputBuffer        *bytes.Buffer
	outputBase          int64
	totalOutput         int64
	ptyMaster           *os.File

	// spill receives the full session stream once the in-memory window
	// overflows. For a persisted background session it is opened from the
	// first byte with a stable path and doubles as the durable session log.
	spill spillFile

	// persistent marks a session whose output is mirrored to the exec session
	// store. manager is the owning SessionManager, if any.
	persistent bool
	manager    *SessionManager

	// ptyKeyMode tracks arrow key encoding mode (CSI vs SS3)
	ptyKeyMode PtyKeyMode

	// done is closed exactly once when the session reaches a terminal state.
	done       chan struct{}
	doneClosed bool
	killed     bool

	// onComplete is installed by ExecuteAsync so a background run can notify
	// the agent when it exits. notifyStarted guards the one-shot watcher.
	onComplete    func()
	notifyStarted bool

	// waiting counts callers blocked on the exit; resultSeen is set once one
	// returned the final output. The model already has the result then, so the
	// completion notice would only repeat it and cost another turn.
	waiting    int
	resultSeen bool

	// idleChecks counts consecutive poll/wait calls that saw no new output;
	// lastCheckLen is the total output length they compared against.
	idleChecks   int
	lastCheckLen int64
}

// noteCheck records one poll/wait of a still-running session and returns how
// many consecutive checks in a row saw no new output (the first check on a
// silent session already counts).
func (s *ProcessSession) noteCheck() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	if n := s.totalOutput; n != s.lastCheckLen {
		s.lastCheckLen, s.idleChecks = n, 0
	} else {
		s.idleChecks++
	}
	return s.idleChecks
}

func (s *ProcessSession) IsDone() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Status == "done" || s.Status == "exited" || s.Status == "interrupted"
}

// IsInterrupted reports whether the session was restored after a gateway
// restart and its process is no longer attached. The exit status is unknown.
func (s *ProcessSession) IsInterrupted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Status == "interrupted"
}

func (s *ProcessSession) GetPtyKeyMode() PtyKeyMode {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ptyKeyMode
}

func (s *ProcessSession) SetPtyKeyMode(mode PtyKeyMode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ptyKeyMode = mode
}

func (s *ProcessSession) GetStatus() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Status
}

func (s *ProcessSession) GetExitCode() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ExitCode
}

func (s *ProcessSession) killProcess() error {
	s.mu.Lock()

	if s.Status != "running" {
		s.mu.Unlock()
		return ErrSessionDone
	}

	pid := s.PID
	if pid <= 0 {
		s.mu.Unlock()
		return ErrSessionNotFound
	}

	if err := killProcessGroup(pid); err != nil {
		s.mu.Unlock()
		return err
	}

	// Release the session's own descriptors: the reader goroutine can then
	// observe the closure and stop, and a dead session keeps no fd open.
	if s.ptyMaster != nil {
		_ = s.ptyMaster.Close()
	}
	if closer, ok := s.stdinWriter.(io.Closer); ok {
		_ = closer.Close()
	}

	s.killed = true
	s.finishLocked(-1)
	s.mu.Unlock()
	s.persist()
	return nil
}

func (s *ProcessSession) Kill() error {
	return s.killProcess()
}

// persist snapshots the session through its manager, if it has one.
func (s *ProcessSession) persist() {
	s.mu.Lock()
	manager := s.manager
	s.mu.Unlock()
	if manager != nil {
		manager.persist(s)
	}
}

// finish records a terminal state and closes Done exactly once. A killed
// session keeps the -1 exit code set by killProcess; a late reader cannot
// overwrite it with the signal-derived status.
func (s *ProcessSession) finish(exitCode int) {
	s.mu.Lock()
	s.finishLocked(exitCode)
	s.mu.Unlock()
	s.persist()
}

func (s *ProcessSession) finishLocked(exitCode int) {
	if s.Status == "done" || s.Status == "exited" || s.Status == "interrupted" {
		return
	}
	s.ExitCode = exitCode
	s.Status = "done"
	if s.ExitTime == 0 {
		s.ExitTime = time.Now().Unix()
	}
	s.ensureDoneLocked()
	if !s.doneClosed {
		close(s.done)
		s.doneClosed = true
	}
	// A non-PTY reader calls finish after its last append, so the artifacts can
	// be closed now. PTY readers can deliver a final tail after Wait returns;
	// their descriptor is released by the session cleanup instead.
	if !s.PTY {
		_ = s.spill.close()
	}
}

func (s *ProcessSession) ensureDoneLocked() {
	if s.done == nil {
		s.done = make(chan struct{})
	}
}

// Done returns a channel closed when the session exits or is killed.
func (s *ProcessSession) Done() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureDoneLocked()
	if (s.Status == "done" || s.Status == "exited" || s.Status == "interrupted") && !s.doneClosed {
		close(s.done)
		s.doneClosed = true
	}
	return s.done
}

// SetCompletion installs the one-shot completion callback. The first caller
// wins; ExecuteAsync installs it right after a background session starts.
func (s *ProcessSession) SetCompletion(fn func()) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.onComplete == nil {
		s.onComplete = fn
	}
}

// StartNotify arms the completion watcher. It returns false when no callback
// was installed or the watcher was already armed. A killed session, or one
// whose final output a wait already returned, does not emit a notification.
func (s *ProcessSession) StartNotify() bool {
	s.mu.Lock()
	if s.notifyStarted || s.onComplete == nil {
		s.mu.Unlock()
		return false
	}
	s.notifyStarted = true
	fn := s.onComplete
	s.mu.Unlock()

	go func() {
		<-s.Done()
		s.mu.Lock()
		skip := s.killed || s.waiting > 0 || s.resultSeen
		s.mu.Unlock()
		if !skip {
			fn()
		}
	}()
	return true
}

// beginWait registers a caller blocked on the session's exit.
func (s *ProcessSession) beginWait() {
	s.mu.Lock()
	s.waiting++
	s.mu.Unlock()
}

// endWait unregisters it. delivered is true when it returned the final output.
func (s *ProcessSession) endWait(delivered bool) {
	s.mu.Lock()
	s.waiting--
	s.resultSeen = s.resultSeen || delivered
	s.mu.Unlock()
}

// NotifyEnabled reports whether the completion watcher was armed.
func (s *ProcessSession) NotifyEnabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.notifyStarted
}

// Tail returns the last n bytes retained by the session without consuming
// them. Callers use it for poll/wait/completion previews.
func (s *ProcessSession) Tail(n int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n <= 0 || s.outputBuffer == nil || s.outputBuffer.Len() == 0 {
		return ""
	}
	data := s.outputBuffer.Bytes()
	if len(data) > n {
		data = data[len(data)-n:]
	}
	return string(data)
}

func (s *ProcessSession) Write(data string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.Status != "running" {
		return ErrSessionDone
	}

	var writer io.Writer
	if s.PTY && s.ptyMaster != nil {
		writer = s.ptyMaster
	} else if s.stdinWriter != nil {
		writer = s.stdinWriter
	} else {
		return ErrNoStdin
	}

	_, err := writer.Write([]byte(data))
	return err
}

// appendOutput appends p to the rolling session log. The retained window is
// capped at maxOutputBufferSize; dropped prefixes move outputBase forward so
// absolute offsets remain stable for ReadRange callers. The first overflow
// opens an artifact and writes the full stream so far; later overflow writes
// only the dropped prefix.
func (s *ProcessSession) appendOutput(p []byte) {
	if len(p) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.outputBuffer == nil {
		s.outputBuffer = &bytes.Buffer{}
	}
	s.totalOutput += int64(len(p))
	_, _ = s.outputBuffer.Write(p)

	// A persisted background session mirrors every chunk to its stable log.
	// The same file is the session artifact, so no second spill is created.
	if s.persistent {
		if !s.spill.active() && !s.spill.off {
			s.spill.start(nil)
		}
		s.spill.write(p)
	}

	if s.outputBuffer.Len() <= maxOutputBufferSize {
		return
	}
	if s.persistent {
		drop := s.outputBuffer.Len() - maxOutputBufferSize
		s.outputBuffer.Next(drop)
		s.outputBase += int64(drop)
		return
	}

	// The opening snapshot already contains the bytes appended so far (the
	// buffer includes p). Every later chunk is written immediately, so the
	// artifact is always the complete stream and trimming the buffer no longer
	// needs to copy dropped bytes.
	if s.spill.active() {
		s.spill.write(p)
	} else {
		s.spill.start(s.outputBuffer.Bytes())
	}

	drop := s.outputBuffer.Len() - maxOutputBufferSize
	s.outputBuffer.Next(drop)
	s.outputBase += int64(drop)
}

// SpillInfo returns the session artifact path and whether it reached the size
// cap. For a persisted background session the artifact is opened from the
// first output chunk; otherwise it is created after the in-memory window
// overflows.
func (s *ProcessSession) SpillInfo() (path string, capped bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.spill.path, s.spill.capped
}

func (s *ProcessSession) closeSpill() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.spill.close()
}

// Read returns the retained output without consuming it. The idle counter is
// reset so a read counts as observing the current output.
func (s *ProcessSession) Read() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.idleChecks, s.lastCheckLen = 0, s.totalOutput
	if s.outputBuffer == nil || s.outputBuffer.Len() == 0 {
		return ""
	}
	return s.outputBuffer.String()
}

// SessionOutputPage is one page of retained session output. Offsets and byte
// counts are absolute from the start of the session log.
type SessionOutputPage struct {
	Text         string
	Offset       int64
	NextOffset   int64
	TotalBytes   int64
	DroppedBytes int64
	SkippedBytes int64
	HasMore      bool
}

// ReadRange returns at most limit bytes starting at absolute byte offset. It
// never consumes the log. DroppedBytes is the total evicted from the rolling
// window; SkippedBytes is how much of the request was unavailable because the
// offset predates that window.
func (s *ProcessSession) ReadRange(offset, limit int64) SessionOutputPage {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.idleChecks, s.lastCheckLen = 0, s.totalOutput
	if offset < 0 {
		offset = 0
	}
	page := SessionOutputPage{
		Offset:       offset,
		NextOffset:   offset,
		TotalBytes:   s.totalOutput,
		DroppedBytes: s.outputBase,
	}
	if s.outputBuffer == nil || s.outputBuffer.Len() == 0 {
		return page
	}
	if offset < s.outputBase {
		page.SkippedBytes = s.outputBase - offset
		offset = s.outputBase
		page.Offset = offset
		page.NextOffset = offset
	}
	data := s.outputBuffer.Bytes()
	rel := offset - s.outputBase
	if rel >= int64(len(data)) {
		return page
	}
	if limit <= 0 || limit > int64(len(data))-rel {
		limit = int64(len(data)) - rel
	}
	end := rel + limit
	page.Text = string(data[rel:end])
	page.NextOffset = offset + int64(len(page.Text))
	page.HasMore = page.NextOffset < page.TotalBytes
	return page
}

func (s *ProcessSession) TotalBytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.totalOutput
}

func (s *ProcessSession) DroppedBytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.outputBase
}

func (s *ProcessSession) ToSessionInfo() toolshared.SessionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()

	return toolshared.SessionInfo{
		ID:           s.ID,
		Command:      s.Command,
		Status:       s.Status,
		PID:          s.PID,
		StartedAt:    s.StartTime,
		ExitCode:     s.ExitCode,
		ExitedAt:     s.ExitTime,
		ArtifactPath: s.spill.path,
	}
}

// isOwnedBy reports whether the session belongs to the caller identified by
// agentID, channel and chatID. Ownership is recorded when the session starts.
func (s *ProcessSession) isOwnedBy(agentID, channel, chatID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ownerAgentID == agentID &&
		s.ownerChannel == strings.TrimSpace(channel) &&
		s.ownerChatID == chatID
}

// isMovedForSession reports whether a still-running session was created by
// promoting a foreground command from the given conversation.
func (s *ProcessSession) isMovedForSession(sessionKey, ownerChannel string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.movedFromForeground &&
		s.ownerSessionKey == strings.TrimSpace(sessionKey) &&
		(ownerChannel == "" || s.ownerChannel == ownerChannel) &&
		s.Status == "running"
}

// retentionTime returns the session's terminal state and the timestamp the
// retention window should start from: exit time for completed sessions,
// start time as a fallback for manually constructed or legacy records.
func (s *ProcessSession) retentionTime() (done bool, ts int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	done = s.Status == "done" || s.Status == "exited" || s.Status == "interrupted"
	ts = s.ExitTime
	if ts == 0 {
		ts = s.StartTime
	}
	return done, ts
}

type SessionManager struct {
	mu       sync.RWMutex
	sessions map[string]*ProcessSession
	store    *sessionStore
	stopCh   chan struct{}
	stopOnce sync.Once
}

func NewSessionManager() *SessionManager {
	sm := &SessionManager{
		sessions: make(map[string]*ProcessSession),
		stopCh:   make(chan struct{}),
	}

	// Start cleaner goroutine - runs every 5 minutes, cleans up sessions done for >30 minutes
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-sm.stopCh:
				return
			case <-ticker.C:
				sm.cleanupOldSessions()
			}
		}
	}()

	return sm
}

// Stop shuts down the background cleanup goroutine. Safe to call multiple
// times from concurrent goroutines. After Stop returns, the SessionManager
// is still usable — only the cleanup goroutine is terminated.
func (sm *SessionManager) Stop() {
	sm.stopOnce.Do(func() {
		close(sm.stopCh)
	})
}

// KillMovedForSession terminates running sessions that were created by
// promoting a foreground command from sessionKey. Explicit background runs are
// not touched. It returns the number of sessions killed.
func (sm *SessionManager) KillMovedForSession(sessionKey string) int {
	return sm.killMovedForSession(sessionKey, "")
}

func (sm *SessionManager) killMovedForSession(sessionKey, ownerChannel string) int {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return 0
	}

	// Copy the session list before taking any per-session lock: a session
	// finishing under its own lock may call back into the manager to persist.
	sm.mu.RLock()
	sessions := make([]*ProcessSession, 0, len(sm.sessions))
	for _, session := range sm.sessions {
		sessions = append(sessions, session)
	}
	sm.mu.RUnlock()

	killed := 0
	for _, session := range sessions {
		if !session.isMovedForSession(sessionKey, ownerChannel) {
			continue
		}
		if err := session.Kill(); err != nil {
			if !errors.Is(err, ErrSessionDone) && !errors.Is(err, ErrSessionNotFound) {
				logger.WarnCF("shell", "Failed to stop moved foreground session",
					map[string]any{"session_id": session.ID, "error": err.Error()})
			}
			continue
		}
		killed++
	}
	return killed
}

// cleanupOldSessions removes sessions whose retention window has elapsed.
// The window starts when the session exits, not when it started, so a long
// job keeps its final output readable for the full period.
func (sm *SessionManager) cleanupOldSessions() {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	cutoff := time.Now().Add(-30 * time.Minute)
	for id, session := range sm.sessions {
		done, ts := session.retentionTime()
		if !done || ts >= cutoff.Unix() {
			continue
		}
		session.closeSpill()
		delete(sm.sessions, id)
		if sm.store != nil {
			sm.store.remove(id)
		}
	}
}

func (sm *SessionManager) Add(session *ProcessSession) {
	session.mu.Lock()
	session.manager = sm
	session.mu.Unlock()

	sm.mu.Lock()
	sm.sessions[session.ID] = session
	sm.mu.Unlock()

	sm.persist(session)
}

// UseStore attaches a durable session store and loads the records it contains.
// It is called once during process startup, before commands are accepted. A
// missing or unreadable record is skipped; a record that was running when the
// previous process exited is restored as interrupted, never as completed.
func (sm *SessionManager) UseStore(store *sessionStore) error {
	if store == nil {
		return nil
	}
	records, err := store.load()
	if err != nil {
		return err
	}

	sm.mu.Lock()
	sm.store = store
	restored := make([]*ProcessSession, 0, len(records))
	for _, rec := range records {
		if _, exists := sm.sessions[rec.ID]; exists {
			continue
		}
		session := store.loadSession(rec, sm)
		sm.sessions[session.ID] = session
		restored = append(restored, session)
	}
	sm.mu.Unlock()

	// Persist the reconciled state so a second restart keeps the interrupted
	// status and exit times instead of recomputing them.
	for _, session := range restored {
		sm.persist(session)
	}
	return nil
}

// AttachStore makes a background session durable. The log is opened lazily on
// the first output chunk, so a command that fails to start leaves no file.
func (sm *SessionManager) AttachStore(session *ProcessSession) {
	if session == nil {
		return
	}
	sm.mu.RLock()
	store := sm.store
	sm.mu.RUnlock()
	if store == nil {
		return
	}

	session.mu.Lock()
	session.persistent = true
	session.spill = spillFile{fixedPath: store.logPath(session.ID), limit: maxOutputSpillBytes}
	session.mu.Unlock()
}

// persist writes the current session snapshot when persistence is enabled.
// A write failure is logged and ignored: disk trouble must not stop a command
// or its output pump.
func (sm *SessionManager) persist(session *ProcessSession) {
	if session == nil {
		return
	}
	sm.mu.RLock()
	store := sm.store
	sm.mu.RUnlock()
	if store == nil {
		return
	}
	if err := store.save(recordFromSession(session)); err != nil {
		logger.WarnCF("tools", "Failed to persist exec session", map[string]any{
			"session_id": session.ID,
			"error":      err.Error(),
		})
	}
}

func (sm *SessionManager) Get(sessionID string) (*ProcessSession, error) {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	session, ok := sm.sessions[sessionID]
	if !ok {
		return nil, ErrSessionNotFound
	}

	return session, nil
}

// GetForCaller returns a session only when the caller may access it. Internal
// channels can see every session; remote callers can only access sessions
// created by the same agent, channel and chat. Unauthorized lookups return
// ErrSessionNotFound so callers cannot probe for session existence.
func (sm *SessionManager) GetForCaller(
	sessionID, agentID, channel, chatID string,
) (*ProcessSession, error) {
	session, err := sm.Get(sessionID)
	if err != nil {
		return nil, err
	}
	if constants.IsInternalChannel(strings.TrimSpace(channel)) {
		return session, nil
	}
	if !session.isOwnedBy(agentID, channel, chatID) {
		return nil, ErrSessionNotFound
	}
	return session, nil
}

func (sm *SessionManager) Remove(sessionID string) {
	sm.mu.Lock()
	delete(sm.sessions, sessionID)
	store := sm.store
	sm.mu.Unlock()
	if store != nil {
		store.remove(sessionID)
	}
}

func (sm *SessionManager) List() []toolshared.SessionInfo {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	result := make([]toolshared.SessionInfo, 0, len(sm.sessions))
	for _, session := range sm.sessions {
		result = append(result, session.ToSessionInfo())
	}

	return result
}

// ListRunningForSessionKey returns running sessions owned by one session key.
// It is used to report outstanding shell work in a subagent result.
func (sm *SessionManager) ListRunningForSessionKey(sessionKey string) []toolshared.SessionInfo {
	sessionKey = strings.TrimSpace(sessionKey)
	if sm == nil || sessionKey == "" {
		return nil
	}

	sm.mu.RLock()
	sessions := make([]*ProcessSession, 0, len(sm.sessions))
	for _, session := range sm.sessions {
		sessions = append(sessions, session)
	}
	sm.mu.RUnlock()

	result := make([]toolshared.SessionInfo, 0, len(sessions))
	for _, session := range sessions {
		session.mu.Lock()
		owned := session.ownerSessionKey == sessionKey
		running := session.Status == "running"
		session.mu.Unlock()
		if owned && running {
			result = append(result, session.ToSessionInfo())
		}
	}
	return result
}

// OutstandingExecSessions returns running exec sessions owned by a turn. It is
// the low-cost source used when a child reports outstanding background work.
func OutstandingExecSessions(sessionKey string) []toolshared.SessionInfo {
	return getSessionManager().ListRunningForSessionKey(sessionKey)
}

// ListForCaller returns the sessions visible to the caller. Internal channels
// see everything; remote callers only see sessions they own.
func (sm *SessionManager) ListForCaller(agentID, channel, chatID string) []toolshared.SessionInfo {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	showAll := constants.IsInternalChannel(strings.TrimSpace(channel))
	result := make([]toolshared.SessionInfo, 0, len(sm.sessions))
	for _, session := range sm.sessions {
		if !showAll && !session.isOwnedBy(agentID, channel, chatID) {
			continue
		}
		result = append(result, session.ToSessionInfo())
	}

	return result
}

func generateSessionID() string {
	return uuid.New().String()[:8]
}
