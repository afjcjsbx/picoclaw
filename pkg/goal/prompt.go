// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package goal

import (
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/textutil"
)

const continuationPromptTemplate = ContinuationPromptMarker + "\nGoal: %s\n\n" +
	"Continue working toward this goal. Take the next concrete step.\n" +
	"If the goal is complete, state so explicitly with concrete evidence.\n" +
	"If you are blocked and need input from the user, say so clearly and stop."

// ContinuationPrompt builds the normal user message fed back after a
// "continue" verdict. The goal is already bounded at save/load time.
func ContinuationPrompt(goalText string) string {
	goalText = strings.TrimSpace(goalText)
	var b strings.Builder
	b.Grow(len(continuationPromptTemplate) + len(goalText))
	// Avoid fmt formatting cost and keep the template readable above.
	prefix, suffix, ok := strings.Cut(continuationPromptTemplate, "%s")
	if !ok {
		return continuationPromptTemplate
	}
	b.WriteString(prefix)
	b.WriteString(goalText)
	b.WriteString(suffix)
	return b.String()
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
	userPart := textutil.TruncateBytes(strings.TrimSpace(userText), MaxBlockerEvidencePartBytes)
	respPart := textutil.TruncateBytes(strings.TrimSpace(response), MaxBlockerEvidencePartBytes)
	var b strings.Builder
	b.Grow(len(userPart) + len(respPart) + 50)
	b.WriteString("User's latest message:\n")
	b.WriteString(userPart)
	b.WriteString("\n\nAgent's latest response:\n")
	b.WriteString(respPart)
	return b.String()
}
