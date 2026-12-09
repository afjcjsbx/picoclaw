package feishu

import (
	"context"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/channels"
)

func TestFeishuReactionEmojiTypesCoverCanonicalSet(t *testing.T) {
	for _, emoji := range channels.SupportedReactionEmojis() {
		if feishuReactionEmojiTypes[emoji] == "" {
			t.Errorf("missing Feishu emoji_type for %s", emoji)
		}
	}
}

func TestFeishuReactionEmojiTypes(t *testing.T) {
	want := map[channels.ReactionEmoji]string{
		channels.ReactionEmojiThumbsUp: "THUMBSUP",
		channels.ReactionEmojiHeart:    "HEART",
		channels.ReactionEmojiLaugh:    "LOL",
		channels.ReactionEmojiParty:    "PARTY",
		channels.ReactionEmojiEyes:     "GLANCE",
		channels.ReactionEmojiCheck:    "CheckMark",
		channels.ReactionEmojiCross:    "CrossMark",
		channels.ReactionEmojiPray:     "THANKS",
		channels.ReactionEmojiFire:     "Fire",
	}
	for emoji, wantType := range want {
		if got := feishuReactionEmojiTypes[emoji]; got != wantType {
			t.Errorf("%s: got %q, want %q", emoji, got, wantType)
		}
	}
}

func TestReactToMessageWithEmoji_Unsupported(t *testing.T) {
	ch := &FeishuChannel{}
	_, err := ch.ReactToMessageWithEmoji(
		context.Background(), "", "", channels.ReactionEmoji("🚀"),
	)
	if err == nil {
		t.Fatal("expected error for unsupported emoji")
	}
}
