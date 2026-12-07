package channels

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/sipeed/picoclaw/pkg/logger"
)

const (
	toolFeedbackAnimationInterval = 3 * time.Second
	// toolFeedbackAnimationMaxDuration is a safety cap for a progress card whose
	// lifecycle cleanup was missed (aborted turn, failed delivery). Without it
	// the animator keeps editing the channel message forever.
	toolFeedbackAnimationMaxDuration = 5 * time.Minute
	toolFeedbackEditTimeout          = 5 * time.Second
)

// maxTrackedToolFeedbackAge bounds how long a progress card may stay tracked
// and be reused. A tracked card is normally consumed by the final reply of the
// same turn; anything older was left behind by an aborted turn, a failed
// delivery, or a terminal notice, and must never be edited into a later reply.
const maxTrackedToolFeedbackAge = 5 * time.Minute

const initialToolFeedbackAnimationFrame = ""

var toolFeedbackAnimationFrames = []string{"..", "."}

// MaxToolFeedbackAnimationFrameLength returns the largest frame suffix length
// so callers can reserve room before sending messages to length-limited APIs.
func MaxToolFeedbackAnimationFrameLength() int {
	maxLen := len([]rune(initialToolFeedbackAnimationFrame))
	for _, frame := range toolFeedbackAnimationFrames {
		if frameLen := len([]rune(frame)); frameLen > maxLen {
			maxLen = frameLen
		}
	}
	return maxLen
}

type toolFeedbackAnimationState struct {
	messageID   string
	baseContent string
	createdAt   time.Time
	// version identifies this tracked card. The animator bumps the chat's
	// version on every Record/Clear/StopAll, so a completion that took this
	// entry can tell whether it still owns the chat before re-installing it.
	version  uint64
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once

	mu         sync.Mutex
	editCancel context.CancelFunc
	stopping   bool
}

type ToolFeedbackAnimator struct {
	mu                sync.Mutex
	editFn            func(ctx context.Context, chatID, messageID, content string) error
	entries           map[string]*toolFeedbackAnimationState
	versions          map[string]uint64
	animationInterval time.Duration
	maxDuration       time.Duration
	editTimeout       time.Duration
}

func NewToolFeedbackAnimator(
	editFn func(ctx context.Context, chatID, messageID, content string) error,
) *ToolFeedbackAnimator {
	return &ToolFeedbackAnimator{
		editFn:            editFn,
		entries:           make(map[string]*toolFeedbackAnimationState),
		versions:          make(map[string]uint64),
		animationInterval: toolFeedbackAnimationInterval,
		maxDuration:       toolFeedbackAnimationMaxDuration,
		editTimeout:       toolFeedbackEditTimeout,
	}
}

func (a *ToolFeedbackAnimator) Current(chatID string) (string, bool) {
	if a == nil || strings.TrimSpace(chatID) == "" {
		return "", false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	entry, ok := a.entries[chatID]
	if !ok || strings.TrimSpace(entry.messageID) == "" {
		return "", false
	}
	return entry.messageID, true
}

func (a *ToolFeedbackAnimator) Record(chatID, messageID, content string) {
	if a == nil {
		return
	}
	chatID = strings.TrimSpace(chatID)
	messageID = strings.TrimSpace(messageID)
	content = strings.TrimSpace(content)
	if chatID == "" || messageID == "" || content == "" {
		return
	}

	entry := &toolFeedbackAnimationState{
		messageID:   messageID,
		baseContent: content,
		createdAt:   time.Now(),
		stop:        make(chan struct{}),
		done:        make(chan struct{}),
	}

	var previous *toolFeedbackAnimationState
	a.mu.Lock()
	if a.entries == nil {
		a.entries = make(map[string]*toolFeedbackAnimationState)
	}
	entry.version = a.nextVersionLocked(chatID)
	if old := a.entries[chatID]; old != nil {
		previous = old
	}
	a.entries[chatID] = entry
	a.mu.Unlock()

	a.stopEntry(previous)
	go a.run(chatID, entry)
}

// Clear stops tracking chatID. It also invalidates any completion that already
// took the entry, so a late edit failure cannot resurrect a dismissed card.
func (a *ToolFeedbackAnimator) Clear(chatID string) {
	if a == nil {
		return
	}
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return
	}

	a.mu.Lock()
	a.nextVersionLocked(chatID)
	entry := a.entries[chatID]
	delete(a.entries, chatID)
	a.mu.Unlock()

	a.stopEntry(entry)
}

