package agent

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/fileutil"
	"github.com/afjcjsbx/picoclaw/pkg/isolation"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/memory"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/routing"
	"github.com/afjcjsbx/picoclaw/pkg/session"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
	fstools "github.com/afjcjsbx/picoclaw/pkg/tools/fs"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// AgentInstance represents a fully configured agent with its own workspace,
// session manager, context builder, and tool registry.
type AgentInstance struct {
	modelMu                 *sync.RWMutex
	ID                      string
	Name                    string
	Model                   string
	Fallbacks               []string
	Workspace               string
	MaxIterations           int
	BudgetWarnAt            int           // iteration that triggers the budget checkpoint notice; 0 = never
	RunBudget               time.Duration // wall-clock budget of one turn; 0 = off
	RunBudgetWarnAfter      time.Duration // elapsed time that triggers the run-budget wrap-up notice
	MaxTokens               int
	Temperature             float64
	ThinkingLevel           ThinkingLevel
	ThinkingLevelConfigured bool
	ContextWindow           int
	ContextWindowKnown      bool
	// MaxInlineResultRunes is the effective per-tool-result inline budget for
	// this agent's context window. ToolTurnBudgetRunes is the aggregate budget
	// for all tool results in one turn.
	MaxInlineResultRunes  int
	ToolTurnBudgetRunes   int
	SummarizeTokenPercent int
	// PrepareCompaction enables background preparation of the next compaction
	// summary when the prompt approaches the summarize threshold.
	PrepareCompaction  bool
	LoopDetection      config.LoopDetectionConfig
	Provider           providers.LLMProvider
	Sessions           session.SessionStore
	ContextBuilder     *ContextBuilder
	Tools              *tools.ToolRegistry
	Definition         AgentContextDefinition
	Subagents          *config.SubagentsConfig
	SkillsFilter       []string
	MCPServerAllowlist map[string]struct{}
	Candidates         []providers.FallbackCandidate
	ImageCandidates    []providers.FallbackCandidate
	// CompactionCandidates is the resolved auxiliary.compaction model; empty
	// means summarization runs on the agent's own model.
	CompactionCandidates []providers.FallbackCandidate
	// GoalJudgeCandidates is the resolved auxiliary.goal_judge model; empty
	// means the /goal judge runs on the agent's own model.
	GoalJudgeCandidates []providers.FallbackCandidate
	// SummarizerCandidates is the resolved context_manager_config.summarizer_model.
	// When SummarizerOptions.SummarizerModel is set but this is empty, the
	// configured name was invalid and summarization falls back to the agent's
	// own model.
	SummarizerCandidates []providers.FallbackCandidate
	// SubagentCandidates is the resolved auxiliary.subagent model; empty means
	// spawned SubTurns use the agent's own model.
	SubagentCandidates []providers.FallbackCandidate
	// SummarizerOptions holds the parsed context_manager_config summarizer knobs.
	SummarizerOptions config.ContextManagerConfigValues

	// Protection configures the legacy context manager's head/tail policy. It
	// is resolved from agents.defaults at construction time.
	Protection ContextProtection

	// Router is non-nil when model routing is configured and the light model
	// was successfully resolved. It scores each incoming message and decides
	// whether to route to LightCandidates or stay with Candidates.
	Router *routing.Router
	// LightCandidates holds the resolved provider candidates for the light model.
	// Pre-computed at agent creation to avoid repeated model_list lookups at runtime.
	LightCandidates []providers.FallbackCandidate
	// LightProvider is the concrete provider instance for the configured light model.
	// It is only used when routing selects the light tier for a turn.
	LightProvider providers.LLMProvider
	// CandidateProviders maps candidate identity keys to per-candidate LLMProvider
	// instances. Config-index keys preserve duplicate model_list entries while
	// provider/model keys remain available for callers without a config identity.
	CandidateProviders map[string]providers.LLMProvider
}

var fallbackAgentModelMu sync.RWMutex

type unavailableLLMProvider struct {
	model string
	err   error
}

func (p *unavailableLLMProvider) Chat(
	context.Context,
	[]providers.Message,
	[]providers.ToolDefinition,
	string,
	map[string]any,
) (*providers.LLMResponse, error) {
	return nil, &providers.FailoverError{
		Reason:  providers.FailoverNetwork,
		Model:   p.model,
		Wrapped: p.err,
	}
}

func (p *unavailableLLMProvider) GetDefaultModel() string { return p.model }

