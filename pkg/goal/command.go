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

// ParseCommand parses the argument after "/goal". maxGoalChars caps goal text
// in bytes (<=0 applies DefaultMaxGoalChars).
func ParseCommand(arg string, maxGoalChars int) (Command, error) {
	if maxGoalChars <= 0 {
		maxGoalChars = DefaultMaxGoalChars
	}
	arg = strings.TrimSpace(arg)

	// "--" escapes a goal that starts with a control word.
	if arg == "--" {
		return Command{}, fmt.Errorf("goal text is empty")
	}
	if strings.HasPrefix(arg, "--") && len(arg) > 2 && unicode.IsSpace(rune(arg[2])) {
		return parseSet(strings.TrimSpace(arg[2:]), maxGoalChars)
	}

	lower := strings.ToLower(arg)
	switch lower {
	case "":
		return Command{Action: ActionStatus}, nil
	case "status", "show":
		return Command{Action: ActionStatus}, nil
	case "pause":
		return Command{Action: ActionPause}, nil
	case "unpause", "resume", "continue":
		return Command{Action: ActionResume}, nil
	case "clear", "stop", "done":
		return Command{Action: ActionClear}, nil
	}

	verb, rest := splitFirstWord(arg)
	verbLower := strings.ToLower(verb)
	switch verbLower {
	case "status", "show":
		return Command{Action: ActionStatus, Ignored: rest}, nil
	case "pause":
		return Command{Action: ActionPause, Ignored: rest}, nil
	case "unpause":
		return Command{Action: ActionResume, Ignored: rest}, nil
	case "resume", "continue":
		if rest != "" {
			n, err := strconv.Atoi(rest)
			if err == nil {
				if n < MinMaxTurns || n > MaxMaxTurns {
					return Command{}, fmt.Errorf(
						"/goal %s: N must be %d-%d turns",
						verbLower, MinMaxTurns, MaxMaxTurns,
					)
				}
				return Command{Action: ActionResume, MaxTurns: n}, nil
			}
		}
		return Command{Action: ActionResume, Ignored: rest}, nil
	}

	return parseSet(arg, maxGoalChars)
}

func parseSet(goalText string, maxGoalChars int) (Command, error) {
	goalText = strings.TrimSpace(goalText)
	if goalText == "" {
		return Command{}, fmt.Errorf("goal text is empty")
	}
	if len(goalText) > maxGoalChars {
		return Command{}, fmt.Errorf("goal is too long (max %d bytes)", maxGoalChars)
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
	cmd, err := ParseCommand(arg, 0)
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
