package slack

import (
	"context"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/channels"
)

func TestSlackReactionNamesCoverCanonicalSet(t *testing.T) {
	for _, emoji := range channels.SupportedReactionEmojis() {
		if slackReactionNames[emoji] == "" {
			t.Errorf("missing Slack reaction name for %s", emoji)
		}
	}
}

func TestReactToMessageWithEmoji_Unsupported(t *testing.T) {
	ch := &SlackChannel{}
	_, err := ch.ReactToMessageWithEmoji(
		context.Background(), "", "", channels.ReactionEmoji("🚀"),
	)
	if err == nil {
		t.Fatal("expected error for unsupported emoji")
	}
}