// NewAgentInstance creates an agent instance from config.
func NewAgentInstance(
	agentCfg *config.AgentConfig,
	defaults *config.AgentDefaults,
	cfg *config.Config,
	provider providers.LLMProvider,
) *AgentInstance {
	if cfg != nil {
		// Keep the subprocess isolation runtime aligned with the latest loaded config
		// before any tools or providers start spawning child processes.
		isolation.Configure(cfg)
		toolshared.SetArtifactRetention(cfg.Tools.GetArtifactMaxAge(), cfg.Tools.GetArtifactMaxFiles())
	}

	workspace := resolveAgentWorkspace(agentCfg, defaults)
	os.MkdirAll(workspace, 0o755)

	definition := loadAgentDefinitionWithLimit(workspace, defaults.GetMaxBootstrapChars())

	model := resolveAgentModel(agentCfg, defaults, definition)
	fallbacks := resolveAgentFallbacks(agentCfg, defaults)

	// The primary model's entry may override max_tokens, temperature and
	// context_window; anything it leaves unset falls back to agents.defaults.
	// Resolve it before the tools so read_file and exec can size their pages to
	// the same model-aware tool-result budget.
	var primaryCfg *config.ModelConfig
	if mc, err := cfg.GetModelConfig(model); err == nil {
		primaryCfg = mc
	}
	limits := resolveModelLimits(defaults, primaryCfg)

	restrict := defaults.RestrictToWorkspace
	readRestrict := restrict && !defaults.AllowReadOutsideWorkspace

	// Compile path whitelist patterns from config.
	allowReadPaths := buildAllowReadPatterns(cfg)
	allowWritePaths := compilePatterns(cfg.Tools.AllowWritePaths)
	agentToolAllowlist := resolveAgentToolAllowlist(definition)
	agentMCPServerAllowlist := resolveAgentMCPServerAllowlist(definition)

	toolsRegistry := tools.NewToolRegistry()
	toolsRegistry.SetAllowlist(agentToolAllowlist)
	toolsRegistry.SetWorkspace(workspace)
	toolsRegistry.SetMaxInlineResultRunes(limits.inlineBudget)
	toolsRegistry.SetPromptInjectionConfig(cfg.Tools.PromptInjection)

	if cfg.Tools.IsToolEnabled("todo") {
		toolsRegistry.Register(tools.NewTodoTool())
	}

	if cfg.Tools.IsToolEnabled("read_file") {
		readTool := fstools.NewReadFileToolWithOptions(
			workspace, readRestrict,
			fstools.ReadFileOptions{
				Mode:          readFileMode(cfg.Tools.ReadFile.EffectiveMode()),
				MaxSize:       cfg.Tools.ReadFile.MaxReadFileSize,
				MaxLines:      cfg.Tools.ReadFile.GetMaxLines(),
				MaxLineLength: cfg.Tools.ReadFile.GetMaxLineLength(),
			},
			allowReadPaths,
		)
		readTool.SetMaxInlineResultChars(limits.inlineBudget)
		toolsRegistry.Register(readTool)
	}
	// MEMORY.md and USER.md belong to the memory tool, which enforces their
	// limits; the file tools must not be a way around it.
	var memoryFiles []string
	if defaults.Memory.Enabled {
		memoryFiles = tools.MemoryFilePaths(workspace)
	}
	if cfg.Tools.IsToolEnabled("edit_file") {
		editTool := fstools.NewEditFileTool(workspace, restrict, allowWritePaths)
		editTool.SetMemoryFiles(memoryFiles)
		toolsRegistry.Register(editTool)
	}
	if cfg.Tools.IsToolEnabled("append_file") {
		appendTool := fstools.NewAppendFileTool(workspace, restrict, allowWritePaths)
		appendTool.SetMemoryFiles(memoryFiles)
		toolsRegistry.Register(appendTool)
	}
	if cfg.Tools.IsToolEnabled("delete_file") {
		deleteTool := fstools.NewDeleteFileTool(workspace, restrict, allowWritePaths)
		deleteTool.SetMemoryFiles(memoryFiles)
		toolsRegistry.Register(deleteTool)
	}
	// Build write_file's copy from the registered editors so it steers the agent
	// to edit_file/append_file only when those tools are actually available.
	if cfg.Tools.IsToolEnabled("write_file") {
		writeTool := fstools.NewWriteFileTool(workspace, restrict, allowWritePaths)
		writeTool.SetMemoryFiles(memoryFiles)
		var altTools []string
		if toolsRegistry.HasRegistered("append_file") {
			altTools = append(altTools, "append_file")
		}
		if toolsRegistry.HasRegistered("edit_file") {
			altTools = append(altTools, "edit_file")
		}
		writeTool.SetAlternativeTools(altTools)
		toolsRegistry.Register(writeTool)
	}
	if cfg.Tools.IsToolEnabled("list_dir") {
		toolsRegistry.Register(fstools.NewListDirTool(workspace, readRestrict, allowReadPaths))
	}
	if cfg.Tools.IsToolEnabled("search_files") {
		toolsRegistry.Register(fstools.NewSearchFilesTool(workspace, readRestrict, allowReadPaths))
	}
	if cfg.Tools.IsToolEnabled("exec") {
		// exec can write and delete paths, so it must not inherit the
		// configured read-only allowlist. The internal media temp dir is the
		// one intentional exception: attachment processing through exec needs
		// access to files that live outside the workspace.
		execAllowPaths := append([]*regexp.Regexp(nil), allowWritePaths...)
		execAllowPaths = append(execAllowPaths, regexp.MustCompile(mediaTempDirPattern()))
		execTool, err := tools.NewExecToolWithConfig(workspace, restrict, cfg, execAllowPaths)
		if err != nil {
			logger.ErrorCF("agent", "Failed to initialize exec tool; continuing without exec",
				map[string]any{"error": err.Error()})
		} else {
			execTool.SetMaxInlineResultChars(limits.inlineBudget)
			toolsRegistry.Register(execTool)
		}
	}

	var sessions session.SessionStore
	if cfg.EphemeralSessions {
		sessions = newEphemeralSession()
	} else {
		sessionsDir := filepath.Join(workspace, "sessions")
		var err error
		sessions, err = initSessionStore(sessionsDir, cfg.Session.DurableWritesEnabled())
		if err != nil {
			logger.ErrorCF("agent", "Failed to initialize session store",
				map[string]any{"dir": sessionsDir, "error": err.Error()})
			panic(fmt.Sprintf("agent: initialize session store in %s: %v", sessionsDir, err))
		}
	}

	mcpDiscoveryActive := agentHasDiscoverableMCPServers(cfg, agentMCPServerAllowlist)
	contextBuilder := NewContextBuilder(workspace).
		WithToolDiscovery(mcpDiscoveryActive).
		WithSplitOnMarker(cfg.Agents.Defaults.SplitOnMarker).
		WithMemoryConfig(defaults.Memory).
		WithPromptInjectionConfig(cfg.Tools.PromptInjection).
		WithBootstrapLimits(defaults.GetMaxBootstrapChars(), defaults.GetMaxBootstrapTotalChars()).
		WithIsolation(
			cfg.Isolation,
			defaults.RestrictToWorkspace,
			defaults.AllowReadOutsideWorkspace,
		)
	spawnAllowedByDefinition := agentToolAllowlist == nil
	for _, name := range agentToolAllowlist {
		if strings.EqualFold(strings.TrimSpace(name), "spawn") {
			spawnAllowedByDefinition = true
			break
		}
	}
	if cfg.Tools.IsToolEnabled("spawn") && cfg.Tools.IsToolEnabled("subagent") && spawnAllowedByDefinition {
		contextBuilder = contextBuilder.WithSubagentGuidance()
	}
	if defaults.Memory.Enabled {
		memoryTool := tools.NewMemoryTool(
			workspace, defaults.Memory.GetMemoryCharLimit(), defaults.Memory.GetUserCharLimit(),
		)
		memoryTool.SetPromptInjectionConfig(cfg.Tools.PromptInjection)
		toolsRegistry.Register(memoryTool)
	}

	agentID := routing.DefaultAgentID
	agentName := ""
	var subagents *config.SubagentsConfig
	var skillsFilter []string

	if agentCfg != nil {
		agentID = routing.NormalizeAgentID(agentCfg.ID)
		agentName = agentCfg.Name
		if definition.Agent != nil && strings.TrimSpace(definition.Agent.Frontmatter.Name) != "" {
			agentName = strings.TrimSpace(definition.Agent.Frontmatter.Name)
		}
		subagents = agentCfg.Subagents
		skillsFilter = resolveAgentSkillsFilter(agentCfg, definition)
	}
	warnOnUnknownAgentMCPServerDeclarations(agentID, workspace, cfg, definition)

	maxIter := defaults.MaxToolIterations
	if maxIter == 0 {
		maxIter = 20
	}

	budgetWarnAt := budgetWarnIteration(maxIter, defaults.MaxToolBudgetWarningRatio)
	runBudget, runBudgetWarnAfter := runBudgetDurations(defaults.RunBudgetSeconds, defaults.RunBudgetWarningThreshold)

	summarizeTokenPercent := defaults.SummarizeTokenPercent
	if summarizeTokenPercent == 0 {
		summarizeTokenPercent = 75
	}
	prepareCompaction := true
	if defaults.PrepareCompaction != nil {
		prepareCompaction = *defaults.PrepareCompaction
	}

	protection := resolveContextProtection(defaults, limits.contextWindow, limits.maxTokens)

	// Resolve fallback candidates
	candidates := resolveModelCandidates(cfg, defaults.Provider, model, fallbacks)
	usesInjectedPrimary := provider != nil &&
		strings.TrimSpace(model) == strings.TrimSpace(defaults.GetModelName())
	if !usesInjectedPrimary && len(candidates) > 0 {
		provider = resolvePrimaryProviderForCandidate(
			cfg,
			workspace,
			agentID,
			candidates[0],
			provider,
		)
	} else if !usesInjectedPrimary {
		provider = resolvePrimaryProviderForAgent(cfg, workspace, agentID, model, provider)
	}
	imageCandidates := resolveModelCandidates(
		cfg,
		defaults.Provider,
		defaults.GetImageModel(),
		defaults.ImageModelFallbacks,
	)

	runtimeBuilder := newModelRuntimeBuilder(cfg, defaults, workspace, nil)
	runtime := runtimeBuilder.runtime(model, primaryCfg, provider, candidates)
	if strings.TrimSpace(defaults.GetImageModel()) != "" {
		runtimeBuilder.addCandidateProviders(runtime, imageCandidates)
	}
	candidateProviders := runtime.candidateProviders

	compactionCandidates := resolveAuxiliaryCandidates(
		cfg, defaults, "compaction", defaults.Auxiliary.Compaction, workspace,
		candidates, provider, candidateProviders,
	)
	goalJudgeCandidates := resolveAuxiliaryCandidates(
		cfg, defaults, "goal_judge", defaults.Auxiliary.GoalJudge, workspace,
		candidates, provider, candidateProviders,
	)
	summarizerOptions, summarizerErr := defaults.ParseContextManagerConfig()
	if summarizerErr != nil {
		logger.WarnCF("agent", "Invalid context_manager_config; ignoring summarizer settings",
			map[string]any{"error": summarizerErr.Error()})
		summarizerOptions = config.ContextManagerConfigValues{}
	}
	summarizerCandidates := resolveAuxiliaryCandidates(
		cfg, defaults, "context_manager_config.summarizer_model",
		summarizerOptions.SummarizerModel, workspace,
		candidates, provider, candidateProviders,
	)
	subagentCandidates := resolveAuxiliaryCandidates(
		cfg, defaults, "subagent", defaults.Auxiliary.Subagent, workspace,
		candidates, provider, candidateProviders,
	)

	// Model routing setup: pre-resolve light model candidates at creation time
	// to avoid repeated model_list lookups on every incoming message.
	var router *routing.Router
	var lightCandidates []providers.FallbackCandidate
	var lightProvider providers.LLMProvider
	if rc := defaults.Routing; rc != nil && rc.Enabled && rc.LightModel != "" {
		resolved := resolveModelCandidates(cfg, defaults.Provider, rc.LightModel, nil)
		if len(resolved) > 0 {
			lightModelCfg, err := resolvedCandidateModelConfig(cfg, resolved[0], workspace)
			if err != nil {
				logger.WarnCF(
					"agent",
					"Routing light model config invalid; routing disabled",
					map[string]any{
						"light_model": rc.LightModel,
						"agent_id":    agentID,
						"error":       err.Error(),
					},
				)
			} else {
				lp, _, err := providers.CreateProviderFromConfig(lightModelCfg)
				if err != nil {
					logger.WarnCF("agent", "Routing light model provider init failed; routing disabled",
						map[string]any{"light_model": rc.LightModel, "agent_id": agentID, "error": err.Error()})
				} else {
					router = routing.New(routing.RouterConfig{
						LightModel:               rc.LightModel,
						Threshold:                rc.Threshold,
						EscalationPromptTokens:   rc.EscalationPromptTokens,
						EscalationToolIterations: rc.EscalationToolIterations,
					})
					lightCandidates = resolved
					lightProvider = lp
					populateCandidateProvidersFromCandidates(cfg, workspace, resolved, candidateProviders)
				}
			}
		} else {
			logger.WarnCF("agent", "Routing light model not found; routing disabled",
				map[string]any{"light_model": rc.LightModel, "agent_id": agentID})
		}
	}

	agent := &AgentInstance{
		modelMu:               &sync.RWMutex{},
		ID:                    agentID,
		Name:                  agentName,
		Fallbacks:             fallbacks,
		Workspace:             workspace,
		MaxIterations:         maxIter,
		BudgetWarnAt:          budgetWarnAt,
		RunBudget:             runBudget,
		RunBudgetWarnAfter:    runBudgetWarnAfter,
		SummarizeTokenPercent: summarizeTokenPercent,
		PrepareCompaction:     prepareCompaction,
		Protection:            protection,
		LoopDetection:         defaults.LoopDetection.Normalized(),
		Sessions:              sessions,
		ContextBuilder:        contextBuilder,
		Tools:                 toolsRegistry,
		Definition:            definition,
		Subagents:             subagents,
		SkillsFilter:          skillsFilter,
		MCPServerAllowlist:    agentMCPServerAllowlist,
		ImageCandidates:       imageCandidates,
		CompactionCandidates:  compactionCandidates,
		GoalJudgeCandidates:   goalJudgeCandidates,
		SummarizerCandidates:  summarizerCandidates,
		SubagentCandidates:    subagentCandidates,
		SummarizerOptions:     summarizerOptions,
		Router:                router,
		LightCandidates:       lightCandidates,
		LightProvider:         lightProvider,
	}
	runtime.setOn(agent)
	return agent
}

