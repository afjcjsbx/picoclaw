package channels

import "testing"

func TestSupportedReactionEmojis(t *testing.T) {
	want := []ReactionEmoji{
		ReactionEmojiThumbsUp,
		ReactionEmojiHeart,
		ReactionEmojiLaugh,
		ReactionEmojiParty,
		ReactionEmojiEyes,
		ReactionEmojiCheck,
		ReactionEmojiCross,
		ReactionEmojiPray,
		ReactionEmojiFire,
	}
	got := SupportedReactionEmojis()
	if len(got) != len(want) {
		t.Fatalf("unexpected emoji count: got %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("emoji %d: got %q, want %q", i, got[i], want[i])
		}
	}
}

func TestSupportedReactionEmojisReturnsCopy(t *testing.T) {
	first := SupportedReactionEmojis()
	first[0] = "changed"
	second := SupportedReactionEmojis()
	if second[0] != ReactionEmojiThumbsUp {
		t.Fatalf("SupportedReactionEmojis leaked its backing slice: got %q", second[0])
	}
}

func TestNormalizeReactionEmoji(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		want   ReactionEmoji
		wantOK bool
	}{
		{name: "canonical thumbs up", input: "👍", want: ReactionEmojiThumbsUp, wantOK: true},
		{name: "canonical heart", input: "❤️", want: ReactionEmojiHeart, wantOK: true},
		{name: "heart without variation selector", input: "❤", want: ReactionEmojiHeart, wantOK: true},
		{name: "canonical laugh", input: "😂", want: ReactionEmojiLaugh, wantOK: true},
		{name: "canonical party", input: "🎉", want: ReactionEmojiParty, wantOK: true},
		{name: "canonical eyes", input: "👀", want: ReactionEmojiEyes, wantOK: true},
		{name: "canonical check", input: "✅", want: ReactionEmojiCheck, wantOK: true},
		{name: "canonical cross", input: "❌", want: ReactionEmojiCross, wantOK: true},
		{name: "canonical pray", input: "🙏", want: ReactionEmojiPray, wantOK: true},
		{name: "canonical fire", input: "🔥", want: ReactionEmojiFire, wantOK: true},
		{name: "shortcode", input: ":thumbsup:", want: ReactionEmojiThumbsUp, wantOK: true},
		{name: "shortcode with spaces", input: "  :fire:  ", want: ReactionEmojiFire, wantOK: true},
		{name: "shortcode with inner spaces", input: ": thumbsup :", want: ReactionEmojiThumbsUp, wantOK: true},
		{name: "name is case insensitive", input: "HEART", want: ReactionEmojiHeart, wantOK: true},
		{name: "slack check name", input: "white_check_mark", want: ReactionEmojiCheck, wantOK: true},
		{name: "empty", input: "", wantOK: false},
		{name: "whitespace", input: "   ", wantOK: false},
		{name: "unsupported", input: "🚀", wantOK: false},
		{name: "unknown name", input: "rocket", wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := NormalizeReactionEmoji(tt.input)
			if ok != tt.wantOK {
				t.Fatalf("NormalizeReactionEmoji(%q) ok = %v, want %v", tt.input, ok, tt.wantOK)
			}
			if got != tt.want {
				t.Fatalf("NormalizeReactionEmoji(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}
