// Package constants provides shared constants across the codebase.
package constants

import "strings"

// internalChannels defines channels that are used for internal communication
// and should not be exposed to external users or recorded as last active channel.
var internalChannels = map[string]struct{}{
	"cli":      {},
	"system":   {},
	"subagent": {},
}

// IsInternalChannel returns true if the channel is an internal channel.
func IsInternalChannel(channel string) bool {
	_, found := internalChannels[channel]
	return found
}

// SessionListed reports whether the session identified by channel and chatID
// matches one of the allowed entries: "*" for any session, "<channel>" for
// every chat of a channel, or "<channel>:<chat_id>" for a single chat.
func SessionListed(channel, chatID string, allowed []string) bool {
	if channel == "" {
		return false
	}

	session := channel
	if chatID != "" {
		session = channel + ":" + chatID
	}

	for _, entry := range allowed {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if entry == "*" || entry == channel || entry == session {
			return true
		}
	}

	return false
}