func populateCandidateProvidersFromCandidates(
	cfg *config.Config,
	workspace string,
	candidates []providers.FallbackCandidate,
	out map[string]providers.LLMProvider,
) {
	populateCandidateProviders(cfg, workspace, candidates, out, nil)
}

func populateCandidateProviders(
	cfg *config.Config,
	workspace string,
	candidates []providers.FallbackCandidate,
	out map[string]providers.LLMProvider,
	factory providerFactory,
) {
	if cfg == nil {
		return
	}
	for _, candidate := range candidates {
		mc, err := resolvedCandidateModelConfig(cfg, candidate, workspace)
		if err != nil {
			logger.WarnCF("agent",
				"fallback provider: no model_list entry found; will inherit primary provider credentials",
				map[string]any{"name": candidate.DisplayName, "error": err.Error()})
			continue
		}
		key := candidateProviderKey(candidate)
		if _, exists := out[key]; exists {
			continue
		}
		p, err := createProviderWithFactory(factory, mc)
		if err != nil {
			logger.WarnCF("agent", "fallback provider: failed to create provider",
				map[string]any{"model": mc.Model, "error": err.Error()})
			p = &unavailableLLMProvider{model: candidate.Model, err: err}
		}
		out[key] = p
		runtimeKey := providers.ModelKey(candidate.Provider, candidate.Model)
		if _, exists := out[runtimeKey]; !exists {
			out[runtimeKey] = p
		}
	}
}

