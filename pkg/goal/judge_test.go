package goal

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

type judgeMockProvider struct {
	reply     string
	err       error
	lastMsgs  []providers.Message
	lastModel string
	lastOpts  map[string]any
	calls     int
}

func (p *judgeMockProvider) Chat(
	ctx context.Context,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	options map[string]any,
) (*providers.LLMResponse, error) {
	p.calls++
	p.lastMsgs = messages
	p.lastModel = model
	p.lastOpts = options
	if p.err != nil {
		return nil, p.err
	}
	return &providers.LLMResponse{Content: p.reply}, nil
}

func (p *judgeMockProvider) GetDefaultModel() string { return "judge-model" }

func TestJudgeParsesVerdicts(t *testing.T) {
	tests := []struct {
		name    string
		reply   string
		verdict string
		parse   bool
	}{
		{name: "done", reply: `{"verdict":"done","reason":"all tests pass"}`, verdict: VerdictDone},
		{name: "continue", reply: `{"verdict":"continue","reason":"one file remains"}`, verdict: VerdictContinue},
		{name: "needs user", reply: `{"verdict":"needs_user","reason":"sign in"}`, verdict: VerdictNeedsUser},
		{name: "blocked", reply: `{"verdict":"blocked","reason":"impossible"}`, verdict: VerdictBlocked},
		{name: "code fence", reply: "```json\n{\"verdict\":\"done\",\"reason\":\"ok\"}\n```", verdict: VerdictDone},
		{name: "legacy true", reply: `{"done":true,"reason":"ok"}`, verdict: VerdictDone},
		{name: "legacy false", reply: `{"done":false,"reason":"nope"}`, verdict: VerdictContinue},
		{name: "wait downgraded", reply: `{"verdict":"wait","reason":"later"}`, verdict: VerdictContinue},
		{name: "unknown", reply: `{"verdict":"weird","reason":"?"}`, verdict: VerdictContinue},
		{name: "not json", reply: `all done!`, verdict: VerdictContinue, parse: true},
		{name: "empty", reply: ``, verdict: VerdictContinue, parse: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &judgeMockProvider{reply: tt.reply}
			res := Judge(context.Background(), p, "judge-model", JudgeConfig{Timeout: time.Second}, "goal", "response")
			if res.Verdict != tt.verdict || res.ParseFailed != tt.parse || res.TransportFailed {
				t.Fatalf("Judge() = %+v, want verdict=%s parse=%v", res, tt.verdict, tt.parse)
			}
			if p.calls != 1 {
				t.Fatalf("calls = %d, want 1", p.calls)
			}
			if p.lastModel != "judge-model" || len(p.lastMsgs) != 2 {
				t.Fatalf("request = model %q msgs %d", p.lastModel, len(p.lastMsgs))
			}
			if p.lastOpts["temperature"] != 0 {
				t.Fatalf("temperature = %#v, want 0", p.lastOpts["temperature"])
			}
		})
	}
}

func TestJudgeTransportFailureAndBounds(t *testing.T) {
	p := &judgeMockProvider{err: errors.New("network down")}
	res := Judge(context.Background(), p, "m", JudgeConfig{}, "goal", "response")
	if !res.TransportFailed || res.Verdict != VerdictContinue || !strings.HasPrefix(res.Reason, "judge error:") {
		t.Fatalf("transport failure result = %+v", res)
	}

	p = &judgeMockProvider{reply: `{"verdict":"done","reason":"` + strings.Repeat("r", 500) + `"}`}
	longGoal := strings.Repeat("g", 5000)
	longResp := strings.Repeat("a", 5000)
	res = Judge(context.Background(), p, "m", JudgeConfig{MaxGoalChars: 64, MaxTokens: 12}, longGoal, longResp)
	if res.Verdict != VerdictDone {
		t.Fatalf("long result = %+v", res)
	}
	if len(p.lastMsgs[1].Content) > 64+MaxResponseBytes+150 {
		t.Fatalf("prompt too large: %d", len(p.lastMsgs[1].Content))
	}
	if p.lastOpts["max_tokens"] != 12 {
		t.Fatalf("max_tokens = %#v", p.lastOpts["max_tokens"])
	}
	if len(res.Reason) > MaxReasonChars {
		t.Fatalf("reason not bounded: %d", len(res.Reason))
	}

	res = Judge(context.Background(), nil, "m", JudgeConfig{}, "goal", "response")
	if !res.TransportFailed {
		t.Fatalf("nil provider should be transport failure: %+v", res)
	}
}

func TestPromptHelpers(t *testing.T) {
	prompt := ContinuationPrompt("ship it")
	if !strings.HasPrefix(prompt, ContinuationPromptMarker) || !strings.Contains(prompt, "Goal: ship it") {
		t.Fatalf("continuation prompt = %q", prompt)
	}
	bg := BlockerGoal("g", "sign in")
	if !strings.Contains(bg, "sign in") || !strings.Contains(bg, "Goal: g") {
		t.Fatalf("blocker goal = %q", bg)
	}
	ev := BlockerEvidence(strings.Repeat("u", 5000), "resp")
	if len(ev) > 2*MaxBlockerEvidencePartBytes+100 {
		t.Fatalf("evidence too large: %d", len(ev))
	}
	if !strings.Contains(StatusLine(nil), "No active goal") {
		t.Fatalf("nil status = %q", StatusLine(nil))
	}
	if got := StatusLine(
		&State{Goal: "g", Status: StatusActive, TurnsUsed: 1, MaxTurns: 5},
	); !strings.Contains(
		got,
		"1/5 turns",
	) {
		t.Fatalf("active status = %q", got)
	}
}
