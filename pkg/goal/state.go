// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package goal

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/textutil"
)

// State is the compact per-session goal record persisted as JSON.
type State struct {
	Version           int    `json:"v"`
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

func clampMaxTurns(n int) int {
	if n <= 0 {
		return DefaultMaxTurns
	}
	if n < MinMaxTurns {
		return MinMaxTurns
	}
	if n > MaxMaxTurns {
		return MaxMaxTurns
	}
	return n
}

// NewState builds an active goal state. previousRound is the old state's round
// (zero for a fresh session) so replacements always advance the generation.
func NewState(goalText string, now time.Time, maxTurns int, previousRound int) *State {
	ts := now.Unix()
	return &State{
		Version:   StateVersion,
		Goal:      strings.TrimSpace(goalText),
		Status:    StatusActive,
		MaxTurns:  clampMaxTurns(maxTurns),
		CreatedAt: ts,
		UpdatedAt: ts,
		Round:     previousRound + 1,
	}
}

// Normalize fills defaults from older or hand-edited rows and bounds strings.
func (s *State) Normalize() {
	if s == nil {
		return
	}
	if s.Version == 0 {
		s.Version = StateVersion
	}
	s.Goal = strings.TrimSpace(s.Goal)
	if len(s.Goal) > DefaultMaxGoalChars {
		s.Goal = textutil.TruncateBytes(s.Goal, DefaultMaxGoalChars)
	}
	s.MaxTurns = clampMaxTurns(s.MaxTurns)
	switch s.Status {
	case StatusActive, StatusPaused, StatusDone:
	default:
		s.Status = StatusActive
	}
	if s.Status != StatusPaused {
		s.PauseKind = ""
		s.PauseReason = ""
		s.BlockerChecks = 0
	}
	if len(s.PauseReason) > MaxReasonChars {
		s.PauseReason = textutil.TruncateBytes(s.PauseReason, MaxReasonChars)
	}
	if len(s.LastReason) > MaxReasonChars {
		s.LastReason = textutil.TruncateBytes(s.LastReason, MaxReasonChars)
	}
	if s.TurnsUsed < 0 {
		s.TurnsUsed = 0
	}
	if s.Round < 0 {
		s.Round = 0
	}
	if s.BlockerChecks < 0 {
		s.BlockerChecks = 0
	}
}

func (s *State) IsActive() bool {
	return s != nil && s.Status == StatusActive
}

func (s *State) AwaitingBlockerCheck() bool {
	return s != nil && s.Status == StatusPaused && s.PauseKind == PauseNeedsUser && s.BlockerChecks < MaxBlockerChecks
}

func (s *State) IsAwaitingUser() bool {
	return s != nil && s.Status == StatusPaused && s.PauseKind == PauseNeedsUser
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

func MarshalState(s *State) ([]byte, error) {
	return json.Marshal(s)
}

func UnmarshalState(data []byte) (*State, error) {
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}
	s.Normalize()
	return &s, nil
}
