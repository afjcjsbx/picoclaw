// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package goal

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

type Action string

const (
	ActionStatus Action = "status"
	ActionSet    Action = "set"
	ActionPause  Action = "pause"
	ActionResume Action = "resume"
	ActionClear  Action = "clear"
)

// Command is the parsed form of "/goal <arg>". Ignored carries trailing text
// that was discarded because a bare control verb won, matching Hermes.
type Command struct {
	Action   Action
	Goal     string
	MaxTurns int
	Ignored  string
}

// ParseCommand parses the argument after "/goal". Goal text is capped at
// MaxGoalChars bytes.
func ParseCommand(arg string) (Command, error) {
	arg = strings.TrimSpace(arg)
	verb, rest := splitFirstWord(arg)
	verb = strings.ToLower(verb)
	switch verb {
	case "":
		return Command{Action: ActionStatus}, nil
	case "status", "show":
		return Command{Action: ActionStatus, Ignored: rest}, nil
	case "pause":
		return Command{Action: ActionPause, Ignored: rest}, nil
	case "unpause":
		return Command{Action: ActionResume, Ignored: rest}, nil
	case "resume", "continue":
		if n, err := strconv.Atoi(rest); err == nil {
			if n < MinMaxTurns || n > MaxMaxTurns {
				return Command{}, fmt.Errorf("/goal %s: N must be %d-%d turns", verb, MinMaxTurns, MaxMaxTurns)
			}
			return Command{Action: ActionResume, MaxTurns: n}, nil
		}
		return Command{Action: ActionResume, Ignored: rest}, nil
	case "clear", "stop", "done":
		// With trailing words this is goal text ("clear the cache").
		if rest == "" {
			return Command{Action: ActionClear}, nil
		}
	case "--":
		// "-- <text>" escapes a goal that starts with a control word.
		return parseSet(rest)
	}
	return parseSet(arg)
}

func parseSet(goalText string) (Command, error) {
	if goalText == "" {
		return Command{}, fmt.Errorf("goal text is empty")
	}
	if len(goalText) > MaxGoalChars {
		return Command{}, fmt.Errorf("goal is too long (max %d bytes)", MaxGoalChars)
	}
	return Command{Action: ActionSet, Goal: goalText}, nil
}

func splitFirstWord(s string) (string, string) {
	if idx := strings.IndexFunc(s, unicode.IsSpace); idx >= 0 {
		return s[:idx], strings.TrimSpace(s[idx:])
	}
	return s, ""
}

// IsSafeWhileBusy reports whether a /goal argument may run while another turn
// is active: only pure controls that mutate goal state without starting a turn.
func IsSafeWhileBusy(arg string) bool {
	cmd, err := ParseCommand(arg)
	if err != nil {
		return false
	}
	switch cmd.Action {
	case ActionStatus, ActionPause, ActionClear:
		return true
	default:
		return false
	}
}

// AppendIgnoredNote adds the "ignored trailing text" hint to a control reply.
func AppendIgnoredNote(reply, ignored string) string {
	ignored = strings.TrimSpace(ignored)
	if ignored == "" {
		return reply
	}
	note := fmt.Sprintf(
		"\n(ignored %q: a control command never sets goal text — use /goal -- <text> when the goal really starts with a control word.)",
		ignored,
	)
	return reply + note
}
