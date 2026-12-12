// PicoClaw - Ultra-lightweight personal AI agent

package constants

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SilentReplyMarker is the sentinel a group-chat turn returns to suppress
// delivery of the reply. The turn itself is still stored in session history:
// only the outbound message is dropped.
const SilentReplyMarker = "[SILENT]"

// silentReplyMarkerMaxRunes bounds a response that may still be a marker. A
// longer response is prose, even when it starts or ends with one.
const silentReplyMarkerMaxRunes = 64

// silentReplyMarkers are the whole-response tokens treated as intentional
// silence in group chats. Models sometimes translate the marker instead of
// emitting it literally, so the Chinese renderings are accepted too.
var silentReplyMarkers = map[string]struct{}{
	"[SILENT]": {},
	"SILENT":   {},
	"NO_REPLY": {},
	"NO REPLY": {},
	"[静默]":     {},
	"静默":       {},
	"[沉默]":     {},
	"沉默":       {},
}

var (
	bracketOpenPaddingRe  = regexp.MustCompile(`\[\s+`)
	bracketClosePaddingRe = regexp.MustCompile(`\s+\]`)
)

// IsSilentReply reports whether text is exactly an intentional-silence marker.
//
// The whole response must be the marker: whitespace, case, invisible format
// characters, markdown code wrapping, edge punctuation and padding inside the
// brackets are ignored. Prose that merely mentions the marker is not silence.
// An empty response is not silence either; that is the empty-response failure
// path and must stay visible.
func IsSilentReply(text string) bool {
	for _, candidate := range silentReplyCandidates(text) {
		if _, ok := silentReplyMarkers[candidate]; ok {
			return true
		}
	}
	return false
}

// SilentReplySupported reports whether channel and chatType identify a
// conversation kind where a bare silence marker suppresses delivery. Channels
// can also opt in explicitly with InboundContext.AllowSilentReply; this helper
// covers contexts built without the channel opt-in (continuations, tests).
func SilentReplySupported(channel, chatType string) bool {
	chatType = strings.ToLower(strings.TrimSpace(chatType))
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "telegram":
		return chatType == "group"
	case "discord":
		switch chatType {
		case "group", "channel", "guild", "server":
			return true
		}
	}
	return false
}

// IsPartialSilentReply reports whether a streaming buffer could still resolve
// to an intentional-silence marker. The streaming publisher holds these
// buffers back so a raw marker never flashes in the chat before delivery is
// suppressed.
func IsPartialSilentReply(text string) bool {
	for _, candidate := range silentReplyCandidates(text) {
		if candidate == "" {
			continue
		}
		for marker := range silentReplyMarkers {
			if strings.HasPrefix(marker, candidate) {
				return true
			}
		}
	}
	return false
}

// StripTrailingSilentReply removes a silence marker that closes a real reply on
// its own line. "Here is the answer.\n\n[SILENT]" delivers "Here is the
// answer.". A bare marker is returned unchanged: that is the silence verdict,
// decided by IsSilentReply. A marker inside a line is prose and stays.
func StripTrailingSilentReply(text string) string {
	trimmed := strings.TrimRight(text, " \t\r\n")
	lastNewline := strings.LastIndexByte(trimmed, '\n')
	if lastNewline < 0 {
		return text
	}
	head := strings.TrimRight(trimmed[:lastNewline], " \t\r\n")
	tail := strings.TrimSpace(trimmed[lastNewline+1:])
	if head == "" || !IsSilentReply(tail) {
		return text
	}
	return head
}

// silentReplyCandidates returns the canonical forms of a marker-sized
// response. It returns nil when the response is too long or empty.
func silentReplyCandidates(text string) []string {
	trimmed := strings.TrimSpace(stripFormatCharacters(text))
	if trimmed == "" || utf8.RuneCountInString(trimmed) > silentReplyMarkerMaxRunes {
		return nil
	}

	forms := []string{trimmed}
	if unwrapped := stripSilentCodeWrap(trimmed); unwrapped != trimmed {
		forms = append(forms, unwrapped)
	}
	if depunctuated := stripSilentEdgePunctuation(trimmed); depunctuated != trimmed {
		forms = append(forms, depunctuated)
		if unwrapped := stripSilentCodeWrap(depunctuated); unwrapped != depunctuated {
			forms = append(forms, unwrapped)
		}
	}

	candidates := make([]string, 0, len(forms))
	for _, form := range forms {
		candidates = append(candidates, canonicalSilentReplyCandidate(form))
	}
	return candidates
}

func canonicalSilentReplyCandidate(text string) string {
	text = stripFormatCharacters(text)
	text = strings.ToUpper(strings.TrimSpace(text))
	text = strings.Join(strings.Fields(text), " ")
	return stripBracketPadding(text)
}

// stripFormatCharacters drops Unicode format characters (category Cf):
// zero-width spaces and joiners, BOM, bidi marks. Models occasionally paste
// them into the marker, which would otherwise reach the chat verbatim.
func stripFormatCharacters(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, text)
}

// stripBracketPadding drops whitespace hugging the inside of square brackets:
// "[ SILENT ]" -> "[SILENT]". Whitespace after the closing bracket and any
// prose around the marker are untouched.
func stripBracketPadding(text string) string {
	text = bracketOpenPaddingRe.ReplaceAllString(text, "[")
	return bracketClosePaddingRe.ReplaceAllString(text, "]")
}

func isSilentEdgePunctuation(r rune) bool {
	// Square brackets stay structural so a malformed "[SILENT" cannot turn
	// into the bare "SILENT" marker.
	return r != '[' && r != ']' && unicode.IsPunct(r)
}

func stripSilentEdgePunctuation(text string) string {
	start, end := 0, len(text)
	for start < end {
		r, size := utf8.DecodeRuneInString(text[start:])
		if !isSilentEdgePunctuation(r) {
			break
		}
		start += size
	}
	for end > start {
		r, size := utf8.DecodeLastRuneInString(text[:end])
		if !isSilentEdgePunctuation(r) {
			break
		}
		end -= size
	}
	return strings.TrimSpace(text[start:end])
}

// stripSilentCodeWrap peels a whole-value markdown code fence, then symmetric
// inline backtick runs: "`[SILENT]`" -> "[SILENT]".
func stripSilentCodeWrap(text string) string {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "```") && strings.HasSuffix(trimmed, "```") && len(trimmed) >= 6 {
		inner := trimmed[3 : len(trimmed)-3]
		if idx := strings.IndexByte(inner, '\n'); idx >= 0 {
			inner = inner[idx+1:]
		}
		trimmed = strings.TrimSpace(inner)
	}
	for len(trimmed) >= 2 && trimmed[0] == '`' && trimmed[len(trimmed)-1] == '`' {
		trimmed = strings.TrimSpace(strings.Trim(trimmed, "`"))
	}
	return trimmed
}
