package agent

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func newHookLoopConfig(workspace string, hooks config.HooksConfig) *config.Config {
	return &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         workspace,
				ModelName:         "test-model",
				MaxTokens:         4096,
				MaxToolIterations: 10,
			},
		},
		Hooks: hooks,
	}
}

func newReloadableHookLoop(
	t *testing.T,
	provider *llmHookTestProvider,
	hooks config.HooksConfig,
) (*AgentLoop, *config.Config) {
	t.Helper()

	cfg := newHookLoopConfig(t.TempDir(), hooks)
	return NewAgentLoop(cfg, bus.NewMessageBus(), provider), cfg
}

func newConfiguredHookLoop(t *testing.T, provider *llmHookTestProvider, hooks config.HooksConfig) *AgentLoop {
	t.Helper()

	al, _ := newReloadableHookLoop(t, provider, hooks)
	return al
}

func TestAgentLoop_ProcessDirectWithChannel_AutoMountsProcessHook(t *testing.T) {
	provider := &llmHookTestProvider{}
	eventLog := filepath.Join(t.TempDir(), "events.log")

	al := newConfiguredHookLoop(t, provider, config.HooksConfig{
		Enabled: true,
		Processes: map[string]config.ProcessHookConfig{
			"ipc-auto": {
				Enabled: true,
				Command: processHookHelperCommand(),
				Env: map[string]string{
					"PICOCLAW_HOOK_HELPER":    "1",
					"PICOCLAW_HOOK_MODE":      "rewrite",
					"PICOCLAW_HOOK_EVENT_LOG": eventLog,
				},
				Observe:   []string{"turn_end"},
				Intercept: []string{"before_llm", "after_llm"},
			},
		},
	})
	defer al.Close()

	resp, err := al.ProcessDirectWithChannel(context.Background(), "hello", "session-1", "cli", "direct")
	if err != nil {
		t.Fatalf("ProcessDirectWithChannel failed: %v", err)
	}
	if resp != "provider content|ipc" {
		t.Fatalf("expected process-hooked content, got %q", resp)
	}

	provider.mu.Lock()
	lastModel := provider.lastModel
	provider.mu.Unlock()
	if lastModel != "process-model" {
		t.Fatalf("expected process model, got %q", lastModel)
	}

	waitForFileContains(t, eventLog, "agent.turn.end")
}

func TestProcessHookObserveKindsFromConfigAcceptsRuntimeNames(t *testing.T) {
	kinds, enabled, err := processHookObserveKindsFromConfig([]string{
		"tool_exec_start",
		"agent.tool.exec_end",
		"post_compaction",
		"gateway.ready",
		"mcp.server.failed",
	})
	if err != nil {
		t.Fatalf("processHookObserveKindsFromConfig failed: %v", err)
	}
	if !enabled {
		t.Fatal("expected observe to be enabled")
	}

	want := []string{
		"agent.tool.exec_start",
		"agent.tool.exec_end",
		"agent.context.compress",
		"agent.session.summarize",
		"gateway.ready",
		"mcp.server.failed",
	}
	if !slices.Equal(kinds, want) {
		t.Fatalf("observe kinds = %v, want %v", kinds, want)
	}
}

func TestProcessHookOptionsFromConfigAcceptsLifecycleStages(t *testing.T) {
	opts, err := processHookOptionsFromConfig(config.ProcessHookConfig{
		Enabled: true,
		Command: []string{"echo"},
		Intercept: []string{
			"session_start",
			"session_end",
			"before_compact",
			"after_compact",
		},
	})
	if err != nil {
		t.Fatalf("processHookOptionsFromConfig failed: %v", err)
	}
	wantStages := []string{"session_start", "session_end", "before_compact", "after_compact"}
	if !slices.Equal(opts.InterceptStages, wantStages) {
		t.Fatalf("lifecycle stages = %v, want %v", opts.InterceptStages, wantStages)
	}

	kinds, enabled, err := processHookObserveKindsFromConfig([]string{
		"session_start",
		"session_end",
		"before_compact",
		"after_compact",
	})
	if err != nil {
		t.Fatalf("processHookObserveKindsFromConfig failed: %v", err)
	}
	if !enabled {
		t.Fatal("expected lifecycle observe enabled")
	}
	want := []string{
		"agent.session.start",
		"agent.session.end",
		"agent.compact.before",
		"agent.compact.after",
	}
	if !slices.Equal(kinds, want) {
		t.Fatalf("observe kinds = %v, want %v", kinds, want)
	}
}

