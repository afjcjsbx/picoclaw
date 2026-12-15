package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/fileutil"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/usage"
)

const (
	tokenBudgetDayLayout           = "2006-01-02"
	defaultTokenBudgetSaveInterval = 30 * time.Second
)

// tokenBudgetState is the persisted shape of the daily token counters. Session
// counters are keyed by session key; sender counters are keyed by
// "channel:sender_id".
type tokenBudgetState struct {
	Day       string         `json:"day"`
	Sessions  map[string]int `json:"sessions,omitempty"`
	Senders   map[string]int `json:"senders,omitempty"`
	UpdatedAt time.Time      `json:"updated_at,omitempty"`
}

// tokenBudgetStatus is the snapshot used to decide whether a turn may start or
// an LLM call may proceed.
type tokenBudgetStatus struct {
	SessionUsed    int
	SessionLimit   int
	SenderUsed     int
	SenderLimit    int
	SessionBlocked bool
	SenderBlocked  bool
}

// TokenBudgetExceededPayload describes a blocked daily token budget. Scope is
// "session" or "sender".
type TokenBudgetExceededPayload struct {
	Scope       string `json:"scope"`
	UsedTokens  int    `json:"used_tokens"`
	LimitTokens int    `json:"limit_tokens"`
	Channel     string `json:"channel,omitempty"`
	SenderID    string `json:"sender_id,omitempty"`
}

// dailyTokenBudget tracks provider-reported token usage per session and per
// sender for the current local calendar day. Counters are persisted so a
// gateway restart does not reset the daily budget, with throttled writes to
// avoid wearing flash storage on every LLM call.
type dailyTokenBudget struct {
	mu sync.Mutex

	path         string
	now          func() time.Time
	saveInterval time.Duration

	state    tokenBudgetState
	dirty    bool
	lastSave time.Time
}

func newDailyTokenBudget(path string) *dailyTokenBudget {
	b := &dailyTokenBudget{
		path:         path,
		now:          time.Now,
		saveInterval: defaultTokenBudgetSaveInterval,
	}
	b.state = newTokenBudgetState(b.today())
	b.load()
	return b
}

func newTokenBudgetState(day string) tokenBudgetState {
	return tokenBudgetState{
		Day:      day,
		Sessions: make(map[string]int),
		Senders:  make(map[string]int),
	}
}

func (b *dailyTokenBudget) today() string {
	return b.now().Format(tokenBudgetDayLayout)
}

// load reads the persisted counters. A missing file, an unreadable file, or a
// counter file from a previous day leaves the tracker empty for today.
func (b *dailyTokenBudget) load() {
	if b == nil || b.path == "" {
		return
	}

	data, err := os.ReadFile(b.path)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.WarnCF("agent", "Failed to read daily token budget state", map[string]any{
				"path":  b.path,
				"error": err.Error(),
			})
		}
		return
	}

	var state tokenBudgetState
	if err := json.Unmarshal(data, &state); err != nil {
		logger.WarnCF("agent", "Failed to decode daily token budget state", map[string]any{
			"path":  b.path,
			"error": err.Error(),
		})
		return
	}
	if state.Day != b.today() {
		return
	}
	if state.Sessions == nil {
		state.Sessions = make(map[string]int)
	}
	if state.Senders == nil {
		state.Senders = make(map[string]int)
	}
	b.state = state
	b.lastSave = b.now()
}

