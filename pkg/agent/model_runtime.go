package agent

import (
	"fmt"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// providerFactory creates the provider for a resolved model config. It matches
// AgentLoop.providerFactory so tests and hosted runtimes can substitute
// provider construction in every model-switching path.
type providerFactory func(*config.ModelConfig) (providers.LLMProvider, string, error)

// modelLimits are the request and context limits derived from a model entry.
// They are recomputed whenever the active model changes so token accounting
// and tool-result budgets never stay tied to the previous model.
type modelLimits struct {
	thinkingLevel      ThinkingLevel
	thinkingConfigured bool
	maxTokens          int
	temperature        float64
	contextWindow      int
	contextWindowKnown bool
	inlineBudget       int
	turnBudget         int
}

func resolveModelLimits(defaults *config.AgentDefaults, modelCfg *config.ModelConfig) modelLimits {
	maxTokens := resolveMaxTokens(defaults, modelCfg)
	contextWindow := resolveContextWindow(defaults, modelCfg, maxTokens)
	contextWindowKnown := resolveContextWindowKnown(defaults, modelCfg)
	inlineBudget, turnBudget := toolshared.ResultBudgets(contextWindow, contextWindowKnown)

	var thinkingLevelStr string
	if modelCfg != nil {
		thinkingLevelStr = modelCfg.ThinkingLevel
	}
	return modelLimits{
		thinkingLevel:      parseThinkingLevel(thinkingLevelStr),
		thinkingConfigured: isConfiguredThinkingLevel(thinkingLevelStr),
		maxTokens:          maxTokens,
		temperature:        resolveTemperature(defaults, modelCfg),
		contextWindow:      contextWindow,
		contextWindowKnown: contextWindowKnown,
		inlineBudget:       inlineBudget,
		turnBudget:         turnBudget,
	}
}

// modelRuntime is the provider state for one resolved model: its primary
// provider, fallback candidates and the instances that serve them. It is
// independent of AgentInstance so the same construction can back a session
// override, a live /model switch, or the initial agent.
type modelRuntime struct {
	model              string
	provider           providers.LLMProvider
	candidates         []providers.FallbackCandidate
	candidateProviders map[string]providers.LLMProvider
	modelLimits
}

// modelRuntimeBuilder resolves a model and creates every provider it needs.
// The zero factory uses providers.CreateProviderFromConfig.
type modelRuntimeBuilder struct {
	cfg       *config.Config
	defaults  *config.AgentDefaults
	workspace string
	factory   providerFactory
}

func newModelRuntimeBuilder(
	cfg *config.Config,
	defaults *config.AgentDefaults,
	workspace string,
	factory providerFactory,
) modelRuntimeBuilder {
	if defaults == nil && cfg != nil {
		defaults = &cfg.Agents.Defaults
	}
	return modelRuntimeBuilder{
		cfg:       cfg,
		defaults:  defaults,
		workspace: workspace,
		factory:   factory,
	}
}

// build resolves model and its fallbacks, then creates the primary provider
// and one provider per fallback candidate. Extra candidate groups (image and
// light models) can be added to the same provider map.
func (b modelRuntimeBuilder) build(
	model string,
	fallbacks []string,
	extras ...[]providers.FallbackCandidate,
) (*modelRuntime, error) {
	if b.cfg == nil {
		return nil, fmt.Errorf("config is nil")
	}
	if b.defaults == nil {
		return nil, fmt.Errorf("agent defaults are nil")
	}

	candidates := resolveModelCandidates(b.cfg, b.defaults.Provider, model, fallbacks)
	if len(candidates) == 0 {
		return nil, fmt.Errorf("model %q did not resolve to any provider candidates", model)
	}
	primaryCfg, err := resolvedCandidateModelConfig(b.cfg, candidates[0], b.workspace)
	if err != nil {
		return nil, err
	}
	provider, err := b.createProvider(primaryCfg)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize model %q: %w", model, err)
	}

	runtime := b.runtime(model, primaryCfg, provider, candidates)
	for _, extra := range extras {
		b.addCandidateProviders(runtime, extra)
	}
	return runtime, nil
}

