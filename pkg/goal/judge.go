// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package goal

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/textutil"
)

const judgeSystemPrompt = `You are a strict judge for an autonomous agent.
Given a goal and the agent's latest response, reply with ONLY one JSON object:
{"verdict":"done|continue|needs_user|blocked","reason":"one short sentence"}
- done: the response explicitly proves the goal is fully achieved.
- continue: work remains and the agent can take a concrete next step now.
- needs_user: only the user can unblock it (sign-in, secret, decision).
- blocked: the goal cannot be achieved as stated.
Be conservative: choose done only with explicit evidence, never just because
the response claims success. No markdown, no extra text.`

// JudgeResult is the parsed outcome of one auxiliary model call.
type JudgeResult struct {
	Verdict         string
	Reason          string
	ParseFailed     bool
	TransportFailed bool
}

func parseFailure(reason string) JudgeResult {
	return JudgeResult{Verdict: VerdictContinue, Reason: reason, ParseFailed: true}
}

// transportFailure reports only the error type: the text may carry secrets and
// the reason is shown to the user.
func transportFailure(err error) JudgeResult {
	return JudgeResult{
		Verdict:         VerdictContinue,
		Reason:          fmt.Sprintf("judge error: %T", err),
		TransportFailed: true,
	}
}

// Judge asks provider/model whether goal is satisfied by response. It never
// returns an error: failures are fail-open continue with flags for counters.
func Judge(
	ctx context.Context,
	provider providers.LLMProvider,
	model string,
	goalText, response string,
) JudgeResult {
	goalText = strings.TrimSpace(goalText)
	response = strings.TrimSpace(response)
	if goalText == "" {
		return JudgeResult{Verdict: VerdictContinue, Reason: "empty goal"}
	}
	if response == "" {
		return JudgeResult{Verdict: VerdictContinue, Reason: "empty response (nothing to evaluate)"}
	}
	if provider == nil {
		return JudgeResult{Verdict: VerdictContinue, Reason: "judge error: no provider", TransportFailed: true}
	}

	messages := []providers.Message{
		{Role: "system", Content: judgeSystemPrompt},
		{Role: "user", Content: fmt.Sprintf(
			"Goal:\n%s\n\nAgent's latest response:\n%s\n\nIs the goal satisfied? Reply with the JSON object only.",
			textutil.TruncateBytes(goalText, MaxGoalChars),
			textutil.TruncateBytes(response, MaxResponseBytes),
		)},
	}
	options := map[string]any{"temperature": 0, "max_tokens": JudgeMaxTokens}

	callCtx, cancel := context.WithTimeout(ctx, JudgeTimeout)
	defer cancel()

	resp, err := provider.Chat(callCtx, messages, nil, model, options)
	if err != nil {
		return transportFailure(err)
	}
	if resp == nil {
		return parseFailure("judge returned empty response")
	}
	return parseJudgeReply(resp.Content)
}

func parseJudgeReply(raw string) JudgeResult {
	if strings.TrimSpace(raw) == "" {
		return parseFailure("judge returned empty response")
	}
	if len(raw) > MaxJudgeReplyBytes {
		return parseFailure("judge reply too large")
	}
	// Tolerate code fences and chatter around the object.
	start, end := strings.IndexByte(raw, '{'), strings.LastIndexByte(raw, '}')
	var parsed struct {
		Verdict string `json:"verdict"`
		Reason  string `json:"reason"`
	}
	if start < 0 || end < start || json.Unmarshal([]byte(raw[start:end+1]), &parsed) != nil {
		return parseFailure(fmt.Sprintf("judge reply was not JSON: %q", textutil.TruncateBytes(raw, 120)))
	}

	reason := strings.TrimSpace(parsed.Reason)
	if reason == "" {
		reason = "no reason provided"
	}
	verdict := strings.NewReplacer(" ", "_", "-", "_").Replace(strings.ToLower(strings.TrimSpace(parsed.Verdict)))
	switch verdict {
	case VerdictDone, VerdictContinue, VerdictNeedsUser, VerdictBlocked:
	default:
		verdict = VerdictContinue
	}
	return JudgeResult{Verdict: verdict, Reason: textutil.TruncateBytes(reason, MaxReasonChars)}
}
