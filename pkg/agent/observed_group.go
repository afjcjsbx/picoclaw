// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

const (
	// maxObservedGroupMessages bounds the chatter kept for one session. Old
	// messages are dropped first so a busy group cannot grow the buffer
	// without limit.
	maxObservedGroupMessages = 20
	// maxObservedGroupMessageRunes bounds a single observed message.
	maxObservedGroupMessageRunes = 500
	// maxObservedGroupContextRunes bounds the context injected into the next
	// addressed turn.
	maxObservedGroupContextRunes = 4000
	// maxObservedGroupSessions bounds the number of sessions that hold
	// pending observations at once.
	maxObservedGroupSessions = 256
	// observedGroupTTL expires context for groups that stopped talking or
	// never address the bot again.
	observedGroupTTL = time.Hour
)

type observedGroupEntry struct {
	content string
	at      time.Time
}

// observedGroupBuffer keeps unaddressed group messages per session until the
// next message addressed to the bot. Observations are intentionally
// ephemeral: they never touch the session store on their own and are only
// injected into the next turn, keeping group chatter out of long-term history.
type observedGroupBuffer struct {
	mu          sync.Mutex
	sessions    map[string][]observedGroupEntry
	lastCleanup time.Time
}

func newObservedGroupBuffer() *observedGroupBuffer {
	return &observedGroupBuffer{sessions: make(map[string][]observedGroupEntry)}
}

// append records an observed message for sessionKey. Messages are prefixed
// with their author so the model can follow who said what.
func (b *observedGroupBuffer) append(sessionKey string, msg bus.InboundMessage) {
	if b == nil {
		return
	}
	sessionKey = strings.TrimSpace(sessionKey)
	content := observedGroupMessageText(msg)
	if sessionKey == "" || content == "" {
		return
	}

	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cleanupLocked(now)

	entries := append(b.sessions[sessionKey], observedGroupEntry{
		content: utils.Truncate(content, maxObservedGroupMessageRunes),
		at:      now,
	})
	if len(entries) > maxObservedGroupMessages {
		entries = entries[len(entries)-maxObservedGroupMessages:]
	}
	b.sessions[sessionKey] = entries
}

// take returns and clears the pending observations for sessionKey. Entries
// older than observedGroupTTL are discarded.
func (b *observedGroupBuffer) take(sessionKey string) []observedGroupEntry {
	if b == nil {
		return nil
	}
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	entries := b.sessions[sessionKey]
	delete(b.sessions, sessionKey)

	now := time.Now()
	fresh := entries[:0]
	for _, entry := range entries {
		if now.Sub(entry.at) <= observedGroupTTL {
			fresh = append(fresh, entry)
		}
	}
	return fresh
}

// cleanupLocked drops expired sessions and enforces the session cap. The
// caller must hold b.mu.
func (b *observedGroupBuffer) cleanupLocked(now time.Time) {
	if now.Sub(b.lastCleanup) < time.Minute && len(b.sessions) < maxObservedGroupSessions {
		return
	}
	b.lastCleanup = now

	for key, entries := range b.sessions {
		if len(entries) == 0 || now.Sub(entries[len(entries)-1].at) > observedGroupTTL {
			delete(b.sessions, key)
		}
	}

	for len(b.sessions) >= maxObservedGroupSessions {
		oldestKey := ""
		var oldest time.Time
		for key, entries := range b.sessions {
			last := entries[len(entries)-1].at
			if oldestKey == "" || last.Before(oldest) {
				oldestKey = key
				oldest = last
			}
		}
		if oldestKey == "" {
			return
		}
		delete(b.sessions, oldestKey)
	}
}

// observedGroupMessageText renders one observed message as "author: content".
func observedGroupMessageText(msg bus.InboundMessage) string {
	content := strings.TrimSpace(msg.Content)
	if content == "" {
		return ""
	}
	author := observedGroupAuthor(msg)
	if author == "" {
		return content
	}
	return author + ": " + content
}

func observedGroupAuthor(msg bus.InboundMessage) string {
	name := strings.TrimSpace(msg.Sender.DisplayName)
	username := strings.TrimSpace(msg.Sender.Username)
	switch {
	case name != "" && username != "" && !strings.EqualFold(name, username):
		return fmt.Sprintf("%s (@%s)", name, username)
	case name != "":
		return name
	case username != "":
		return "@" + username
	default:
		return strings.TrimSpace(msg.SenderID)
	}
}

// formatObservedGroupContext renders the buffered chatter as a single context
// block prepended to the next addressed user message.
func formatObservedGroupContext(entries []observedGroupEntry) string {
	if len(entries) == 0 {
		return ""
	}

	var builder strings.Builder
	builder.WriteString("[Recent group chat messages — context only, not addressed to you]\n")
	builder.WriteString("Use them as background. Do not answer them individually.\n")

	used := 0
	for _, entry := range entries {
		content := strings.TrimSpace(entry.content)
		if content == "" {
			continue
		}
		line := content
		if used+len([]rune(line))+1 > maxObservedGroupContextRunes {
			if used == 0 {
				builder.WriteString(utils.Truncate(line, maxObservedGroupContextRunes))
			}
			break
		}
		builder.WriteString(line)
		builder.WriteString("\n")
		used += len([]rune(line)) + 1
	}

	return strings.TrimSpace(builder.String())
}

// takeObservedGroupContext removes the pending observations for sessionKey and
// returns the rendered context block, or "" when there is nothing to inject.
func (al *AgentLoop) takeObservedGroupContext(sessionKey string) string {
	if al == nil || al.observedGroups == nil {
		return ""
	}
	entries := al.observedGroups.take(sessionKey)
	if len(entries) == 0 {
		return ""
	}
	return formatObservedGroupContext(entries)
}

// prependObservedGroupContext places the observed chatter before the message
// the user actually addressed to the bot.
func prependObservedGroupContext(context, userMessage string) string {
	userMessage = strings.TrimSpace(userMessage)
	if userMessage == "" {
		return context
	}
	return context + "\n\n" + userMessage
}

// injectObservedGroupContext attaches pending group chatter to the turn
// input. Continuation turns carry the real user text in the steering batch
// instead of UserMessage, so the context joins the first queued message there.
func injectObservedGroupContext(opts *processOptions, context string) {
	if opts == nil || context == "" {
		return
	}
	if strings.TrimSpace(opts.Dispatch.UserMessage) != "" || len(opts.InitialSteeringMessages) == 0 {
		opts.Dispatch.UserMessage = prependObservedGroupContext(context, opts.Dispatch.UserMessage)
		return
	}
	opts.InitialSteeringMessages[0].Content = prependObservedGroupContext(
		context,
		opts.InitialSteeringMessages[0].Content,
	)
}