// runtime assembles the runtime around an already chosen primary provider.
// NewAgentInstance uses it because the injected provider can win over the
// configured primary without making provider creation a startup error.
func (b modelRuntimeBuilder) runtime(
	model string,
	primaryCfg *config.ModelConfig,
	provider providers.LLMProvider,
	candidates []providers.FallbackCandidate,
) *modelRuntime {
	runtime := &modelRuntime{
		model:              model,
		provider:           provider,
		candidates:         candidates,
		candidateProviders: make(map[string]providers.LLMProvider),
		modelLimits:        resolveModelLimits(b.defaults, primaryCfg),
	}
	if len(candidates) > 1 {
		b.addCandidateProviders(runtime, candidates[1:])
	}
	return runtime
}

// addCandidateProviders gives candidates their own provider when they cannot
// inherit the primary one, then fills in the rest from model_list.
func (b modelRuntimeBuilder) addCandidateProviders(
	runtime *modelRuntime,
	candidates []providers.FallbackCandidate,
) {
	if runtime == nil || b.cfg == nil || len(candidates) == 0 {
		return
	}
	if len(runtime.candidates) > 0 {
		inheritPrimaryProviderForCandidates(
			b.cfg,
			b.workspace,
			runtime.candidates[0],
			candidates,
			runtime.provider,
			runtime.candidateProviders,
		)
	}
	populateCandidateProviders(b.cfg, b.workspace, candidates, runtime.candidateProviders, b.factory)
}

func (b modelRuntimeBuilder) createProvider(modelCfg *config.ModelConfig) (providers.LLMProvider, error) {
	return createProviderWithFactory(b.factory, modelCfg)
}

func createProviderWithFactory(
	factory providerFactory,
	modelCfg *config.ModelConfig,
) (providers.LLMProvider, error) {
	if factory == nil {
		factory = providers.CreateProviderFromConfig
	}
	provider, _, err := factory(modelCfg)
	if err != nil {
		return nil, err
	}
	if provider == nil {
		return nil, fmt.Errorf("provider is unavailable")
	}
	return provider, nil
}

// setOn copies the runtime onto an agent. The caller must hold the agent's
// model lock or own the agent exclusively.
func (r *modelRuntime) setOn(agent *AgentInstance) {
	if r == nil || agent == nil {
		return
	}
	agent.Model = r.model
	agent.Provider = r.provider
	agent.Candidates = append([]providers.FallbackCandidate(nil), r.candidates...)
	agent.CandidateProviders = r.candidateProviders
	agent.ThinkingLevel = r.thinkingLevel
	agent.ThinkingLevelConfigured = r.thinkingConfigured
	agent.MaxTokens = r.maxTokens
	agent.Temperature = r.temperature
	agent.ContextWindow = r.contextWindow
	agent.ContextWindowKnown = r.contextWindowKnown
	agent.MaxInlineResultRunes = r.inlineBudget
	agent.ToolTurnBudgetRunes = r.turnBudget
}

func (r *modelRuntime) closeProviders() {
	if r == nil {
		return
	}
	providersToClose := make([]providers.LLMProvider, 0, 1+len(r.candidateProviders))
	providersToClose = append(providersToClose, r.provider)
	for _, provider := range r.candidateProviders {
		providersToClose = append(providersToClose, provider)
	}
	closeUniqueStatefulProviders(providersToClose...)
}

// preserveExtraCandidateProviders keeps the image, light, compaction,
// summarizer and subagent model providers already initialized on an agent when
// its primary runtime is replaced.
func preserveExtraCandidateProviders(agent *AgentInstance, runtime *modelRuntime) {
	if agent == nil || runtime == nil {
		return
	}
	for _, candidates := range [][]providers.FallbackCandidate{
		agent.ImageCandidates,
		agent.LightCandidates,
		agent.CompactionCandidates,
		agent.SummarizerCandidates,
		agent.SubagentCandidates,
	} {
		copyInitializedCandidateProviders(agent.CandidateProviders, runtime.candidateProviders, candidates)
	}
}

func modelListContains(cfg *config.Config, modelName string) bool {
	if cfg == nil {
		return false
	}
	for _, modelCfg := range cfg.ModelList {
		if modelCfg != nil && modelCfg.ModelName == modelName {
			return true
		}
	}
	return false
}
