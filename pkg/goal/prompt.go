// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package goal

import (
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/textutil"
)

// ContinuationPrompt builds the normal user message fed back after a
// "continue" verdict. The goal is already bounded at save time.
func ContinuationPrompt(goalText string) string {
	return ContinuationPromptMarker + "\nGoal: " + strings.TrimSpace(goalText) + "\n\n" +
		"Continue working toward this goal. Take the next concrete step.\n" +
		"If the goal is complete, state so explicitly with concrete evidence.\n" +
		"If you are blocked and need input from the user, say so clearly and stop."
}

// BlockerGoal derives the judge goal used after a needs_user pause (whether
// the blocker has been cleared).
func BlockerGoal(goalText, blocker string) string {
	blocker = strings.TrimSpace(blocker)
	return "The user has done or answered what this goal was waiting on: " +
		blocker + "\n(Goal: " + strings.TrimSpace(goalText) + ")"
}

// BlockerEvidence combines the user's reply and the agent's response with
// per-part bounds so one long side cannot crowd out the other.
func BlockerEvidence(userText, response string) string {
	return "User's latest message:\n" + textutil.TruncateBytes(
		strings.TrimSpace(userText),
		MaxBlockerEvidencePartBytes,
	) +
		"\n\nAgent's latest response:\n" + textutil.TruncateBytes(
		strings.TrimSpace(response),
		MaxBlockerEvidencePartBytes,
	)
}