func candidateProviderKey(candidate providers.FallbackCandidate) string {
	if candidate.ConfigKey != "" {
		return candidate.ConfigKey
	}
	if candidate.ConfigIndex > 0 {
		return fmt.Sprintf("config_index:%d", candidate.ConfigIndex)
	}
	return providers.ModelKey(candidate.Provider, candidate.Model)
}

func inheritPrimaryProviderForCandidates(
	cfg *config.Config,
	workspace string,
	primaryCandidate providers.FallbackCandidate,
	candidates []providers.FallbackCandidate,
	primaryProvider providers.LLMProvider,
	out map[string]providers.LLMProvider,
) {
	if primaryProvider == nil {
		return
	}
	primaryProtocol := providers.NormalizeProvider(primaryCandidate.Provider)
	for _, candidate := range candidates {
		key := candidateProviderKey(candidate)
		if out[key] != nil || providers.NormalizeProvider(candidate.Provider) != primaryProtocol {
			continue
		}
		if !candidateCanInheritProvider(cfg, workspace, candidate) {
			continue
		}
		out[key] = primaryProvider
		runtimeKey := providers.ModelKey(candidate.Provider, candidate.Model)
		if out[runtimeKey] == nil {
			out[runtimeKey] = primaryProvider
		}
	}
}

