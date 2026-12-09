package onebot

import (
	"context"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/channels"
)

func TestOneBotReactionEmojiIDs(t *testing.T) {
	if got := oneBotReactionEmojiIDs[channels.ReactionEmojiThumbsUp]; got != oneBotAckReactionID {
		t.Fatalf("thumbs up ID = %d, want %d", got, oneBotAckReactionID)
	}
	if len(oneBotReactionEmojiIDs) != 1 {
		t.Fatalf("expected only the verified acknowledgment reaction, got %d mappings", len(oneBotReactionEmojiIDs))
	}
}

func TestReactToMessageWithEmoji_Unsupported(t *testing.T) {
	ch := &OneBotChannel{}
	_, err := ch.ReactToMessageWithEmoji(
		context.Background(), "group:123", "456", channels.ReactionEmojiHeart,
	)
	if err == nil {
		t.Fatal("expected error for unsupported emoji")
	}
}

func TestReactToMessageWithEmoji_PrivateChatIsNoop(t *testing.T) {
	ch := &OneBotChannel{}
	undo, err := ch.ReactToMessageWithEmoji(
		context.Background(), "private:123", "456", channels.ReactionEmojiThumbsUp,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if undo == nil {
		t.Fatal("expected a no-op undo function")
	}
	undo()
}