// status returns the current usage and whether the configured limits are
// exhausted. A nil tracker never blocks.
func (b *dailyTokenBudget) status(
	sessionKey string,
	sessionLimit int,
	senderKey string,
	senderLimit int,
) tokenBudgetStatus {
	status := tokenBudgetStatus{
		SessionLimit: sessionLimit,
		SenderLimit:  senderLimit,
	}
	if b == nil {
		return status
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	b.rollLocked()
	if sessionLimit > 0 && sessionKey != "" {
		status.SessionUsed = b.state.Sessions[sessionKey]
		status.SessionBlocked = status.SessionUsed >= sessionLimit
	}
	if senderLimit > 0 && senderKey != "" {
		status.SenderUsed = b.state.Senders[senderKey]
		status.SenderBlocked = status.SenderUsed >= senderLimit
	}
	return status
}

// record adds one LLM call's tokens to the session and sender counters.
func (b *dailyTokenBudget) record(sessionKey, senderKey string, tokens int) {
	if b == nil || tokens <= 0 {
		return
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	b.rollLocked()
	if sessionKey != "" {
		b.state.Sessions[sessionKey] += tokens
	}
	if senderKey != "" {
		b.state.Senders[senderKey] += tokens
	}
	b.dirty = true
	b.saveIfDueLocked()
}

// Flush persists any pending counters. It is a no-op for a nil tracker.
func (b *dailyTokenBudget) Flush() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.dirty {
		b.saveLocked()
	}
}

// rollLocked resets counters when the local day changes. Callers hold b.mu.
func (b *dailyTokenBudget) rollLocked() {
	today := b.today()
	if b.state.Day == today {
		return
	}
	b.state = newTokenBudgetState(today)
	b.dirty = true
	b.saveLocked()
}

// saveIfDueLocked writes the state at most once per saveInterval. Callers hold
// b.mu.
func (b *dailyTokenBudget) saveIfDueLocked() {
	if b.path == "" || !b.dirty {
		return
	}
	now := b.now()
	if b.lastSave.IsZero() || now.Sub(b.lastSave) >= b.saveInterval {
		b.saveLocked()
	}
}

// saveLocked writes the counters atomically. Callers hold b.mu.
func (b *dailyTokenBudget) saveLocked() {
	if b.path == "" {
		b.dirty = false
		b.lastSave = b.now()
		return
	}

	b.state.UpdatedAt = b.now()
	data, err := json.MarshalIndent(b.state, "", "  ")
	if err != nil {
		logger.WarnCF("agent", "Failed to encode daily token budget state", map[string]any{
			"path":  b.path,
			"error": err.Error(),
		})
		return
	}
	if err := os.MkdirAll(filepath.Dir(b.path), 0o700); err != nil {
		logger.WarnCF("agent", "Failed to create daily token budget state directory", map[string]any{
			"path":  b.path,
			"error": err.Error(),
		})
		return
	}
	if err := fileutil.WriteFileAtomic(b.path, data, 0o600); err != nil {
		logger.WarnCF("agent", "Failed to save daily token budget state", map[string]any{
			"path":  b.path,
			"error": err.Error(),
		})
		return
	}
	b.dirty = false
	b.lastSave = b.now()
}

// tokenBudgetSenderKey identifies a sender across a channel. An empty sender
// cannot be enforced and produces an empty key.
func tokenBudgetSenderKey(channel, senderID string) string {
	channel = strings.TrimSpace(channel)
	senderID = strings.TrimSpace(senderID)
	if senderID == "" {
		return ""
	}
	if channel == "" {
		return senderID
	}
	return channel + ":" + senderID
}

// tokenBudgetIdentity returns the root turn's session and sender identity so
// sub-turn usage is charged to the conversation that requested it.
func (ts *turnState) tokenBudgetIdentity() (sessionKey, channel, senderID string) {
	if ts == nil {
		return "", "", ""
	}
	root := ts
	for root.parentTurnState != nil {
		root = root.parentTurnState
	}
	return root.sessionKey, root.opts.Dispatch.Channel(), root.opts.Dispatch.SenderID()
}

// tokenBudgetExempt reports whether the turn is an internal heartbeat run.
// Heartbeats have no user sender to charge and are bounded by their own
// configuration, so they neither consume nor get blocked by daily budgets.
// The exemption is explicit: NoHistory is also used by turn profiles and
// sub-turns and must not disable the budgets.
func (ts *turnState) tokenBudgetExempt() bool {
	root := ts
	for root != nil && root.parentTurnState != nil {
		root = root.parentTurnState
	}
	return root != nil && root.opts.TokenBudgetExempt
}

// tokenBudgetNotice renders the user-facing notice and the runtime-event
// payloads for every exhausted scope.
func tokenBudgetNotice(status tokenBudgetStatus, channel, senderID string) (string, []TokenBudgetExceededPayload) {
	var lines []string
	var payloads []TokenBudgetExceededPayload

	if status.SessionBlocked {
		lines = append(lines, fmt.Sprintf(
			"Daily token budget for this conversation reached: %s / %s tokens. It resets at local midnight.",
			usage.FormatTokens(status.SessionUsed),
			usage.FormatTokens(status.SessionLimit),
		))
		payloads = append(payloads, TokenBudgetExceededPayload{
			Scope:       "session",
			UsedTokens:  status.SessionUsed,
			LimitTokens: status.SessionLimit,
			Channel:     channel,
			SenderID:    senderID,
		})
	}

	if status.SenderBlocked {
		label := "this channel"
		if channel != "" {
			label = channel
		}
		lines = append(lines, fmt.Sprintf(
			"Daily token budget for this sender on %s reached: %s / %s tokens. It resets at local midnight.",
			label,
			usage.FormatTokens(status.SenderUsed),
			usage.FormatTokens(status.SenderLimit),
		))
		payloads = append(payloads, TokenBudgetExceededPayload{
			Scope:       "sender",
			UsedTokens:  status.SenderUsed,
			LimitTokens: status.SenderLimit,
			Channel:     channel,
			SenderID:    senderID,
		})
	}

	return strings.Join(lines, "\n"), payloads
}

// tokenBudgetBlockedNotice checks the current daily budgets and returns a
// notice when a new turn must be blocked.
func (al *AgentLoop) tokenBudgetBlockedNotice(
	sessionKey, channel, senderID string,
) (string, []TokenBudgetExceededPayload) {
	if al == nil || al.tokenBudget == nil || al.cfg == nil {
		return "", nil
	}

	defaults := al.cfg.Agents.Defaults
	sessionLimit := defaults.DailySessionTokenBudget
	senderLimit := defaults.DailySenderTokenBudget
	if sessionLimit <= 0 && senderLimit <= 0 {
		return "", nil
	}

	status := al.tokenBudget.status(
		sessionKey,
		sessionLimit,
		tokenBudgetSenderKey(channel, senderID),
		senderLimit,
	)
	return tokenBudgetNotice(status, channel, senderID)
}

// emitTokenBudgetExceeded publishes one runtime event per exhausted budget
// scope.
func (al *AgentLoop) emitTokenBudgetExceeded(meta HookMeta, payloads []TokenBudgetExceededPayload) {
	for _, payload := range payloads {
		al.emitEvent(runtimeevents.KindAgentTokenBudgetExceeded, meta, payload)
	}
}

// tokenBudgetBlockedNoticeForTurn checks the budgets using the root turn's
// identity, so sub-turns cannot spend past the parent's limits.
func (al *AgentLoop) tokenBudgetBlockedNoticeForTurn(ts *turnState) (string, []TokenBudgetExceededPayload) {
	if ts.tokenBudgetExempt() {
		return "", nil
	}
	sessionKey, channel, senderID := ts.tokenBudgetIdentity()
	return al.tokenBudgetBlockedNotice(sessionKey, channel, senderID)
}

// recordTokenBudgetUsage charges one provider call to the root turn's session
// and sender counters. Counters are only maintained while at least one daily
// budget is enabled.
func (al *AgentLoop) recordTokenBudgetUsage(ts *turnState, info *providers.UsageInfo) {
	if al == nil || al.tokenBudget == nil || info == nil || al.cfg == nil {
		return
	}
	if ts.tokenBudgetExempt() {
		return
	}
	defaults := al.cfg.Agents.Defaults
	if defaults.DailySessionTokenBudget <= 0 && defaults.DailySenderTokenBudget <= 0 {
		return
	}
	tokens := info.TotalOrSum()
	if tokens <= 0 {
		return
	}
	sessionKey, channel, senderID := ts.tokenBudgetIdentity()
	if defaults.DailySessionTokenBudget <= 0 {
		sessionKey = ""
	}
	senderKey := tokenBudgetSenderKey(channel, senderID)
	if defaults.DailySenderTokenBudget <= 0 {
		senderKey = ""
	}
	al.tokenBudget.record(sessionKey, senderKey, tokens)
}