func candidateCanInheritProvider(
	cfg *config.Config,
	workspace string,
	candidate providers.FallbackCandidate,
) bool {
	modelCfg, err := resolvedCandidateModelConfig(cfg, candidate, workspace)
	return err == nil &&
		strings.TrimSpace(modelCfg.APIBase) == "" &&
		modelCfg.APIKey() == "" &&
		strings.TrimSpace(modelCfg.AuthMethod) == "" &&
		strings.TrimSpace(modelCfg.ConnectMode) == ""
}

func resolvedCandidateModelConfig(
	cfg *config.Config,
	candidate providers.FallbackCandidate,
	workspace string,
) (*config.ModelConfig, error) {
	if candidate.ConfigIndex > 0 && candidate.ConfigIndex <= len(cfg.ModelList) {
		modelCfg := cfg.ModelList[candidate.ConfigIndex-1]
		if modelCfg != nil && !modelCfg.IsVirtual() &&
			(candidate.ConfigKey == "" ||
				modelConfigResolutionKey(cfg.Agents.Defaults.Provider, modelCfg) == candidate.ConfigKey) {
			return resolvedCandidateModelConfigClone(modelCfg, candidate, workspace), nil
		}
	}
	if candidate.ConfigKey != "" {
		for _, modelCfg := range cfg.ModelList {
			if modelCfg == nil || modelCfg.IsVirtual() ||
				modelConfigResolutionKey(cfg.Agents.Defaults.Provider, modelCfg) != candidate.ConfigKey {
				continue
			}
			return resolvedCandidateModelConfigClone(modelCfg, candidate, workspace), nil
		}
	}
	alias := modelAliasFromCandidateIdentityKey(candidate.IdentityKey)
	for _, modelCfg := range cfg.ModelList {
		if modelCfg == nil || modelCfg.IsVirtual() {
			continue
		}
		if alias != "" && modelCfg.ModelName != alias {
			continue
		}
		provider, modelID := modelProviderAndIDForResolution(cfg.Agents.Defaults.Provider, modelCfg)
		if providers.ModelKey(provider, modelID) != providers.ModelKey(candidate.Provider, candidate.Model) {
			continue
		}
		return resolvedCandidateModelConfigClone(modelCfg, candidate, workspace), nil
	}
	return resolvedRuntimeModelConfig(cfg, candidate.DisplayName, workspace)
}

