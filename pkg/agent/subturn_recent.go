package agent

import (
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

const (
	// maxRecentSubTurnsPerSession bounds completed child history kept for the
	// roster. Each entry owns at most maxEphemeralHistorySize messages.
	maxRecentSubTurnsPerSession = 10
	// recentSubTurnTTL is the idle retention window for a completed child.
	recentSubTurnTTL = 30 * time.Minute
	// maxRecentSubTurnEntries is a global safety cap across all sessions. It is
	// deliberately small: each retained child can hold up to
	// maxEphemeralHistorySize messages.
	maxRecentSubTurnEntries = 64
	// recentSubTurnSummaryRunes bounds the result preview kept for the roster.
	recentSubTurnSummaryRunes = 300
)

// recentSubTurn is a completed child retained for spawn_status and continuation.
type recentSubTurn struct {
	childID       string
	agentID       string
	label         string
	goal          string
	model         string
	thinkingLevel string
	totalTokens   int
	channel       string
	chatID        string
	status        string
	reason        string
	duration      time.Duration
	resultLen     int
	truncated     bool
	depth         int
	startedAt     time.Time
	finishedAt    time.Time
	resultSummary string
	session       *ephemeralSessionStore
}

// RecentSubTurnInfo is a public snapshot of one recently finished sub-turn.
type RecentSubTurnInfo struct {
	ChildID       string
	AgentID       string
	Label         string
	Goal          string
	Model         string
	ThinkingLevel string
	TotalTokens   int
	Channel       string
	ChatID        string
	Status        string
	Reason        string
	ResultSummary string
	Depth         int
	StartedAt     time.Time
	FinishedAt    time.Time
	Duration      time.Duration
}

type recentSubTurnBucket struct {
	entries   []*recentSubTurn
	updatedAt time.Time
}

// subagentRecentStore is a bounded, lazily-expiring LRU of completed children.
// It avoids background sweeps: every access drops expired entries.
type subagentRecentStore struct {
	mu        sync.Mutex
	bySession map[string]*recentSubTurnBucket
	total     int
}

func newSubagentRecentStore() *subagentRecentStore {
	return &subagentRecentStore{bySession: make(map[string]*recentSubTurnBucket)}
}

func (s *subagentRecentStore) remember(sessionKey string, entry *recentSubTurn) {
	if s == nil || strings.TrimSpace(sessionKey) == "" || entry == nil || entry.childID == "" {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	s.purgeLocked(now)

	bucket := s.bySession[sessionKey]
	if bucket == nil {
		bucket = &recentSubTurnBucket{}
		s.bySession[sessionKey] = bucket
	}
	bucket.updatedAt = now
	if entry.finishedAt.IsZero() {
		entry.finishedAt = now
	}

	// A continued child reuses its ID; replace the previous snapshot.
	for i, existing := range bucket.entries {
		if existing.childID == entry.childID {
			s.total--
			bucket.entries = append(bucket.entries[:i], bucket.entries[i+1:]...)
			break
		}
	}
	bucket.entries = append(bucket.entries, entry)
	s.total++
	for len(bucket.entries) > maxRecentSubTurnsPerSession {
		s.total--
		bucket.entries = bucket.entries[1:]
	}
	s.enforceGlobalLocked()
}

func (s *subagentRecentStore) list(sessionKey string) []*recentSubTurn {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	s.purgeLocked(time.Now())
	bucket := s.bySession[strings.TrimSpace(sessionKey)]
	if bucket == nil {
		return nil
	}
	return append([]*recentSubTurn(nil), bucket.entries...)
}

func (s *subagentRecentStore) take(sessionKey, childID string) (*recentSubTurn, bool) {
	if s == nil {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	s.purgeLocked(time.Now())
	bucket := s.bySession[strings.TrimSpace(sessionKey)]
	if bucket == nil {
		return nil, false
	}
	for i, entry := range bucket.entries {
		if entry.childID != childID {
			continue
		}
		s.total--
		bucket.entries = append(bucket.entries[:i], bucket.entries[i+1:]...)
		bucket.updatedAt = time.Now()
		if len(bucket.entries) == 0 {
			delete(s.bySession, strings.TrimSpace(sessionKey))
		}
		return entry, true
	}
	return nil, false
}

// snapshot returns copies of every retained entry across all sessions.
func (s *subagentRecentStore) snapshot() []recentSubTurn {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	s.purgeLocked(time.Now())
	var entries []recentSubTurn
	for _, bucket := range s.bySession {
		for _, entry := range bucket.entries {
			if entry == nil {
				continue
			}
			entries = append(entries, *entry)
		}
	}
	return entries
}

func (s *subagentRecentStore) purgeLocked(now time.Time) {
	for key, bucket := range s.bySession {
		kept := bucket.entries[:0]
		for _, entry := range bucket.entries {
			if now.Sub(entry.finishedAt) > recentSubTurnTTL {
				s.total--
				continue
			}
			kept = append(kept, entry)
		}
		bucket.entries = kept
		if len(bucket.entries) == 0 {
			delete(s.bySession, key)
		}
	}
}

func (s *subagentRecentStore) enforceGlobalLocked() {
	for s.total > maxRecentSubTurnEntries {
		var oldestKey string
		var oldestBucket *recentSubTurnBucket
		for key, bucket := range s.bySession {
			if oldestBucket == nil || bucket.updatedAt.Before(oldestBucket.updatedAt) {
				oldestKey, oldestBucket = key, bucket
			}
		}
		if oldestBucket == nil || len(oldestBucket.entries) == 0 {
			return
		}
		s.total--
		oldestBucket.entries = oldestBucket.entries[1:]
		if len(oldestBucket.entries) == 0 {
			delete(s.bySession, oldestKey)
		}
	}
}

// ListRecentSubTurns returns recently finished sub-turns across all sessions,
// newest first. Callers can filter by ChatID to scope the list to a chat.
func (al *AgentLoop) ListRecentSubTurns() []RecentSubTurnInfo {
	if al == nil || al.recentSubTurns == nil {
		return nil
	}
	entries := al.recentSubTurns.snapshot()
	if len(entries) == 0 {
		return nil
	}
	infos := make([]RecentSubTurnInfo, 0, len(entries))
	for _, entry := range entries {
		infos = append(infos, RecentSubTurnInfo{
			ChildID:       entry.childID,
			AgentID:       entry.agentID,
			Label:         entry.label,
			Goal:          entry.goal,
			Model:         entry.model,
			ThinkingLevel: entry.thinkingLevel,
			TotalTokens:   entry.totalTokens,
			Channel:       entry.channel,
			ChatID:        entry.chatID,
			Status:        entry.status,
			Reason:        entry.reason,
			ResultSummary: entry.resultSummary,
			Depth:         entry.depth,
			StartedAt:     entry.startedAt,
			FinishedAt:    entry.finishedAt,
			Duration:      entry.duration,
		})
	}
	sort.SliceStable(infos, func(i, j int) bool {
		if !infos[i].FinishedAt.Equal(infos[j].FinishedAt) {
			return infos[i].FinishedAt.After(infos[j].FinishedAt)
		}
		return infos[i].ChildID < infos[j].ChildID
	})
	return infos
}

// rememberRecentSubTurn snapshots a completed child for the roster.
func (al *AgentLoop) rememberRecentSubTurn(
	parentTS *turnState,
	childTS *turnState,
	outcome *tools.SubTurnOutcome,
	result *toolshared.ToolResult,
) {
	if al == nil || al.recentSubTurns == nil || parentTS == nil || childTS == nil {
		return
	}
	if strings.TrimSpace(parentTS.sessionKey) == "" || childTS.childID == "" {
		return
	}

	snap := childTS.snapshot()
	session, _ := childTS.session.(*ephemeralSessionStore)
	entry := &recentSubTurn{
		childID:       childTS.childID,
		agentID:       childTS.agentID,
		label:         childTS.label,
		goal:          childTS.goal,
		model:         snap.Model,
		thinkingLevel: snap.ThinkingLevel,
		totalTokens:   snap.TotalTokens,
		channel:       snap.Channel,
		chatID:        snap.ChatID,
		depth:         childTS.depth,
		startedAt:     childTS.startedAt,
		session:       session,
	}
	if entry.goal == "" {
		entry.goal = subagentTaskFromPrompt(childTS.userMessage)
	}
	if outcome != nil {
		entry.status = outcome.Status
		entry.reason = outcome.Reason
		entry.duration = outcome.Duration
		entry.resultLen = outcome.ResultLen
		entry.truncated = outcome.Truncated
	}
	if entry.status == "" {
		entry.status = tools.SubTurnStatusCompleted
	}
	entry.resultSummary = recentSubTurnResultSummary(result)
	al.recentSubTurns.remember(parentTS.sessionKey, entry)
}

func recentSubTurnResultSummary(result *toolshared.ToolResult) string {
	if result == nil {
		return ""
	}
	text := strings.TrimSpace(result.ContentForLLM())
	if text == "" {
		return ""
	}
	return previewSubTurnText(strings.Join(strings.Fields(text), " "), recentSubTurnSummaryRunes)
}

func nonSystemMessages(messages []providers.Message) []providers.Message {
	out := make([]providers.Message, 0, len(messages))
	for _, message := range messages {
		if strings.EqualFold(message.Role, "system") {
			continue
		}
		out = append(out, message)
	}
	return out
}
