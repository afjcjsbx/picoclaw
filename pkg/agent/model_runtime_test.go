package agent

import (
	"context"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func TestModelRuntimeBuilderUsesFactoryForFallbackCandidates(t *testing.T) {
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Provider:  "openai",
				ModelName: "primary",
			},
		},
		ModelList: []*config.ModelConfig{
			{
				ModelName: "primary",
				Provider:  "openai",
				Model:     "primary",
				APIKeys:   config.SimpleSecureStrings("sk-primary"),
			},
			{
				ModelName: "fallback",
				Provider:  "openrouter",
				Model:     "fallback",
				APIKeys:   config.SimpleSecureStrings("sk-fallback"),
			},
		},
	}

	var created []string
	factory := func(modelCfg *config.ModelConfig) (providers.LLMProvider, string, error) {
		created = append(created, modelCfg.ModelName)
		return &recordingProvider{}, modelCfg.Provider, nil
	}

	runtime, err := newModelRuntimeBuilder(cfg, &cfg.Agents.Defaults, t.TempDir(), factory).
		build("primary", []string{"fallback"})
	if err != nil {
		t.Fatalf("build() error = %v", err)
	}
	if len(runtime.candidates) != 2 {
		t.Fatalf("len(candidates) = %d, want 2", len(runtime.candidates))
	}
	if got := runtime.candidateProviders[candidateProviderKey(runtime.candidates[1])]; got == nil {
		t.Fatal("fallback candidate provider was not created")
	}
	if len(created) != 2 || created[0] != "primary" || created[1] != "fallback" {
		t.Fatalf("factory calls = %v, want [primary fallback]", created)
	}
}

func TestModelCommandAppliesRuntimeLimits(t *testing.T) {
	fixture := newSelfToolTestLoop(t, false, false)
	temperature := 0.2
	fixture.cfg.ModelList[1].MaxTokens = 2048
	fixture.cfg.ModelList[1].ContextWindow = 32000
	fixture.cfg.ModelList[1].Temperature = &temperature
	fixture.cfg.ModelList[1].ThinkingLevel = "high"

	opts := processOptions{Dispatch: DispatchRequest{SessionKey: "session-limits"}}
	rt := fixture.loop.buildCommandsRuntime(context.Background(), fixture.agent, &opts, "cli")
	if _, err := rt.SwitchModel("alt-model"); err != nil {
		t.Fatalf("SwitchModel() error = %v", err)
	}

	if fixture.agent.Model != "alt-model" {
		t.Fatalf("agent.Model = %q, want alt-model", fixture.agent.Model)
	}
	if fixture.agent.MaxTokens != 2048 {
		t.Fatalf("agent.MaxTokens = %d, want 2048", fixture.agent.MaxTokens)
	}
	if fixture.agent.ContextWindow != 32000 {
		t.Fatalf("agent.ContextWindow = %d, want 32000", fixture.agent.ContextWindow)
	}
	if fixture.agent.ContextWindowKnown != true {
		t.Fatal("agent.ContextWindowKnown = false, want true")
	}
	if fixture.agent.Temperature != temperature {
		t.Fatalf("agent.Temperature = %v, want %v", fixture.agent.Temperature, temperature)
	}
	if fixture.agent.ThinkingLevel != ThinkingHigh {
		t.Fatalf("agent.ThinkingLevel = %q, want %q", fixture.agent.ThinkingLevel, ThinkingHigh)
	}
	wantLimits := resolveModelLimits(&fixture.cfg.Agents.Defaults, fixture.cfg.ModelList[1])
	if fixture.agent.MaxInlineResultRunes != wantLimits.inlineBudget {
		t.Fatalf(
			"agent.MaxInlineResultRunes = %d, want %d",
			fixture.agent.MaxInlineResultRunes,
			wantLimits.inlineBudget,
		)
	}
	if fixture.agent.ToolTurnBudgetRunes != wantLimits.turnBudget {
		t.Fatalf(
			"agent.ToolTurnBudgetRunes = %d, want %d",
			fixture.agent.ToolTurnBudgetRunes,
			wantLimits.turnBudget,
		)
	}
}

func TestModelCommandPreservesImageAndLightProviders(t *testing.T) {
	fixture := newSelfToolTestLoop(t, false, false)
	imageCandidate := providers.FallbackCandidate{
		Provider:    "openai",
		Model:       "image-model",
		DisplayName: "image-model",
	}
	lightCandidate := providers.FallbackCandidate{
		Provider:    "openai",
		Model:       "light-model",
		DisplayName: "light-model",
	}
	compactionCandidate := providers.FallbackCandidate{
		Provider:    "openai",
		Model:       "compaction-model",
		DisplayName: "compaction-model",
	}
	imageProvider := &recordingProvider{}
	lightProvider := &recordingProvider{}
	compactionProvider := &recordingProvider{}
	fixture.agent.ImageCandidates = []providers.FallbackCandidate{imageCandidate}
	fixture.agent.LightCandidates = []providers.FallbackCandidate{lightCandidate}
	fixture.agent.CompactionCandidates = []providers.FallbackCandidate{compactionCandidate}
	fixture.agent.CandidateProviders = map[string]providers.LLMProvider{
		candidateProviderKey(imageCandidate):      imageProvider,
		candidateProviderKey(lightCandidate):      lightProvider,
		candidateProviderKey(compactionCandidate): compactionProvider,
	}

	opts := processOptions{Dispatch: DispatchRequest{SessionKey: "session-extra-providers"}}
	rt := fixture.loop.buildCommandsRuntime(context.Background(), fixture.agent, &opts, "cli")
	if _, err := rt.SwitchModel("alt-model"); err != nil {
		t.Fatalf("SwitchModel() error = %v", err)
	}

	if got := fixture.agent.CandidateProviders[candidateProviderKey(imageCandidate)]; got != imageProvider {
		t.Fatalf("image provider = %T, want the existing instance", got)
	}
	if got := fixture.agent.CandidateProviders[candidateProviderKey(lightCandidate)]; got != lightProvider {
		t.Fatalf("light provider = %T, want the existing instance", got)
	}
	if got := fixture.agent.CandidateProviders[candidateProviderKey(compactionCandidate)]; got != compactionProvider {
		t.Fatalf("compaction provider = %T, want the existing instance", got)
	}
}
