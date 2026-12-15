// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

// Package goal implements persistent per-session goals (/goal) with a small
// footprint: compact state files, event-driven evaluation and no background
// polling loops.
package goal

import (
	"fmt"
	"strings"
)

const (
	StateVersion = 1

	StatusActive = "active"
	StatusPaused = "paused"
	StatusDone   = "done"

	PauseUser       = "user"
	PauseBudget     = "budget"
	PauseNeedsUser  = "needs_user"
	PauseBlocked    = "blocked"
	PauseJudgeError = "judge_error"
	PauseStopped    = "stopped"

	VerdictDone      = "done"
	VerdictContinue  = "continue"
	VerdictNeedsUser = "needs_user"
	VerdictBlocked   = "blocked"

	DefaultMaxTurns             = 250
	MinMaxTurns                 = 1
	MaxMaxTurns                 = 1000
	DefaultJudgeTimeoutSeconds  = 30
	DefaultJudgeMaxTokens       = 256
	DefaultMaxGoalChars         = 1024
	MaxReasonChars              = 256
	MaxResponseBytes            = 2048
	MaxBlockerEvidencePartBytes = 1000
	MaxBlockerChecks            = 3
	MaxParseFailures            = 3
	MaxTransportFailures        = 5
	MaxStateFileBytes           = 4096
	MaxJudgeReplyBytes          = 8192
	ContinuationPromptMarker    = "[Continuing toward your standing goal]"
	StatusNoGoal                = "No active goal. Set one with /goal <text>."
)

// SetNotice is the acknowledgement returned when a goal is created.
func SetNotice(goalText string, maxTurns int) string {
	return fmt.Sprintf("⊙ Goal set (%d-turn budget): %s", maxTurns, goalText)
}

// StatusLine renders the compact state shown by /goal and /goal status.
func StatusLine(s *State) string {
	if s == nil {
		return StatusNoGoal
	}
	turns := fmt.Sprintf("%d/%d turns", s.TurnsUsed, s.MaxTurns)
	switch s.Status {
	case StatusActive:
		return fmt.Sprintf("⊙ Goal (active, %s): %s", turns, s.Goal)
	case StatusPaused:
		hint := "paused"
		switch s.PauseKind {
		case PauseBudget:
			hint = fmt.Sprintf("paused — /goal continue for %d more turns", s.MaxTurns)
		case PauseNeedsUser:
			if s.BlockerChecks >= MaxBlockerChecks {
				hint = "paused — /goal resume to continue"
			} else {
				hint = "paused — waiting on you; reply once it is done or use /goal resume"
			}
		case PauseBlocked:
			hint = "paused — judged unachievable; /goal resume to retry"
		case PauseStopped:
			hint = "paused — turn stopped; /goal resume to continue"
		case PauseJudgeError:
			hint = "paused — judge error; check auxiliary.goal_judge or /goal resume"
		}
		if reason := strings.TrimSpace(s.PauseReason); reason != "" && s.PauseKind != PauseBudget {
			return fmt.Sprintf("⏸ Goal (%s, %s — %s): %s", hint, turns, reason, s.Goal)
		}
		return fmt.Sprintf("⏸ Goal (%s, %s): %s", hint, turns, s.Goal)
	case StatusDone:
		return fmt.Sprintf("✓ Goal done (%s): %s", turns, s.Goal)
	default:
		return StatusNoGoal
	}
}

func GoalAchievedMessage(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "✓ Goal achieved."
	}
	return "✓ Goal achieved: " + reason
}

func GoalPausedMessage(kind, reason string) string {
	reason = strings.TrimSpace(reason)
	switch kind {
	case PauseBudget:
		if reason == "" {
			return "⏸ Goal paused — turn budget exhausted. Use /goal continue or /goal clear."
		}
		return "⏸ Goal paused — " + reason + ". Use /goal continue or /goal clear."
	case PauseNeedsUser:
		if reason == "" {
			return "⏸ Goal waiting on you — paused. Reply once it is done, or /goal resume."
		}
		return "⏸ Goal waiting on you — paused: " + reason + " Reply once it is done and I'll check and resume, or /goal resume."
	case PauseBlocked:
		if reason == "" {
			return "🚫 Goal judged unachievable — paused. Use /goal resume to retry or /goal <new objective>."
		}
		return "🚫 Goal judged unachievable — paused: " + reason + " Use /goal resume to retry or /goal <new objective>."
	case PauseStopped:
		return "⏸ Goal paused — turn stopped. Use /goal resume to continue, or /goal clear to stop."
	case PauseJudgeError:
		if reason == "" {
			return "⏸ Goal paused — the judge model failed repeatedly. Check auxiliary.goal_judge in config, then /goal resume."
		}
		return "⏸ Goal paused — " + reason + ". Check auxiliary.goal_judge in config, then /goal resume."
	default:
		if reason == "" {
			return "⏸ Goal paused."
		}
		return "⏸ Goal paused: " + reason
	}
}

func ContinuingMessage(turnsUsed, maxTurns int, reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return fmt.Sprintf("↻ Continuing toward goal (%d/%d)", turnsUsed, maxTurns)
	}
	return fmt.Sprintf("↻ Continuing toward goal (%d/%d): %s", turnsUsed, maxTurns, reason)
}

func BlockerClearedMessage() string {
	return "▶ Blocker cleared, resuming the goal."
}
