package channels_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sipeed/picoclaw/pkg/channels"
)

func TestToolFeedbackTracker_RecordAndCurrent(t *testing.T) {
	tr := channels.NewToolFeedbackTracker(channels.NewToolFeedbackAnimator(nil), nil)

	if _, ok := tr.CurrentToolFeedbackMessage("chat-1"); ok {
		t.Fatal("expected no tracked message before recording")
	}

	tr.RecordToolFeedbackMessage("chat-1", "msg-1", "🔧 `read_file`")

	msgID, ok := tr.CurrentToolFeedbackMessage("chat-1")
	if !ok || msgID != "msg-1" {
		t.Fatalf("CurrentToolFeedbackMessage() = %q, %v; want msg-1, true", msgID, ok)
	}
}

func TestToolFeedbackTracker_ClearRemovesTracked(t *testing.T) {
	tr := channels.NewToolFeedbackTracker(channels.NewToolFeedbackAnimator(nil), nil)
	tr.RecordToolFeedbackMessage("chat-1", "msg-1", "🔧 `read_file`")

	tr.ClearToolFeedbackMessage("chat-1")

	if _, ok := tr.CurrentToolFeedbackMessage("chat-1"); ok {
		t.Fatal("expected tracked message to be cleared")
	}
}

func TestToolFeedbackTracker_DismissCallsDeleteFn(t *testing.T) {
	var deletedChatID, deletedMsgID string
	deleteFn := func(_ context.Context, chatID, msgID string) error {
		deletedChatID = chatID
		deletedMsgID = msgID
		return nil
	}

	tr := channels.NewToolFeedbackTracker(channels.NewToolFeedbackAnimator(nil), deleteFn)
	tr.RecordToolFeedbackMessage("chat-1", "msg-1", "🔧 `read_file`")

	tr.DismissToolFeedbackMessage(context.Background(), "chat-1")

	if deletedChatID != "chat-1" || deletedMsgID != "msg-1" {
		t.Fatalf("unexpected delete target: chat=%q msg=%q", deletedChatID, deletedMsgID)
	}
	if _, ok := tr.CurrentToolFeedbackMessage("chat-1"); ok {
		t.Fatal("expected tracked message to be cleared after dismiss")
	}
}

func TestToolFeedbackTracker_DismissNilDeleteFnIsNoop(t *testing.T) {
	tr := channels.NewToolFeedbackTracker(channels.NewToolFeedbackAnimator(nil), nil)
	tr.RecordToolFeedbackMessage("chat-1", "msg-1", "content")

	// Should not panic; just clears the tracker without deleting
	tr.DismissToolFeedbackMessage(context.Background(), "chat-1")

	if _, ok := tr.CurrentToolFeedbackMessage("chat-1"); ok {
		t.Fatal("expected tracked message to be cleared")
	}
}

func TestToolFeedbackTracker_FinalizeTracked_Success(t *testing.T) {
	tr := channels.NewToolFeedbackTracker(channels.NewToolFeedbackAnimator(nil), nil)
	tr.RecordToolFeedbackMessage("chat-1", "msg-1", "🔧 `read_file`")

	var editedContent string
	editFn := func(_ context.Context, _, _, content string) error {
		editedContent = content
		return nil
	}

	ids, ok := tr.FinalizeTracked(context.Background(), "chat-1", "final reply", editFn)
	if !ok {
		t.Fatal("FinalizeTracked() should return true on success")
	}
	if len(ids) != 1 || ids[0] != "msg-1" {
		t.Fatalf("FinalizeTracked() ids = %v, want [msg-1]", ids)
	}
	if editedContent != "final reply" {
		t.Fatalf("FinalizeTracked() edited content = %q, want %q", editedContent, "final reply")
	}
	if _, ok := tr.CurrentToolFeedbackMessage("chat-1"); ok {
		t.Fatal("expected tracked message to be consumed after FinalizeTracked")
	}
}

