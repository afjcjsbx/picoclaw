package channels

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestFormatAnimatedToolFeedbackContent(t *testing.T) {
	got := formatAnimatedToolFeedbackContent("🔧 `read_file`\nReading config file", "running..")
	want := "🔧 `read_filerunning..`\nReading config file"
	if got != want {
		t.Fatalf("formatAnimatedToolFeedbackContent() = %q, want %q", got, want)
	}
}

func TestInitialAnimatedToolFeedbackContent(t *testing.T) {
	got := InitialAnimatedToolFeedbackContent("🔧 `exec`\nRunning command")
	want := "🔧 `exec`\nRunning command"
	if got != want {
		t.Fatalf("InitialAnimatedToolFeedbackContent() = %q, want %q", got, want)
	}
}

func TestFormatAnimatedToolFeedbackContent_WithoutCodeSpan(t *testing.T) {
	got := formatAnimatedToolFeedbackContent("hello", "running..")
	want := "hellorunning.."
	if got != want {
		t.Fatalf("formatAnimatedToolFeedbackContent() without code span = %q, want %q", got, want)
	}
}

func TestToolFeedbackAnimator_RecordCurrentAndClear(t *testing.T) {
	animator := NewToolFeedbackAnimator(nil)
	animator.Record("chat-1", "msg-1", "🔧 `read_file`")

	msgID, ok := animator.Current("chat-1")
	if !ok || msgID != "msg-1" {
		t.Fatalf("Current() = (%q, %v), want (msg-1, true)", msgID, ok)
	}

	animator.Clear("chat-1")

	msgID, ok = animator.Current("chat-1")
	if ok || msgID != "" {
		t.Fatalf("Current() after Clear = (%q, %v), want (\"\", false)", msgID, ok)
	}
}

func TestToolFeedbackAnimator_TakeStopsTrackingAndReturnsState(t *testing.T) {
	animator := NewToolFeedbackAnimator(nil)
	animator.Record("chat-1", "msg-1", "🔧 `read_file`\nChecking config")

	msgID, baseContent, ok := animator.Take("chat-1")
	if !ok {
		t.Fatal("Take() = not found, want tracked message")
	}
	if msgID != "msg-1" {
		t.Fatalf("Take() msgID = %q, want msg-1", msgID)
	}
	if baseContent != "🔧 `read_file`\nChecking config" {
		t.Fatalf("Take() baseContent = %q", baseContent)
	}
	if _, ok := animator.Current("chat-1"); ok {
		t.Fatal("expected tracked message to be removed after Take()")
	}
}

func TestToolFeedbackAnimator_UpdateStopsTrackingBeforeEdit(t *testing.T) {
	var animator *ToolFeedbackAnimator
	animator = NewToolFeedbackAnimator(func(_ context.Context, chatID, messageID, content string) error {
		if _, ok := animator.Current(chatID); ok {
			t.Fatal("expected tracked tool feedback to be stopped before edit")
		}
		if messageID != "msg-1" {
			t.Fatalf("messageID = %q, want msg-1", messageID)
		}
		if content != "🔧 `write_file`\nUpdating config" {
			t.Fatalf("content = %q, want updated animated content", content)
		}
		return nil
	})
	defer animator.StopAll()

	animator.Record("chat-1", "msg-1", "🔧 `read_file`\nChecking config")

	msgID, handled, err := animator.Update(context.Background(), "chat-1", "🔧 `write_file`\nUpdating config")
	if err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	if !handled {
		t.Fatal("Update() handled = false, want true")
	}
	if msgID != "msg-1" {
		t.Fatalf("Update() msgID = %q, want msg-1", msgID)
	}
}

func TestToolFeedbackAnimator_UpdateFailureRestoresTracking(t *testing.T) {
	editErr := errors.New("edit failed")
	animator := NewToolFeedbackAnimator(func(context.Context, string, string, string) error {
		return editErr
	})
	defer animator.StopAll()

	animator.Record("chat-1", "msg-1", "🔧 `read_file`\nChecking config")

	msgID, handled, err := animator.Update(context.Background(), "chat-1", "🔧 `write_file`\nUpdating config")
	if !handled {
		t.Fatal("Update() handled = false, want true")
	}
	if !errors.Is(err, editErr) {
		t.Fatalf("Update() error = %v, want editErr", err)
	}
	if msgID != "" {
		t.Fatalf("Update() msgID = %q, want empty on failed edit", msgID)
	}
	if currentID, ok := animator.Current("chat-1"); !ok || currentID != "msg-1" {
		t.Fatalf("Current() after failed Update = (%q, %v), want (msg-1, true)", currentID, ok)
	}
}

func TestToolFeedbackAnimator_TakeRejectsStaleEntry(t *testing.T) {
	animator := NewToolFeedbackAnimator(nil)
	animator.Record("chat-stale", "msg-old", "🔧 `exec`")

	// Age the tracked card past the reuse window: a leftover notice from an
	// earlier turn must never be edited into a later reply.
	animator.mu.Lock()
	if entry, ok := animator.entries["chat-stale"]; ok {
		entry.createdAt = time.Now().Add(-maxTrackedToolFeedbackAge - time.Second)
	}
	animator.mu.Unlock()

	if msgID, _, ok := animator.Take("chat-stale"); ok {
		t.Fatalf("Take() returned stale card %q, want rejected", msgID)
	}
	if _, ok := animator.Current("chat-stale"); ok {
		t.Fatal("stale entry should be detached after Take")
	}
}

