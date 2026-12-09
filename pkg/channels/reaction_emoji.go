package channels

import "strings"

// ReactionEmoji is an emoji the reaction tool can ask a channel to add.
//
// The set is intentionally small: it only includes reactions that are useful
// in a chat and have a native equivalent on the supported channels. Each
// channel maps the canonical value to its own format (unicode, Slack emoji
// name, Feishu emoji_type, OneBot numeric ID).
type ReactionEmoji string

const (
	ReactionEmojiThumbsUp ReactionEmoji = "👍"
	ReactionEmojiHeart    ReactionEmoji = "❤️"
	ReactionEmojiLaugh    ReactionEmoji = "😂"
	ReactionEmojiParty    ReactionEmoji = "🎉"
	ReactionEmojiEyes     ReactionEmoji = "👀"
	ReactionEmojiCheck    ReactionEmoji = "✅"
	ReactionEmojiCross    ReactionEmoji = "❌"
	ReactionEmojiPray     ReactionEmoji = "🙏"
	ReactionEmojiFire     ReactionEmoji = "🔥"
)

var supportedReactionEmojis = []ReactionEmoji{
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

// reactionEmojiAliases accepts the canonical unicode values plus common
// shortcodes and names, so models trained on Slack-style reactions can use
// them too. Keys are lower-case and without surrounding colons.
var reactionEmojiAliases = map[string]ReactionEmoji{
	"👍":                ReactionEmojiThumbsUp,
	"thumbsup":         ReactionEmojiThumbsUp,
	"thumbs_up":        ReactionEmojiThumbsUp,
	"+1":               ReactionEmojiThumbsUp,
	"like":             ReactionEmojiThumbsUp,
	"❤":                ReactionEmojiHeart,
	"❤️":               ReactionEmojiHeart,
	"heart":            ReactionEmojiHeart,
	"love":             ReactionEmojiHeart,
	"😂":                ReactionEmojiLaugh,
	"joy":              ReactionEmojiLaugh,
	"laugh":            ReactionEmojiLaugh,
	"laughing":         ReactionEmojiLaugh,
	"🎉":                ReactionEmojiParty,
	"tada":             ReactionEmojiParty,
	"party":            ReactionEmojiParty,
	"celebrate":        ReactionEmojiParty,
	"👀":                ReactionEmojiEyes,
	"eyes":             ReactionEmojiEyes,
	"✅":                ReactionEmojiCheck,
	"check":            ReactionEmojiCheck,
	"checkmark":        ReactionEmojiCheck,
	"white_check_mark": ReactionEmojiCheck,
	"done":             ReactionEmojiCheck,
	"❌":                ReactionEmojiCross,
	"x":                ReactionEmojiCross,
	"cross":            ReactionEmojiCross,
	"crossmark":        ReactionEmojiCross,
	"no":               ReactionEmojiCross,
	"🙏":                ReactionEmojiPray,
	"pray":             ReactionEmojiPray,
	"thanks":           ReactionEmojiPray,
	"🔥":                ReactionEmojiFire,
	"fire":             ReactionEmojiFire,
}

// SupportedReactionEmojis returns the canonical emoji set in display order.
// The returned slice is a copy and can be modified by the caller.
func SupportedReactionEmojis() []ReactionEmoji {
	out := make([]ReactionEmoji, len(supportedReactionEmojis))
	copy(out, supportedReactionEmojis)
	return out
}

// NormalizeReactionEmoji maps a canonical emoji, a shortcode such as
// ":thumbsup:", or a common name to a supported ReactionEmoji. It returns
// false when the input is not supported.
func NormalizeReactionEmoji(raw string) (ReactionEmoji, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	key := strings.ToLower(strings.TrimSpace(strings.Trim(trimmed, ":")))
	emoji, ok := reactionEmojiAliases[key]
	return emoji, ok
}