func (a *ToolFeedbackAnimator) Take(chatID string) (string, string, bool) {
	entry := a.takeEntry(chatID)
	if entry == nil {
		return "", "", false
	}
	return entry.messageID, entry.baseContent, true
}

// Update edits an existing tracked feedback message. If the edit fails, the
// previous feedback state is restored so callers can retry without orphaning
// the old progress message. A concurrent Clear, StopAll or newer Record wins:
// the stale completion never re-installs or removes that newer entry.
func (a *ToolFeedbackAnimator) Update(ctx context.Context, chatID, content string) (string, bool, error) {
	if a == nil || a.editFn == nil {
		return "", false, nil
	}
	chatID = strings.TrimSpace(chatID)
	entry := a.takeEntry(chatID)
	if entry == nil {
		return "", false, nil
	}

	animatedContent := InitialAnimatedToolFeedbackContent(content)
	if err := a.editFn(ctx, chatID, entry.messageID, animatedContent); err != nil {
		a.restoreEntry(chatID, entry, entry.messageID, entry.baseContent, false)
		return "", true, err
	}

	a.restoreEntry(chatID, entry, entry.messageID, content, true)
	return entry.messageID, true, nil
}

func (a *ToolFeedbackAnimator) StopAll() {
	if a == nil {
		return
	}
	a.mu.Lock()
	entries := make([]*toolFeedbackAnimationState, 0, len(a.entries))
	for chatID, entry := range a.entries {
		a.nextVersionLocked(chatID)
		entries = append(entries, entry)
		delete(a.entries, chatID)
	}
	// Invalidate detached entries that are currently being edited by a caller.
	for chatID := range a.versions {
		a.nextVersionLocked(chatID)
	}
	a.mu.Unlock()

	for _, entry := range entries {
		a.stopEntry(entry)
	}
}

func (a *ToolFeedbackAnimator) nextVersionLocked(chatID string) uint64 {
	if a.versions == nil {
		a.versions = make(map[string]uint64)
	}
	a.versions[chatID]++
	return a.versions[chatID]
}

// takeEntry detaches the tracked entry and stops its animation. The caller owns
// the returned entry until it either installs a new card or restores this one.
func (a *ToolFeedbackAnimator) takeEntry(chatID string) *toolFeedbackAnimationState {
	if a == nil {
		return nil
	}
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return nil
	}

	a.mu.Lock()
	entry := a.entries[chatID]
	delete(a.entries, chatID)
	a.mu.Unlock()

	if entry == nil || strings.TrimSpace(entry.messageID) == "" {
		return nil
	}
	a.stopEntry(entry)
	// A card that predates the current turn must not be reused: editing it
	// would rewrite an older bubble instead of posting the reply in place.
	if !entry.createdAt.IsZero() && time.Since(entry.createdAt) > maxTrackedToolFeedbackAge {
		return nil
	}
	return entry
}

// restoreEntry re-installs a taken entry only when this completion still owns
// the chat. Clear, StopAll or a newer Record bump the chat version and make the
// restore a no-op, so stale completions cannot restart or replace feedback.
func (a *ToolFeedbackAnimator) restoreEntry(
	chatID string,
	entry *toolFeedbackAnimationState,
	messageID, content string,
	refreshAge bool,
) bool {
	if a == nil || entry == nil {
		return false
	}
	messageID = strings.TrimSpace(messageID)
	content = strings.TrimSpace(content)
	if messageID == "" || content == "" {
		return false
	}

	a.mu.Lock()
	if a.versions[chatID] != entry.version {
		a.mu.Unlock()
		return false
	}
	if current := a.entries[chatID]; current != nil && current != entry {
		a.mu.Unlock()
		return false
	}
	if a.entries == nil {
		a.entries = make(map[string]*toolFeedbackAnimationState)
	}
	entry.messageID = messageID
	entry.baseContent = content
	if refreshAge {
		entry.createdAt = time.Now()
	}
	entry.resetForRestart()
	a.entries[chatID] = entry
	a.mu.Unlock()

	go a.run(chatID, entry)
	return true
}