func resolvedCandidateModelConfigClone(
	modelCfg *config.ModelConfig,
	candidate providers.FallbackCandidate,
	workspace string,
) *config.ModelConfig {
	clone := *modelCfg
	if strings.TrimSpace(clone.Provider) == "" {
		inferredProvider, _ := providers.SplitModelProviderAndID(clone.Model, "")
		if inferredProvider == "" {
			clone.Provider = candidate.Provider
		}
	}
	if clone.Workspace == "" {
		clone.Workspace = workspace
	}
	return &clone
}

// resolvePrimaryProviderForAgent resolves a dedicated provider for the active
// primary model when the model points at a model_list entry. This keeps the
// agent's single-candidate path aligned with the selected model's own
// provider/api_base/api_key instead of inheriting the process default provider.
func resolvePrimaryProviderForAgent(
	cfg *config.Config,
	workspace string,
	agentID string,
	model string,
	fallback providers.LLMProvider,
) providers.LLMProvider {
	model = strings.TrimSpace(model)
	if cfg == nil || model == "" {
		return fallback
	}

	modelCfg, err := resolvedRuntimeModelConfig(cfg, model, workspace)
	if err != nil {
		return fallback
	}

	resolvedProvider, _, err := providers.CreateProviderFromConfig(modelCfg)
	if err != nil {
		logger.WarnCF("agent", "Primary model provider init failed",
			map[string]any{
				"agent_id": agentID,
				"model":    model,
				"error":    err.Error(),
			})
		return &unavailableLLMProvider{model: model, err: err}
	}
	if resolvedProvider == nil {
		return &unavailableLLMProvider{
			model: model,
			err:   fmt.Errorf("primary model %q initialized without a provider", model),
		}
	}
	return resolvedProvider
}

func resolvePrimaryProviderForCandidate(
	cfg *config.Config,
	workspace string,
	agentID string,
	candidate providers.FallbackCandidate,
	fallback providers.LLMProvider,
) providers.LLMProvider {
	if candidate.ConfigKey == "" && candidate.ConfigIndex == 0 {
		return fallback
	}
	modelCfg, err := resolvedCandidateModelConfig(cfg, candidate, workspace)
	if err != nil {
		return &unavailableLLMProvider{model: candidate.Model, err: err}
	}
	resolvedProvider, _, err := providers.CreateProviderFromConfig(modelCfg)
	if err != nil {
		logger.WarnCF("agent", "Primary model provider init failed",
			map[string]any{"agent_id": agentID, "model": candidate.DisplayName, "error": err.Error()})
		return &unavailableLLMProvider{model: candidate.Model, err: err}
	}
	if resolvedProvider == nil {
		return &unavailableLLMProvider{
			model: candidate.Model,
			err:   fmt.Errorf("primary model %q initialized without a provider", candidate.DisplayName),
		}
	}
	return resolvedProvider
}

