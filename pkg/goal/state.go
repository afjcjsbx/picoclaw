// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package goal

import (
	"fmt"
	"strings"
	"time"
)

// State is the compact per-session goal record persisted as JSON.
type State struct {
	Goal              string `json:"goal"`
	Status            string `json:"status"`
	PauseKind         string `json:"pause_kind,omitempty"`
	PauseReason       string `json:"pause_reason,omitempty"`
	TurnsUsed         int    `json:"turns_used"`
	MaxTurns          int    `json:"max_turns"`
	CreatedAt         int64  `json:"created_at"`
	UpdatedAt         int64  `json:"updated_at"`
	Round             int    `json:"round"`
	LastVerdict       string `json:"last_verdict,omitempty"`
	LastReason        string `json:"last_reason,omitempty"`
	ParseFailures     int    `json:"parse_failures,omitempty"`
	TransportFailures int    `json:"transport_failures,omitempty"`
	BlockerChecks     int    `json:"blocker_checks,omitempty"`
}

// NewState builds an active goal state. previousRound is the old state's round
// (zero for a fresh session) so replacements always advance the generation.
func NewState(goalText string, now time.Time, maxTurns int, previousRound int) *State {
	ts := now.Unix()
	return &State{
		Goal:      strings.TrimSpace(goalText),
		Status:    StatusActive,
		MaxTurns:  maxTurns,
		CreatedAt: ts,
		UpdatedAt: ts,
		Round:     previousRound + 1,
	}
}

func (s *State) IsActive() bool {
	return s != nil && s.Status == StatusActive
}

func (s *State) AwaitingBlockerCheck() bool {
	return s != nil && s.Status == StatusPaused && s.PauseKind == PauseNeedsUser && s.BlockerChecks < MaxBlockerChecks
}

// SameGeneration reports whether two states belong to the same goal generation.
// The judge uses it as a compare-and-set check so a slow verdict never applies
// to a goal that was replaced, cleared, paused or resumed in the meantime.
func (s *State) SameGeneration(o *State) bool {
	if s == nil || o == nil {
		return false
	}
	return s.CreatedAt == o.CreatedAt && s.Round == o.Round &&
		s.Status == o.Status && s.PauseKind == o.PauseKind
}

// SetStatus moves the goal to status. kind and reason only apply to paused goals.
func (s *State) SetStatus(status, kind, reason string) {
	s.Status, s.PauseKind, s.PauseReason, s.BlockerChecks = status, kind, reason, 0
}

// Resume reactivates a paused goal with a fresh turn budget and a new round.
// A positive maxTurns replaces the stored budget.
func (s *State) Resume(maxTurns int) {
	if maxTurns > 0 {
		s.MaxTurns = maxTurns
	}
	s.SetStatus(StatusActive, "", "")
	s.TurnsUsed, s.ParseFailures, s.TransportFailures = 0, 0, 0
	s.LastVerdict, s.LastReason = "", ""
	s.Round++
}

// pauseForBudget pauses a goal whose turn budget is spent and returns the
// notice for it; "" means the goal still has turns left.
func (s *State) pauseForBudget() string {
	if s.TurnsUsed < s.MaxTurns {
		return ""
	}
	s.SetStatus(StatusPaused, PauseBudget, fmt.Sprintf("turn budget exhausted (%d/%d)", s.TurnsUsed, s.MaxTurns))
	return budgetPausedMessage(s.TurnsUsed, s.MaxTurns)
}

func (s *State) pauseForJudgeError(reason string) string {
	s.SetStatus(StatusPaused, PauseJudgeError, reason)
	return PausedMessage(PauseJudgeError, reason)
}

func streak(n int, failed bool) int {
	if failed {
		return n + 1
	}
	return 0
}

// Apply folds one judge verdict into the state. awaiting selects the
// needs_user blocker check, which does not spend a turn. It returns the
// notice to publish ("" for none) and whether another continuation turn
// should run; notify makes plain continuations announce themselves.
func (s *State) Apply(jr JudgeResult, now int64, awaiting, notify bool) (notice string, next bool) {
	s.UpdatedAt = now
	if awaiting {
		s.LastReason = jr.Reason
		if jr.Verdict != VerdictDone || jr.ParseFailed || jr.TransportFailed {
			s.BlockerChecks++
			return "", false
		}
		s.SetStatus(StatusActive, "", "")
		s.LastVerdict = VerdictDone
		if n := s.pauseForBudget(); n != "" {
			return n, false
		}
		return "▶ Blocker cleared, resuming the goal.", true
	}

	s.TurnsUsed++
	s.LastVerdict, s.LastReason = jr.Verdict, jr.Reason
	s.ParseFailures = streak(s.ParseFailures, jr.ParseFailed)
	s.TransportFailures = streak(s.TransportFailures, jr.TransportFailed)

	switch jr.Verdict {
	case VerdictDone:
		s.SetStatus(StatusDone, "", "")
		return "✓ Goal achieved: " + jr.Reason, false
	case VerdictBlocked:
		s.SetStatus(StatusPaused, PauseBlocked, jr.Reason)
		return PausedMessage(PauseBlocked, jr.Reason), false
	case VerdictNeedsUser:
		s.SetStatus(StatusPaused, PauseNeedsUser, jr.Reason)
		return PausedMessage(PauseNeedsUser, jr.Reason), false
	}
	switch {
	case s.ParseFailures >= MaxParseFailures:
		return s.pauseForJudgeError(
			fmt.Sprintf("judge returned unparseable output %d turns in a row", s.ParseFailures)), false
	case s.TransportFailures >= MaxTransportFailures:
		return s.pauseForJudgeError(
			fmt.Sprintf("judge API unreachable %d turns in a row", s.TransportFailures)), false
	}
	if n := s.pauseForBudget(); n != "" {
		return n, false
	}
	if notify {
		notice = fmt.Sprintf("↻ Continuing toward goal (%d/%d): %s", s.TurnsUsed, s.MaxTurns, jr.Reason)
	}
	return notice, true
}