func TestToolFeedbackTracker_FinalizeTracked_EditFailureRestoresTracked(t *testing.T) {
	tr := channels.NewToolFeedbackTracker(channels.NewToolFeedbackAnimator(nil), nil)
	tr.RecordToolFeedbackMessage("chat-1", "msg-1", "🔧 `read_file`")

	editFn := func(_ context.Context, _, _, _ string) error {
		return errors.New("network error")
	}

	ids, ok := tr.FinalizeTracked(context.Background(), "chat-1", "final reply", editFn)
	if ok || ids != nil {
		t.Fatal("FinalizeTracked() should return false on edit failure")
	}
	msgID, tracked := tr.CurrentToolFeedbackMessage("chat-1")
	if !tracked || msgID != "msg-1" {
		t.Fatal("expected tracked message to be restored after edit failure")
	}
}

func TestToolFeedbackTracker_FinalizeTracked_DoesNotRestoreAfterClear(t *testing.T) {
	editStarted := make(chan struct{})
	releaseEdit := make(chan struct{})
	tr := channels.NewToolFeedbackTracker(channels.NewToolFeedbackAnimator(nil), nil)
	tr.RecordToolFeedbackMessage("chat-1", "msg-1", "🔧 `read_file`")

	finalizeDone := make(chan bool)
	go func() {
		_, ok := tr.FinalizeTracked(
			context.Background(),
			"chat-1",
			"final reply",
			func(context.Context, string, string, string) error {
				close(editStarted)
				<-releaseEdit
				return errors.New("network error")
			},
		)
		finalizeDone <- ok
	}()

	<-editStarted
	tr.ClearToolFeedbackMessage("chat-1")
	close(releaseEdit)

	if ok := <-finalizeDone; ok {
		t.Fatal("FinalizeTracked() = true after clear, want false")
	}
	if msgID, tracked := tr.CurrentToolFeedbackMessage("chat-1"); tracked {
		t.Fatalf("stale finalization restored message %q after clear", msgID)
	}
}

func TestToolFeedbackTracker_FinalizeTracked_StopsTrackingBeforeEdit(t *testing.T) {
	tr := channels.NewToolFeedbackTracker(channels.NewToolFeedbackAnimator(nil), nil)
	tr.RecordToolFeedbackMessage("chat-1", "msg-1", "🔧 `read_file`")

	msgIDs, ok := tr.FinalizeTracked(
		context.Background(),
		"chat-1",
		"final",
		func(_ context.Context, chatID, _, _ string) error {
			if _, still := tr.CurrentToolFeedbackMessage(chatID); still {
				t.Fatal("expected tracking stopped before edit fn is called")
			}
			return nil
		},
	)
	if !ok || len(msgIDs) != 1 {
		t.Fatalf("FinalizeTracked() = %v, %v; want [msg-1], true", msgIDs, ok)
	}
}

func TestToolFeedbackTracker_NilProgress_IsNoop(t *testing.T) {
	var tr channels.ToolFeedbackTracker // zero value, Progress == nil

	tr.RecordToolFeedbackMessage("chat-1", "msg-1", "content")
	tr.ClearToolFeedbackMessage("chat-1")
	tr.DismissToolFeedbackMessage(context.Background(), "chat-1")

	if _, ok := tr.CurrentToolFeedbackMessage("chat-1"); ok {
		t.Fatal("unexpected tracked message on nil Progress tracker")
	}
	if _, _, ok := tr.TakeToolFeedbackMessage("chat-1"); ok {
		t.Fatal("unexpected take result on nil Progress tracker")
	}
	ids, handled := tr.FinalizeTracked(
		context.Background(),
		"chat-1",
		"x",
		func(_ context.Context, _, _, _ string) error { return nil },
	)
	if handled || ids != nil {
		t.Fatal("FinalizeTracked on nil Progress should return nil, false")
	}
}