// resolveAgentWorkspace determines the workspace directory for an agent.
func resolveAgentWorkspace(agentCfg *config.AgentConfig, defaults *config.AgentDefaults) string {
	if agentCfg != nil && strings.TrimSpace(agentCfg.Workspace) != "" {
		return fileutil.ExpandHome(strings.TrimSpace(agentCfg.Workspace))
	}
	// Use the configured default workspace (respects PICOCLAW_HOME)
	if agentCfg == nil || agentCfg.Default || agentCfg.ID == "" ||
		routing.NormalizeAgentID(agentCfg.ID) == "main" {
		return fileutil.ExpandHome(defaults.Workspace)
	}
	// For named agents without explicit workspace, use default workspace with agent ID suffix
	id := routing.NormalizeAgentID(agentCfg.ID)
	return filepath.Join(fileutil.ExpandHome(defaults.Workspace), "..", "workspace-"+id)
}

// resolveAgentModel resolves the primary model for an agent.
func resolveAgentModel(
	agentCfg *config.AgentConfig,
	defaults *config.AgentDefaults,
	definition AgentContextDefinition,
) string {
	if definition.Agent != nil && strings.TrimSpace(definition.Agent.Frontmatter.Model) != "" {
		return strings.TrimSpace(definition.Agent.Frontmatter.Model)
	}
	if agentCfg != nil && agentCfg.Model != nil && strings.TrimSpace(agentCfg.Model.Primary) != "" {
		return strings.TrimSpace(agentCfg.Model.Primary)
	}
	return defaults.GetModelName()
}

// resolveAgentFallbacks resolves the fallback models for an agent.
func resolveAgentFallbacks(agentCfg *config.AgentConfig, defaults *config.AgentDefaults) []string {
	if agentCfg != nil && agentCfg.Model != nil && agentCfg.Model.Fallbacks != nil {
		return agentCfg.Model.Fallbacks
	}
	return defaults.ModelFallbacks
}

func resolveAgentSkillsFilter(
	agentCfg *config.AgentConfig,
	definition AgentContextDefinition,
) []string {
	if definition.Agent != nil && definition.Agent.Frontmatter.Skills != nil {
		return append([]string(nil), definition.Agent.Frontmatter.Skills...)
	}
	if agentCfg == nil || agentCfg.Skills == nil {
		return nil
	}
	return append([]string(nil), agentCfg.Skills...)
}

func (a *AgentInstance) AllowsMCPServer(serverName string) bool {
	if a == nil || a.MCPServerAllowlist == nil {
		return true
	}
	_, ok := a.MCPServerAllowlist[strings.ToLower(strings.TrimSpace(serverName))]
	return ok
}

func compilePatterns(patterns []string) []*regexp.Regexp {
	compiled := make([]*regexp.Regexp, 0, len(patterns))
	for _, p := range patterns {
		re, err := regexp.Compile(p)
		if err != nil {
			logger.WarnCF("agent", "invalid path pattern in compilePatterns", map[string]any{
				"pattern": p,
				"error":   err.Error(),
			})
			continue
		}
		compiled = append(compiled, re)
	}
	return compiled
}

func readFileMode(mode string) fstools.ReadMode {
	switch mode {
	case config.ReadFileModeLines:
		return fstools.ReadModeLines
	case config.ReadFileModeBytes:
		return fstools.ReadModeBytes
	default:
		return fstools.ReadModeAuto
	}
}

func buildAllowReadPatterns(cfg *config.Config) []*regexp.Regexp {
	var configured []string
	if cfg != nil {
		configured = cfg.Tools.AllowReadPaths
	}

	compiled := compilePatterns(configured)
	mediaDirPattern := regexp.MustCompile(mediaTempDirPattern())
	for _, pattern := range compiled {
		if pattern.String() == mediaDirPattern.String() {
			return compiled
		}
	}

	return append(compiled, mediaDirPattern)
}

func mediaTempDirPattern() string {
	sep := regexp.QuoteMeta(string(os.PathSeparator))
	return "^" + regexp.QuoteMeta(filepath.Clean(media.TempDir())) + "(?:" + sep + "|$)"
}

// Close releases resources held by the agent's providers and session store.
func (a *AgentInstance) Close() error {
	modelMu := a.modelStateMutex()
	modelMu.Lock()
	defer modelMu.Unlock()
	providerList := make([]providers.LLMProvider, 0, 2+len(a.CandidateProviders))
	providerList = append(providerList, a.Provider, a.LightProvider)
	for _, provider := range a.CandidateProviders {
		providerList = append(providerList, provider)
	}
	closeUniqueStatefulProviders(providerList...)
	if a.Sessions != nil {
		return a.Sessions.Close()
	}
	return nil
}

