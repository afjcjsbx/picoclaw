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
	"time"
)

const (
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

	MinMaxTurns                 = 1
	MaxMaxTurns                 = 1000
	MaxGoalChars                = 1024
	JudgeTimeout                = 30 * time.Second
	JudgeMaxTokens              = 256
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
			hint = "paused — /goal resume to continue"
			if s.AwaitingBlockerCheck() {
				hint = "paused — waiting on you; reply once it is done or use /goal resume"
			}
		case PauseBlocked:
			hint = "paused — judged unachievable; /goal resume to retry"
		case PauseStopped:
			hint = "paused — turn stopped; /goal resume to continue"
		case PauseJudgeError:
			hint = "paused — judge error; check auxiliary.goal_judge or /goal resume"
		}
		if s.PauseReason != "" && s.PauseKind != PauseBudget {
			return fmt.Sprintf("⏸ Goal (%s, %s — %s): %s", hint, turns, s.PauseReason, s.Goal)
		}
		return fmt.Sprintf("⏸ Goal (%s, %s): %s", hint, turns, s.Goal)
	case StatusDone:
		return fmt.Sprintf("✓ Goal done (%s): %s", turns, s.Goal)
	default:
		return StatusNoGoal
	}
}

// PausedMessage is the notice sent when the judge pauses a goal. reason is
// never empty: the judge always supplies one.
func PausedMessage(kind, reason string) string {
	switch kind {
	case PauseNeedsUser:
		return "⏸ Goal waiting on you — paused: " + reason +
			" Reply once it is done and I'll check and resume, or /goal resume."
	case PauseBlocked:
		return "🚫 Goal judged unachievable — paused: " + reason +
			" Use /goal resume to retry or /goal <new objective>."
	default: // PauseJudgeError
		return "⏸ Goal paused — " + reason + ". Check auxiliary.goal_judge in config, then /goal resume."
	}
}

func budgetPausedMessage(used, limit int) string {
	return fmt.Sprintf(
		"⏸ Goal paused — %d/%d turns used. Use /goal continue for %d more turns (or /goal continue <N>), or /goal clear to stop.",
		used,
		limit,
		limit,
	)
}
