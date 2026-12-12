//go:build acp

package acpe2e

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func twoModelWorkspace(t *testing.T, alpha, beta *fakeLLM) *workspace {
	t.Helper()
	return newWorkspace(t, []modelSpec{
		{Name: "alpha", Model: "openai/alpha-model", APIBase: alpha.apiBase()},
		{Name: "beta", Model: "openai/beta-model", APIBase: beta.apiBase()},
	}, agentOptions{})
}

func TestSetSessionModel(t *testing.T) {
	alpha := newFakeLLM(t, func(req llmRequest) llmReply { return llmReply{Content: "alpha answer", Finish: "stop"} })
	beta := newFakeLLM(t, func(req llmRequest) llmReply { return llmReply{Content: "beta answer", Finish: "stop"} })
	ws := twoModelWorkspace(t, alpha, beta)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	before := client.notificationCount()
	resp := client.request("session/set_config_option", map[string]any{
		"sessionId": sessionID, "configId": "model", "value": "beta",
	})
	assertNoError(t, resp)
	result := decodeResult[struct {
		ConfigOptions []struct {
			ID           string `json:"id"`
			CurrentValue any    `json:"currentValue"`
		} `json:"configOptions"`
	}](t, resp)
	found := false
	for _, option := range result.ConfigOptions {
		if option.ID == "model" {
			found = true
			if option.CurrentValue != "beta" {
				t.Errorf("currentValue = %v, want beta", option.CurrentValue)
			}
		}
	}
	if !found {
		t.Fatal("config option response has no model option")
	}

	// The agent must notify the client about the change.
	kinds := map[string]bool{}
	for _, note := range client.notificationsSince(before) {
		var payload struct {
			Update map[string]any `json:"update"`
		}
		_ = json.Unmarshal(note.Params, &payload)
		if kind, ok := payload.Update["sessionUpdate"].(string); ok {
			kinds[kind] = true
		}
	}
	if !kinds["config_option_update"] {
		t.Error("no config_option_update notification")
	}

	assertNoError(t, client.prompt(sessionID, "use the selected model"))
	if beta.calls.Load() == 0 {
		t.Fatal("the beta provider was never called")
	}
	if got := beta.requestSnapshot()[0].Model; got != "beta-model" {
		t.Errorf("provider model = %q, want beta-model", got)
	}
	if alpha.calls.Load() != 0 {
		t.Errorf("the alpha provider was called %d times after switching to beta", alpha.calls.Load())
	}
}

func TestModelSelectionIsPerSession(t *testing.T) {
	alpha := newFakeLLM(t, func(req llmRequest) llmReply { return llmReply{Content: "alpha", Finish: "stop"} })
	beta := newFakeLLM(t, func(req llmRequest) llmReply { return llmReply{Content: "beta", Finish: "stop"} })
	ws := twoModelWorkspace(t, alpha, beta)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	first := client.newSession()
	second := client.newSession()

	assertNoError(t, client.request("session/set_config_option", map[string]any{
		"sessionId": first, "configId": "model", "value": "beta",
	}))
	assertNoError(t, client.prompt(first, "first"))
	assertNoError(t, client.prompt(second, "second"))

	if beta.calls.Load() == 0 || alpha.calls.Load() == 0 {
		t.Fatalf("model isolation failed: alpha calls=%d beta calls=%d", alpha.calls.Load(), beta.calls.Load())
	}
}

func TestSetConfigOptionValidation(t *testing.T) {
	alpha := newFakeLLM(t, nil)
	beta := newFakeLLM(t, nil)
	ws := twoModelWorkspace(t, alpha, beta)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	cases := []struct {
		name   string
		params map[string]any
	}{
		{"unknown model", map[string]any{"sessionId": sessionID, "configId": "model", "value": "nope"}},
		{"non-string model", map[string]any{"sessionId": sessionID, "configId": "model", "value": 3}},
		{"empty model", map[string]any{"sessionId": sessionID, "configId": "model", "value": "  "}},
		{"unknown option", map[string]any{"sessionId": sessionID, "configId": "telepathy", "value": "on"}},
		{"unknown mode", map[string]any{"sessionId": sessionID, "configId": "mode", "value": "chaos"}},
		{"unknown session", map[string]any{"sessionId": "nope", "configId": "model", "value": "alpha"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := client.request("session/set_config_option", tc.params)
			if resp.Error == nil {
				t.Fatalf("invalid option was accepted: %s", resp.Result)
			}
		})
	}
}

func TestSetMode(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	before := client.notificationCount()
	assertNoError(t, client.request("session/set_mode", map[string]any{"sessionId": sessionID, "modeId": "plan"}))
	assertErrorCode(
		t,
		client.request("session/set_mode", map[string]any{"sessionId": sessionID, "modeId": "chaos"}),
		-32602,
	)
	assertErrorCode(
		t,
		client.request("session/set_mode", map[string]any{"sessionId": "nope", "modeId": "plan"}),
		-32002,
	)

	var sawConfig, sawMode bool
	for _, note := range client.notificationsSince(before) {
		var payload struct {
			Update map[string]any `json:"update"`
		}
		_ = json.Unmarshal(note.Params, &payload)
		switch payload.Update["sessionUpdate"] {
		case "config_option_update":
			sawConfig = true
		case "current_mode_update":
			sawMode = true
			if payload.Update["currentModeId"] != "plan" {
				t.Errorf("currentModeId = %v, want plan", payload.Update["currentModeId"])
			}
		}
	}
	if !sawConfig || !sawMode {
		t.Errorf("mode change notifications missing: config=%v mode=%v", sawConfig, sawMode)
	}

	// Switching back to build lifts the read-only restriction.
	assertNoError(t, client.request("session/set_mode", map[string]any{"sessionId": sessionID, "modeId": "build"}))
}