func waitForAnimationEdits(t *testing.T, edits *atomic.Int32) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for edits.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("animation made no edits")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestToolFeedbackAnimator_StopsAfterMaximumDuration(t *testing.T) {
	var edits atomic.Int32
	animator := NewToolFeedbackAnimator(func(context.Context, string, string, string) error {
		edits.Add(1)
		return nil
	})
	animator.animationInterval = 5 * time.Millisecond
	animator.maxDuration = 30 * time.Millisecond
	defer animator.StopAll()

	animator.Record("chat-1", "msg-1", "🔧 `read_file`\nChecking config")
	waitForAnimationEdits(t, &edits)

	time.Sleep(animator.maxDuration + 3*animator.animationInterval)
	editsAtStop := edits.Load()
	time.Sleep(2 * animator.animationInterval)
	if got := edits.Load(); got != editsAtStop {
		t.Fatalf("animation made %d edits after maximum duration, want 0", got-editsAtStop)
	}
	if currentID, ok := animator.Current("chat-1"); !ok || currentID != "msg-1" {
		t.Fatalf("Current() after animation expiry = (%q, %v), want (msg-1, true)", currentID, ok)
	}
}

func TestToolFeedbackAnimator_UpdateFailureAfterClearDoesNotRestore(t *testing.T) {
	editStarted := make(chan struct{})
	releaseEdit := make(chan struct{})
	animator := NewToolFeedbackAnimator(func(context.Context, string, string, string) error {
		close(editStarted)
		<-releaseEdit
		return errors.New("edit failed")
	})
	defer animator.StopAll()

	animator.Record("chat-1", "msg-1", "🔧 `read_file`\nChecking config")

	updateDone := make(chan error)
	go func() {
		_, _, err := animator.Update(context.Background(), "chat-1", "🔧 `write_file`\nUpdating config")
		updateDone <- err
	}()

	<-editStarted
	animator.Clear("chat-1")
	close(releaseEdit)

	if err := <-updateDone; err == nil {
		t.Fatal("Update() error = nil, want edit failure")
	}
	if msgID, ok := animator.Current("chat-1"); ok {
		t.Fatalf("Current() after stale Update failure = (%q, true), want no tracked message", msgID)
	}
}

func TestToolFeedbackAnimator_StaleUpdateDoesNotReplaceNewerRecord(t *testing.T) {
	editStarted := make(chan struct{})
	releaseEdit := make(chan struct{})
	animator := NewToolFeedbackAnimator(func(context.Context, string, string, string) error {
		close(editStarted)
		<-releaseEdit
		return nil
	})
	defer animator.StopAll()

	animator.Record("chat-1", "msg-1", "🔧 `read_file`\nChecking config")

	updateDone := make(chan struct{})
	go func() {
		defer close(updateDone)
		_, _, _ = animator.Update(context.Background(), "chat-1", "🔧 `write_file`\nUpdating config")
	}()

	<-editStarted
	animator.Record("chat-1", "msg-2", "🔧 `exec`\nRunning")
	close(releaseEdit)
	<-updateDone

	msgID, ok := animator.Current("chat-1")
	if !ok || msgID != "msg-2" {
		t.Fatalf("Current() after stale Update = (%q, %v), want (msg-2, true)", msgID, ok)
	}
}

func TestToolFeedbackAnimator_ClearCancelsInFlightEdit(t *testing.T) {
	started := make(chan struct{})
	canceled := make(chan struct{})
	var startOnce sync.Once

	animator := NewToolFeedbackAnimator(func(ctx context.Context, _, _, _ string) error {
		startOnce.Do(func() { close(started) })
		<-ctx.Done()
		close(canceled)
		return ctx.Err()
	})
	animator.animationInterval = time.Millisecond
	defer animator.StopAll()

	animator.Record("chat-1", "msg-1", "🔧 `read_file`\nChecking config")
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("animation edit did not start")
	}

	clearDone := make(chan struct{})
	go func() {
		animator.Clear("chat-1")
		close(clearDone)
	}()

	select {
	case <-clearDone:
	case <-time.After(time.Second):
		t.Fatal("Clear() blocked waiting for the in-flight edit")
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("Clear() did not cancel the in-flight edit context")
	}
}

func TestToolFeedbackAnimator_StopsAfterEditFailure(t *testing.T) {
	var edits atomic.Int32
	animator := NewToolFeedbackAnimator(func(context.Context, string, string, string) error {
		edits.Add(1)
		return errors.New("edit failed")
	})
	animator.animationInterval = 5 * time.Millisecond
	animator.maxDuration = time.Second
	defer animator.StopAll()

	animator.Record("chat-1", "msg-1", "🔧 `read_file`\nChecking config")
	waitForAnimationEdits(t, &edits)

	time.Sleep(2 * animator.animationInterval)
	if got := edits.Load(); got != 1 {
		t.Fatalf("animation made %d edits after a failed edit, want 1", got)
	}
}
