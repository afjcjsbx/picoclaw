package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/providers/common"
)

func TestBuildModelFailoverPayloadExtractsProviderMessage(t *testing.T) {
	httpErr := &common.HTTPError{
		StatusCode:  401,
		BodyPreview: `{"error":{"type":"authentication_error","message":"Invalid credential"}}`,
	}
	failErr := &providers.FailoverError{
		Reason:   providers.FailoverAuth,
		Provider: "opencode-go",
		Model:    "deepseek-v4.1-flash",
		Status:   401,
		Wrapped:  httpErr,
	}
	candidates := []providers.FallbackCandidate{
		{
			Provider:    "opencode-go",
			Model:       "deepseek-v4.1-flash",
			DisplayName: "deepseek-v4-1-flash-opencode-go",
		},
		{
			Provider:    "openrouter",
			Model:       "nvidia/nemotron-3-ultra-550b-a55b:free",
			DisplayName: "nvidia-nemotron-3-ultra-550b-free",
		},
	}
	attempts := []providers.FallbackAttempt{{
		Provider: "opencode-go",
		Model:    "deepseek-v4.1-flash",
		Error:    failErr,
		Reason:   failErr.Reason,
		Duration: 25 * time.Millisecond,
	}}

	payload := buildModelFailoverPayload(
		candidates,
		attempts,
		"openrouter",
		"nvidia/nemotron-3-ultra-550b-a55b:free",
		false,
	)
	if payload == nil {
		t.Fatal("expected a failover payload")
	}
	if len(payload.Failures) != 1 {
		t.Fatalf("failures = %d, want 1", len(payload.Failures))
	}
	failure := payload.Failures[0]
	if failure.DisplayName != "deepseek-v4-1-flash-opencode-go" {
		t.Fatalf("display name = %q", failure.DisplayName)
	}
	if failure.Reason != string(providers.FailoverAuth) {
		t.Fatalf("reason = %q, want auth", failure.Reason)
	}
	if failure.Status != 401 {
		t.Fatalf("status = %d, want 401", failure.Status)
	}
	if failure.Message != "Invalid credential" {
		t.Fatalf("message = %q, want Invalid credential", failure.Message)
	}
	if payload.fallbackLabel() != "nvidia-nemotron-3-ultra-550b-free" {
		t.Fatalf("fallback label = %q", payload.fallbackLabel())
	}
	summary := payload.summary()
	for _, want := range []string{"deepseek-v4-1-flash-opencode-go", "Invalid credential", "Switched to"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary = %q, want %q", summary, want)
		}
	}
}

func TestBuildModelFailoverPayloadMarksExhausted(t *testing.T) {
	payload := buildModelFailoverPayload(
		nil,
		[]providers.FallbackAttempt{{
			Provider: "openrouter",
			Model:    "some-model",
			Error:    errors.New("connection reset by peer"),
		}},
		"",
		"",
		true,
	)
	if payload == nil || !payload.Exhausted {
		t.Fatal("expected an exhausted payload")
	}
	if !strings.Contains(payload.summary(), "No fallback model succeeded") {
		t.Fatalf("summary = %q, want exhausted notice", payload.summary())
	}
}