func (a *ToolFeedbackAnimator) run(chatID string, entry *toolFeedbackAnimationState) {
	defer close(entry.done)

	interval := a.animationInterval
	if interval <= 0 {
		interval = toolFeedbackAnimationInterval
	}
	maxDuration := a.maxDuration
	if maxDuration <= 0 {
		maxDuration = toolFeedbackAnimationMaxDuration
	}
	editTimeout := a.editTimeout
	if editTimeout <= 0 {
		editTimeout = toolFeedbackEditTimeout
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	lifetime := time.NewTimer(maxDuration)
	defer lifetime.Stop()

	frameIdx := 1

	for {
		select {
		case <-entry.stop:
			return
		case <-lifetime.C:
			logger.WarnCF("channels", "Tool feedback animation reached its maximum duration", map[string]any{
				"max_duration": maxDuration.String(),
			})
			return
		case <-ticker.C:
			if a.editFn == nil {
				continue
			}
			frame := toolFeedbackAnimationFrames[frameIdx%len(toolFeedbackAnimationFrames)]
			content := formatAnimatedToolFeedbackContent(entry.baseContent, frame)
			ctx, cancel := context.WithTimeout(context.Background(), editTimeout)
			if !entry.beginEdit(cancel) {
				// Cleanup already requested: do not start another network write.
				cancel()
				return
			}
			err := a.editFn(ctx, chatID, entry.messageID, content)
			entry.endEdit()
			cancel()
			if err != nil {
				if !entry.isStopping() {
					logger.WarnCF("channels", "Tool feedback animation stopped after edit failure", map[string]any{
						"error": err.Error(),
					})
				}
				return
			}
			frameIdx++
		}
	}
}

func InitialAnimatedToolFeedbackContent(baseContent string) string {
	return formatAnimatedToolFeedbackContent(baseContent, initialToolFeedbackAnimationFrame)
}

func formatAnimatedToolFeedbackContent(baseContent, frame string) string {
	baseContent = strings.TrimSpace(baseContent)
	frame = strings.TrimSpace(frame)
	if baseContent == "" {
		return ""
	}
	if frame == "" {
		return baseContent
	}
	lineBreak := strings.IndexByte(baseContent, '\n')
	if lineBreak < 0 {
		return appendToolFeedbackFrame(baseContent, frame)
	}
	return appendToolFeedbackFrame(baseContent[:lineBreak], frame) + baseContent[lineBreak:]
}

func appendToolFeedbackFrame(firstLine, frame string) string {
	firstLine = strings.TrimSpace(firstLine)
	frame = strings.TrimSpace(frame)
	if firstLine == "" {
		return ""
	}
	if frame == "" {
		return firstLine
	}

	openTick := strings.IndexByte(firstLine, '`')
	if openTick >= 0 {
		if closeOffset := strings.IndexByte(firstLine[openTick+1:], '`'); closeOffset >= 0 {
			closeTick := openTick + 1 + closeOffset
			return firstLine[:closeTick] + frame + firstLine[closeTick:]
		}
	}

	return firstLine + frame
}

// stopEntry cancels any in-flight edit, then waits for the animation goroutine
// to exit. Canceling first keeps cleanup from waiting on an HTTP call.
func (a *ToolFeedbackAnimator) stopEntry(entry *toolFeedbackAnimationState) {
	if entry == nil {
		return
	}
	entry.requestStop()
	<-entry.done
}

// beginEdit records the cancel function for an in-flight edit. It returns
// false when cleanup already started, so the caller must not issue a write.
func (s *toolFeedbackAnimationState) beginEdit(cancel context.CancelFunc) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return false
	}
	s.editCancel = cancel
	return true
}

func (s *toolFeedbackAnimationState) endEdit() {
	s.mu.Lock()
	s.editCancel = nil
	s.mu.Unlock()
}

func (s *toolFeedbackAnimationState) isStopping() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopping
}

// requestStop marks the entry as stopping, cancels the in-flight edit and
// closes the animation stop channel. It is safe to call more than once.
func (s *toolFeedbackAnimationState) requestStop() {
	s.mu.Lock()
	s.stopping = true
	cancel := s.editCancel
	s.editCancel = nil
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	s.stopOnce.Do(func() {
		close(s.stop)
	})
}

// resetForRestart prepares a stopped entry for a new animation run. The caller
// must have joined the previous run (stopEntry) before calling this.
func (s *toolFeedbackAnimationState) resetForRestart() {
	s.stopOnce = sync.Once{}
	s.stop = make(chan struct{})
	s.done = make(chan struct{})

	s.mu.Lock()
	s.stopping = false
	s.editCancel = nil
	s.mu.Unlock()
}