func (a *AgentInstance) modelStateMutex() *sync.RWMutex {
	if a.modelMu == nil {
		return &fallbackAgentModelMu
	}
	return a.modelMu
}

func closeUniqueStatefulProviders(providerList ...providers.LLMProvider) {
	seen := make(map[string]struct{})
	for _, provider := range providerList {
		stateful, ok := provider.(providers.StatefulProvider)
		if !ok || stateful == nil {
			continue
		}
		key := fmt.Sprintf("%T:%p", stateful, stateful)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		stateful.Close()
	}
}

// copyInitializedCandidateProviders fills destination with the provider
// instances already created for candidates, without replacing providers the
// new runtime has built for the same candidate.
func copyInitializedCandidateProviders(
	source map[string]providers.LLMProvider,
	destination map[string]providers.LLMProvider,
	candidates []providers.FallbackCandidate,
) {
	for _, candidate := range candidates {
		keys := []string{
			candidateProviderKey(candidate),
			providers.ModelKey(candidate.Provider, candidate.Model),
		}
		if destination[keys[0]] != nil || destination[keys[1]] != nil {
			continue
		}
		var initialized providers.LLMProvider
		for _, key := range keys {
			if provider := source[key]; provider != nil {
				initialized = provider
				break
			}
		}
		if initialized == nil {
			continue
		}
		for _, key := range keys {
			destination[key] = initialized
		}
	}
}

func closeUnreferencedStatefulProviders(
	previous map[string]providers.LLMProvider,
	current map[string]providers.LLMProvider,
	retained ...providers.LLMProvider,
) {
	retainedKeys := make(map[string]struct{}, len(current)+len(retained))
	for _, provider := range current {
		retainedKeys[fmt.Sprintf("%T:%p", provider, provider)] = struct{}{}
	}
	for _, provider := range retained {
		retainedKeys[fmt.Sprintf("%T:%p", provider, provider)] = struct{}{}
	}

	removed := make([]providers.LLMProvider, 0, len(previous))
	for _, provider := range previous {
		if _, exists := retainedKeys[fmt.Sprintf("%T:%p", provider, provider)]; !exists {
			removed = append(removed, provider)
		}
	}
	closeUniqueStatefulProviders(removed...)
}

// initSessionStore creates the session persistence backend.
// It uses the JSONL store and auto-migrates legacy JSON sessions. There is no
// fallback backend: if the store cannot be created or the migration fails,
// history cannot be persisted safely, so the caller must abort startup instead
// of running on a partial or legacy store.
func initSessionStore(dir string, durableWrites bool) (session.SessionStore, error) {
	store, err := memory.NewJSONLStore(dir, memory.WithDurableWrites(durableWrites))
	if err != nil {
		return nil, fmt.Errorf("create JSONL session store: %w", err)
	}

	n, err := memory.MigrateFromJSON(context.Background(), dir, store)
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("migrate legacy JSON sessions: %w", err)
	}
	if n > 0 {
		logger.InfoCF("agent", "Memory migrated to JSONL", map[string]any{"sessions_migrated": n})
	}

	return session.NewJSONLBackend(store), nil
}

// budgetWarnIteration returns the iteration at which the budget checkpoint
// fires: ratio of maxIter, rounded, at least 1. An unset or out-of-range ratio
// (config loading rejects those) uses the default. It returns 0 when the
// threshold would not leave an iteration before the budget runs out.
func budgetWarnIteration(maxIter int, ratio float64) int {
	if !(ratio > 0 && ratio < 1) {
		ratio = config.DefaultMaxToolBudgetWarningRatio
	}
	at := max(1, int(math.Round(ratio*float64(maxIter))))
	if at >= maxIter {
		return 0
	}
	return at
}

// runBudgetDurations converts agents.defaults.run_budget_seconds and
// run_budget_warning_threshold into the budget and the elapsed time at which the
// wrap-up notice fires. Seconds <= 0 turn the budget off; an unset or
// out-of-range threshold (config loading rejects those) uses the default.
func runBudgetDurations(seconds int, threshold float64) (budget, warnAfter time.Duration) {
	if seconds <= 0 {
		return 0, 0
	}
	if !(threshold > 0 && threshold < 1) {
		threshold = config.DefaultRunBudgetWarningThreshold
	}
	budget = time.Duration(seconds) * time.Second
	return budget, time.Duration(float64(budget) * threshold)
}
