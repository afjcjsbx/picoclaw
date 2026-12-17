package channels

import (
	"context"
	"strings"
)

// ToolFeedbackTracker holds the shared per-chat tool-feedback message state
// used by every channel implementation. Embed it in a channel struct and
// initialize it via NewToolFeedbackTracker.
//
// Embedding promotes the exported methods, keeping channels.toolFeedbackMessageTracker
// and channels.toolFeedbackMessageCleaner interfaces satisfied automatically.
type ToolFeedbackTracker struct {
	// Progress is the underlying animator. Exported so callers in other
	// packages can reach StopAll and Update directly (shutdown, in-turn updates).
	Progress *ToolFeedbackAnimator
	deleteFn func(context.Context, string, string) error
}

// NewToolFeedbackTracker returns a tracker wired to the given animator and
// delete function. deleteFn may be nil when deletion is not needed or is
// handled by a per-channel DismissToolFeedbackMessage override.
func NewToolFeedbackTracker(
	progress *ToolFeedbackAnimator,
	deleteFn func(context.Context, string, string) error,
) ToolFeedbackTracker {
	return ToolFeedbackTracker{Progress: progress, deleteFn: deleteFn}
}

// CurrentToolFeedbackMessage returns the tracked progress message ID for
// chatID, if any. Replaces the per-channel unexported currentToolFeedbackMessage helper.
func (t *ToolFeedbackTracker) CurrentToolFeedbackMessage(chatID string) (string, bool) {
	if t.Progress == nil {
		return "", false
	}
	return t.Progress.Current(chatID)
}

// TakeToolFeedbackMessage atomically removes and returns the tracked progress
// message for chatID. Replaces the per-channel unexported takeToolFeedbackMessage helper.
func (t *ToolFeedbackTracker) TakeToolFeedbackMessage(chatID string) (string, string, bool) {
	if t.Progress == nil {
		return "", "", false
	}
	return t.Progress.Take(chatID)
}

// RecordToolFeedbackMessage implements channels.toolFeedbackMessageTracker.
func (t *ToolFeedbackTracker) RecordToolFeedbackMessage(chatID, messageID, content string) {
	if t.Progress == nil {
		return
	}
	t.Progress.Record(chatID, messageID, content)
}

// ClearToolFeedbackMessage implements channels.toolFeedbackMessageTracker.
func (t *ToolFeedbackTracker) ClearToolFeedbackMessage(chatID string) {
	if t.Progress == nil {
		return
	}
	t.Progress.Clear(chatID)
}

// DismissToolFeedbackMessage implements channels.toolFeedbackMessageCleaner.
// Clears the tracked progress message and deletes it via deleteFn.
// Channels that require a different delete path (feishu, pico) shadow this
// method with their own implementation.
func (t *ToolFeedbackTracker) DismissToolFeedbackMessage(ctx context.Context, chatID string) {
	msgID, ok := t.CurrentToolFeedbackMessage(chatID)
	if !ok {
		return
	}
	t.DismissTracked(ctx, chatID, msgID)
}

// DismissTracked is the exported equivalent of dismissTrackedToolFeedbackMessage.
// It clears the tracked entry for chatID and deletes the given messageID via deleteFn.
// Called directly from channel Send methods that need to drop a tracked progress card.
func (t *ToolFeedbackTracker) DismissTracked(ctx context.Context, chatID, messageID string) {
	if strings.TrimSpace(chatID) == "" || strings.TrimSpace(messageID) == "" {
		return
	}
	t.ClearToolFeedbackMessage(chatID)
	if t.deleteFn != nil {
		_ = t.deleteFn(ctx, chatID, messageID)
	}
}

// FinalizeTracked performs the standard finalize-into-reply logic for channels
// whose edit function has the signature (ctx, chatID, messageID, content string) error.
// On edit failure the tracked entry is re-recorded so the caller can retry.
func (t *ToolFeedbackTracker) FinalizeTracked(
	ctx context.Context,
	chatID, content string,
	editFn func(context.Context, string, string, string) error,
) ([]string, bool) {
	msgID, baseContent, ok := t.TakeToolFeedbackMessage(chatID)
	if !ok || editFn == nil {
		return nil, false
	}
	if err := editFn(ctx, chatID, msgID, content); err != nil {
		t.RecordToolFeedbackMessage(chatID, msgID, baseContent)
		return nil, false
	}
	return []string{msgID}, true
}