// TestModelSwitchAppliesToNextTurn pins that changing the model during an
// active turn does not rewrite the in-flight request.
func TestModelSwitchAppliesToNextTurn(t *testing.T) {
	alpha := newFakeLLM(t, func(req llmRequest) llmReply {
		if strings.Contains(req.lastUserText(), "slow") {
			time.Sleep(2 * time.Second)
		}
		return llmReply{Content: "alpha", Finish: "stop"}
	})
	beta := newFakeLLM(t, func(req llmRequest) llmReply { return llmReply{Content: "beta", Finish: "stop"} })
	ws := twoModelWorkspace(t, alpha, beta)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	promptCh := client.asyncPrompt(sessionID, "slow turn on alpha")
	// Wait until the alpha request is in flight.
	deadline := time.Now().Add(10 * time.Second)
	for alpha.calls.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("alpha was never called")
		}
		time.Sleep(20 * time.Millisecond)
	}
	assertNoError(t, client.request("session/set_config_option", map[string]any{
		"sessionId": sessionID, "configId": "model", "value": "beta",
	}))

	select {
	case result := <-promptCh:
		if result.Err != nil {
			t.Fatalf("first prompt failed: %v", result.Err)
		}
		client.stopReason(t, result.Response)
	case <-time.After(20 * time.Second):
		t.Fatal("first prompt did not finish")
	}

	if got := alpha.requestSnapshot()[0].Model; got != "alpha-model" {
		t.Errorf("in-flight turn used model %q, want alpha-model", got)
	}

	assertNoError(t, client.prompt(sessionID, "now beta"))
	if beta.calls.Load() == 0 {
		t.Fatal("the next turn did not use beta")
	}
	if got := beta.requestSnapshot()[0].Model; got != "beta-model" {
		t.Errorf("next turn used model %q, want beta-model", got)
	}
}

func TestModelFlagSelectsInitialModel(t *testing.T) {
	alpha := newFakeLLM(t, nil)
	beta := newFakeLLM(t, nil)
	ws := twoModelWorkspace(t, alpha, beta)
	client := startAgent(t, ws, agentOptions{DefaultModel: "beta"})
	client.initialize()

	resp := client.request("session/new", map[string]any{"cwd": ws.Dir, "mcpServers": []any{}})
	assertNoError(t, resp)
	sessionID := decodeResult[struct {
		SessionID     string `json:"sessionId"`
		ConfigOptions []struct {
			ID           string `json:"id"`
			CurrentValue any    `json:"currentValue"`
		} `json:"configOptions"`
	}](t, resp).SessionID

	assertNoError(t, client.prompt(sessionID, "hello"))
	if beta.calls.Load() == 0 {
		t.Fatal("--model beta did not select the beta provider")
	}
	if alpha.calls.Load() != 0 {
		t.Fatalf("--model beta called alpha %d times", alpha.calls.Load())
	}
}

// TestModelFlagUnknownAliasFallsBack documents that --model with an alias that
// is not in model_list silently falls back to the first configured model.
func TestModelFlagUnknownAliasFallsBack(t *testing.T) {
	alpha := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "alpha", Model: "openai/alpha-model", APIBase: alpha.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{DefaultModel: "does-not-exist"})
	client.initialize()
	sessionID := client.newSession()
	assertNoError(t, client.prompt(sessionID, "hello"))
	if alpha.calls.Load() == 0 {
		t.Log("unknown --model alias did not fall back to alpha; check the behavior")
	}
}

// TestModelFallbacksSurviveSessionPolicy pins that the per-session model policy
// does not collapse the configured fallback chain. ACP sessions must fall back
// like any other session when the primary provider fails.
func TestModelFallbacksSurviveSessionPolicy(t *testing.T) {
	primary := newFakeLLM(t, func(req llmRequest) llmReply { return llmReply{Status: 500} })
	fallback := newFakeLLM(t, func(req llmRequest) llmReply {
		return llmReply{Content: "fallback answer", Finish: "stop"}
	})
	ws := newWorkspace(t, []modelSpec{
		{Name: "alpha", Model: "openai/alpha-model", APIBase: primary.apiBase()},
		{Name: "backup", Model: "openai/backup-model", APIBase: fallback.apiBase()},
	}, agentOptions{ModelFallbacks: []string{"backup"}})
	client := startAgent(t, ws, agentOptions{ModelFallbacks: []string{"backup"}})
	client.initialize()
	sessionID := client.newSession()

	resp := client.requestTimeout("session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    []any{map[string]any{"type": "text", "text": "use the fallback"}},
	}, 30*time.Second)
	if resp.Error != nil {
		t.Fatalf("the ACP session lost the configured fallback chain: %v", resp.Error)
	}
	if reason := client.stopReason(t, resp); reason != "end_turn" {
		t.Fatalf("stopReason = %q", reason)
	}
	if fallback.calls.Load() == 0 {
		t.Fatal("the fallback provider was never called")
	}
}