func TestPublishPicoModelFailoverPublishesOncePerTurn(t *testing.T) {
	al, _, msgBus, _, cleanup := newTestAgentLoop(t)
	defer cleanup()
	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected default agent")
	}

	ts := &turnState{
		agent:      agent,
		agentID:    agent.ID,
		channel:    "pico",
		chatID:     "pico:test-chat",
		sessionKey: "test-session",
	}
	candidates := []providers.FallbackCandidate{{
		Provider:    "opencode-go",
		Model:       "deepseek-v4.1-flash",
		DisplayName: "deepseek-v4-1-flash-opencode-go",
	}}
	attempts := []providers.FallbackAttempt{{
		Provider: "opencode-go",
		Model:    "deepseek-v4.1-flash",
		Error: &providers.FailoverError{
			Reason:   providers.FailoverAuth,
			Provider: "opencode-go",
			Model:    "deepseek-v4.1-flash",
			Status:   401,
			Wrapped:  errors.New("API request failed: Status: 401"),
		},
		Reason: providers.FailoverAuth,
	}}

	al.publishPicoModelFailover(
		context.Background(),
		ts,
		candidates,
		attempts,
		"openrouter",
		"fallback-model",
		false,
	)

	var outbound bus.OutboundMessage
	select {
	case outbound = <-msgBus.OutboundChan():
	case <-time.After(time.Second):
		t.Fatal("expected a model failover notice")
	}
	if got := outbound.Context.Raw[metadataKeyMessageKind]; got != messageKindModelFailover {
		t.Fatalf("message kind = %q, want %q", got, messageKindModelFailover)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(outbound.Context.Raw[metadataKeyModelFailover]), &decoded); err != nil {
		t.Fatalf("decode failover payload: %v", err)
	}
	if _, ok := decoded["failures"]; !ok {
		t.Fatalf("payload = %#v, want failures", decoded)
	}

	al.publishPicoModelFailover(
		context.Background(),
		ts,
		candidates,
		attempts,
		"openrouter",
		"fallback-model",
		false,
	)
	select {
	case duplicate := <-msgBus.OutboundChan():
		t.Fatalf("unexpected duplicate failover notice: %#v", duplicate.Context.Raw)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestPublishPicoModelFailoverSkipsOtherChannels(t *testing.T) {
	al, _, msgBus, _, cleanup := newTestAgentLoop(t)
	defer cleanup()
	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected default agent")
	}

	ts := &turnState{
		agent:      agent,
		agentID:    agent.ID,
		channel:    "telegram",
		chatID:     "chat-1",
		sessionKey: "test-session",
	}
	al.publishPicoModelFailover(
		context.Background(),
		ts,
		nil,
		[]providers.FallbackAttempt{{
			Provider: "openrouter",
			Model:    "some-model",
			Error:    errors.New("provider exploded"),
		}},
		"",
		"",
		true,
	)

	select {
	case outbound := <-msgBus.OutboundChan():
		t.Fatalf("unexpected failover notice on non-pico channel: %#v", outbound)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestProcessMessage_PicoFallbackPublishesModelFailoverCard(t *testing.T) {
	workspace := t.TempDir()

	primaryServer := httptest.NewServer(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{
					"type":    "authentication_error",
					"message": "Invalid credential",
				},
			})
		}),
	)
	defer primaryServer.Close()

	fallbackCalls := 0
	fallbackServer := newStrictChatCompletionTestServer(
		t, "fallback", "gemma-3-27b-it", "fallback reply", &fallbackCalls,
	)
	defer fallbackServer.Close()

	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:           workspace,
				ModelName:           "primary",
				ModelFallbacks:      []string{"fallback"},
				MaxTokens:           4096,
				MaxToolIterations:   3,
				MaxLLMRetries:       1,
				LLMRetryBackoffSecs: 1,
			},
		},
		ModelList: []*config.ModelConfig{
			{
				ModelName: "primary",
				Model:     "openrouter/deepseek/deepseek-v4.1-flash-1017",
				APIBase:   primaryServer.URL,
				APIKeys:   config.SimpleSecureStrings("primary-key"),
				Workspace: workspace,
			},
			{
				ModelName: "fallback",
				Model:     "openrouter/gemma-3-27b-it",
				APIBase:   fallbackServer.URL,
				APIKeys:   config.SimpleSecureStrings("fallback-key"),
				Workspace: workspace,
			},
		},
	}

	provider, _, err := providers.CreateProvider(cfg)
	if err != nil {
		t.Fatalf("CreateProvider() error = %v", err)
	}
	msgBus := bus.NewMessageBus()
	al := NewAgentLoop(cfg, msgBus, provider)
	defer al.Close()
	helper := testHelper{al: al}

	response := helper.executeAndGetResponse(t, context.Background(), bus.InboundMessage{
		Channel:  "pico",
		SenderID: "user1",
		ChatID:   "pico:chat1",
		Content:  "hi",
	})
	if response != "fallback reply" {
		t.Fatalf("response = %q, want fallback reply", response)
	}
	if fallbackCalls != 1 {
		t.Fatalf("fallback calls = %d, want 1", fallbackCalls)
	}

	deadline := time.After(time.Second)
	for {
		select {
		case outbound := <-msgBus.OutboundChan():
			if outbound.Context.Raw[metadataKeyMessageKind] != messageKindModelFailover {
				continue
			}
			var decoded map[string]any
			if err := json.Unmarshal(
				[]byte(outbound.Context.Raw[metadataKeyModelFailover]),
				&decoded,
			); err != nil {
				t.Fatalf("decode failover payload: %v", err)
			}
			failures, ok := decoded["failures"].([]any)
			if !ok || len(failures) != 1 {
				t.Fatalf("failures = %#v, want one", decoded["failures"])
			}
			return
		case <-deadline:
			t.Fatal("expected model failover card in the Web UI stream")
		}
	}
}
