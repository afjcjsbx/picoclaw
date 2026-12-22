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
	"time"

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

// JudgeConfig bounds the auxiliary judge request.
type JudgeConfig struct {
	Timeout      time.Duration
	MaxTokens    int
	MaxGoalChars int
}

func (c JudgeConfig) normalized() JudgeConfig {
	if c.Timeout <= 0 {
		c.Timeout = DefaultJudgeTimeoutSeconds * time.Second
	}
	if c.MaxTokens <= 0 {
		c.MaxTokens = DefaultJudgeMaxTokens
	}
	if c.MaxGoalChars <= 0 {
		c.MaxGoalChars = DefaultMaxGoalChars
	}
	return c
}

// JudgeResult is the parsed outcome of one auxiliary model call.
type JudgeResult struct {
	Verdict         string
	Reason          string
	ParseFailed     bool
	TransportFailed bool
}

func judgeContinue(reason string) JudgeResult {
	return JudgeResult{Verdict: VerdictContinue, Reason: reason}
}

func transportFailure(err error) JudgeResult {
	if err == nil {
		return JudgeResult{Verdict: VerdictContinue, Reason: "judge error", TransportFailed: true}
	}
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
	cfg JudgeConfig,
	goalText, response string,
) JudgeResult {
	cfg = cfg.normalized()
	goalText = strings.TrimSpace(goalText)
	if goalText == "" {
		return judgeContinue("empty goal")
	}
	if strings.TrimSpace(response) == "" {
		return judgeContinue("empty response (nothing to evaluate)")
	}
	if provider == nil {
		return transportFailure(nil)
	}

	goalPrompt := textutil.TruncateBytes(goalText, cfg.MaxGoalChars)
	respPrompt := textutil.TruncateBytes(strings.TrimSpace(response), MaxResponseBytes)

	var user strings.Builder
	user.Grow(len(goalPrompt) + len(respPrompt) + 96)
	user.WriteString("Goal:\n")
	user.WriteString(goalPrompt)
	user.WriteString("\n\nAgent's latest response:\n")
	user.WriteString(respPrompt)
	user.WriteString("\n\nIs the goal satisfied? Reply with the JSON object only.")

	messages := []providers.Message{
		{Role: "system", Content: judgeSystemPrompt},
		{Role: "user", Content: user.String()},
	}
	options := map[string]any{
		"temperature": 0,
		"max_tokens":  cfg.MaxTokens,
	}

	callCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	resp, err := provider.Chat(callCtx, messages, nil, model, options)
	if err != nil {
		return transportFailure(err)
	}
	if resp == nil {
		return JudgeResult{Verdict: VerdictContinue, Reason: "judge returned empty response", ParseFailed: true}
	}
	return parseJudgeReply(resp.Content)
}

func parseJudgeReply(raw string) JudgeResult {
	if strings.TrimSpace(raw) == "" {
		return JudgeResult{Verdict: VerdictContinue, Reason: "judge returned empty response", ParseFailed: true}
	}
	if len(raw) > MaxJudgeReplyBytes {
		return JudgeResult{Verdict: VerdictContinue, Reason: "judge reply too large", ParseFailed: true}
	}
	blob := extractJSONObject(raw)
	if blob == "" {
		return JudgeResult{
			Verdict:     VerdictContinue,
			Reason:      fmt.Sprintf("judge reply was not JSON: %q", textutil.TruncateBytes(raw, 120)),
			ParseFailed: true,
		}
	}
	var parsed struct {
		Verdict string          `json:"verdict"`
		Reason  string          `json:"reason"`
		Done    json.RawMessage `json:"done"`
	}
	if err := json.Unmarshal([]byte(blob), &parsed); err != nil {
		return JudgeResult{
			Verdict:     VerdictContinue,
			Reason:      fmt.Sprintf("judge reply was not JSON: %q", textutil.TruncateBytes(raw, 120)),
			ParseFailed: true,
		}
	}

	reason := strings.TrimSpace(parsed.Reason)
	if reason == "" {
		reason = "no reason provided"
	}
	reason = textutil.TruncateBytes(reason, MaxReasonChars)

	verdict := normalizeVerdict(parsed.Verdict)
	if verdict == "" {
		verdict = legacyVerdict(parsed.Done)
	}
	switch verdict {
	case VerdictDone, VerdictContinue, VerdictNeedsUser, VerdictBlocked:
	default:
		verdict = VerdictContinue
	}
	return JudgeResult{Verdict: verdict, Reason: reason}
}

func normalizeVerdict(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	v = strings.ReplaceAll(v, "-", "_")
	v = strings.ReplaceAll(v, " ", "_")
	return v
}

func legacyVerdict(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		if b {
			return VerdictDone
		}
		return VerdictContinue
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "true", "yes", "1", "done":
			return VerdictDone
		default:
			return VerdictContinue
		}
	}
	return ""
}

func extractJSONObject(raw string) string {
	text := strings.TrimSpace(raw)
	if strings.HasPrefix(text, "```") {
		if idx := strings.IndexByte(text, '\n'); idx >= 0 {
			text = text[idx+1:]
		} else {
			text = strings.TrimPrefix(text, "```")
		}
		text = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), "```"))
	}
	if strings.HasPrefix(text, "{") && strings.HasSuffix(text, "}") {
		return text
	}
	start := strings.IndexByte(text, '{')
	end := strings.LastIndexByte(text, '}')
	if start >= 0 && end > start {
		return text[start : end+1]
	}
	return ""
}