func TestProcessHookOptionsFromConfigMarksCompletedOnly(t *testing.T) {
	opts, err := processHookOptionsFromConfig(config.ProcessHookConfig{
		Enabled: true,
		Command: []string{"echo"},
		Observe: []string{"turn_completed"},
	})
	if err != nil {
		t.Fatalf("processHookOptionsFromConfig failed: %v", err)
	}
	if !opts.Observe {
		t.Fatal("expected observe enabled")
	}
	if !opts.CompletedOnly {
		t.Fatal("expected CompletedOnly for turn_completed alias")
	}

	raw, err := processHookOptionsFromConfig(config.ProcessHookConfig{
		Enabled: true,
		Command: []string{"echo"},
		Observe: []string{"agent.turn.end"},
	})
	if err != nil {
		t.Fatalf("processHookOptionsFromConfig failed: %v", err)
	}
	if raw.CompletedOnly {
		t.Fatal("did not expect CompletedOnly for raw agent.turn.end")
	}
}

func TestBuildConfiguredHooksPropagatesFailOpen(t *testing.T) {
	provider := &llmHookTestProvider{}
	al := newConfiguredHookLoop(t, provider, config.HooksConfig{
		Enabled: true,
		Processes: map[string]config.ProcessHookConfig{
			"ipc-fail-open": {
				Enabled:   true,
				Command:   processHookHelperCommand(),
				Env:       map[string]string{"PICOCLAW_HOOK_HELPER": "1"},
				Intercept: []string{"before_tool"},
				FailOpen:  true,
			},
			"ipc-fail-closed": {
				Enabled:   true,
				Command:   processHookHelperCommand(),
				Env:       map[string]string{"PICOCLAW_HOOK_HELPER": "1"},
				Intercept: []string{"before_tool"},
			},
		},
	})
	defer al.Close()

	regs, err := al.buildConfiguredHooks(context.Background(), al.cfg)
	if err != nil {
		t.Fatalf("buildConfiguredHooks() error = %v", err)
	}
	defer closeHookRegistrations(regs)
	if len(regs) != 2 {
		t.Fatalf("buildConfiguredHooks() returned %d registrations, want 2", len(regs))
	}
	byName := make(map[string]HookRegistration, len(regs))
	for _, reg := range regs {
		byName[reg.Name] = reg
	}
	if !byName["ipc-fail-open"].FailOpen {
		t.Fatal("ipc-fail-open registration FailOpen = false, want true")
	}
	if byName["ipc-fail-closed"].FailOpen {
		t.Fatal("ipc-fail-closed registration FailOpen = true, want false (fail-closed default)")
	}
}

func TestAgentLoop_ProcessDirectWithChannel_InvalidConfiguredHookFails(t *testing.T) {
	provider := &llmHookTestProvider{}
	al := newConfiguredHookLoop(t, provider, config.HooksConfig{
		Enabled: true,
		Processes: map[string]config.ProcessHookConfig{
			"bad-hook": {
				Enabled:   true,
				Command:   processHookHelperCommand(),
				Intercept: []string{"not_supported"},
			},
		},
	})
	defer al.Close()

	_, err := al.ProcessDirectWithChannel(context.Background(), "hello", "session-1", "cli", "direct")
	if err == nil {
		t.Fatal("expected invalid configured hook error")
	}
}
