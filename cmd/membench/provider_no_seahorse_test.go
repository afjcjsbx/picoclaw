//go:build no_seahorse || mipsle || netbsd || (freebsd && arm)

package main

import (
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/agent"
	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func TestSeahorseModeRejectsLegacyFallback(t *testing.T) {
	opts := evalOptions{
		budget:    4000,
		maxTokens: 512,
		answer: LLMClientOptions{
			Model: "test-model", BaseURL: "http://127.0.0.1:1/v1", APIKey: "k",
		},
	}
	cfg := buildBenchConfig(t.TempDir(), modeSeahorse, opts)
	msgBus := bus.NewMessageBus()
	al := agent.NewAgentLoop(cfg, msgBus, &fakeProvider{resp: &providers.LLMResponse{Content: "ok"}})
	defer func() {
		al.Close()
		msgBus.Close()
	}()
	err := ensureBenchContextManager(al, modeSeahorse)
	if err == nil {
		t.Fatal("expected seahorse mode to reject the legacy fallback")
	}
	if !strings.Contains(err.Error(), "seahorse context manager is unavailable") {
		t.Fatalf("unexpected error: %v", err)
	}
}
