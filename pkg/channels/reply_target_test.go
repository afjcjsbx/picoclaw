package channels

import "testing"

func TestReplyTargetForChunk(t *testing.T) {
	if got := ReplyTargetForChunk("42", 0); got != "42" {
		t.Fatalf("first chunk reply target = %q, want %q", got, "42")
	}
	if got := ReplyTargetForChunk("42", 1); got != "" {
		t.Fatalf("second chunk reply target = %q, want empty", got)
	}
}
