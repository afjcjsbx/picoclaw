// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/agent/interfaces"
	"github.com/afjcjsbx/picoclaw/pkg/audio/tts"
	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/commands"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	forkpkg "github.com/afjcjsbx/picoclaw/pkg/fork"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/redact"
	"github.com/afjcjsbx/picoclaw/pkg/skills"
	"github.com/afjcjsbx/picoclaw/pkg/state"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
	fstools "github.com/afjcjsbx/picoclaw/pkg/tools/fs"
	hardwaretools "github.com/afjcjsbx/picoclaw/pkg/tools/hardware"
	integrationtools "github.com/afjcjsbx/picoclaw/pkg/tools/integration"
	recalltools "github.com/afjcjsbx/picoclaw/pkg/tools/recall"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// newRateLimiterRegistry registers rate limiters for every candidate set an
// agent can send requests through (primary, light-routing and image models) so
// that RPM limits configured in ModelConfig are enforced before each LLM call.
func newRateLimiterRegistry(registry *AgentRegistry) *providers.RateLimiterRegistry {
	rl := providers.NewRateLimiterRegistry()
	for _, agentID := range registry.ListAgentIDs() {
		if agent, ok := registry.GetAgent(agentID); ok {
			rl.RegisterCandidates(agent.Candidates)
			rl.RegisterCandidates(agent.LightCandidates)
			rl.RegisterCandidates(agent.ImageCandidates)
		}
	}
	return rl
}

func NewAgentLoop(
	cfg *config.Config,
	msgBus *bus.MessageBus,
	provider providers.LLMProvider,
	opts ...AgentLoopOption,
) *AgentLoop {
	// This config is live from here on. Register its credentials for exact
	// masking in logs, events and chat. LoadConfig must not do this: web
	// handlers, CLI subcommands and rejected reloads load configs too.
	redact.SetSecrets(cfg.SensitiveValues())

	registry := NewAgentRegistry(cfg, provider)

	// getSubTurnConfig clamps silently because it runs on every spawn; warn once here.
	if n := cfg.Agents.Defaults.SubTurn.MaxConcurrent; n > maxSubTurnConcurrency {
		logger.WarnCF("agent", "subturn.max_concurrent exceeds the hard cap and will be clamped", map[string]any{
			"configured": n,
			"effective":  maxSubTurnConcurrency,
		})
	}

	// Set up shared fallback chain with rate limiting.
	cooldown := providers.NewCooldownTracker()
	fallbackChain := providers.NewFallbackChain(cooldown, newRateLimiterRegistry(registry))

	// Create state manager using default agent's workspace for channel recording
	defaultAgent := registry.GetDefaultAgent()
	var stateManager *state.Manager
	if defaultAgent != nil {
		stateManager = state.NewManager(defaultAgent.Workspace)
	}

	tokenBudgetPath := ""
	if defaultAgent != nil && strings.TrimSpace(defaultAgent.Workspace) != "" {
		tokenBudgetPath = filepath.Join(defaultAgent.Workspace, "state", "token_budget.json")
	}

	bridge, err := newEvolutionBridge(registry, cfg, provider)
	if err != nil {
		logger.WarnCF("agent", "Failed to initialize evolution bridge", map[string]any{
			"error": err.Error(),
		})
	}

	// A zero value in programmatically built configs keeps turns sequential.
	workerPoolSize := cfg.Agents.Defaults.MaxParallelTurns
	if workerPoolSize <= 0 {
		workerPoolSize = 1
	}

	al := &AgentLoop{
		bus:               msgBus,
		stopCh:            make(chan struct{}),
		cfg:               cfg,
		registry:          registry,
		state:             stateManager,
		fallback:          fallbackChain,
		cmdRegistry:       commands.NewRegistry(commands.BuiltinDefinitions()),
		evolution:         bridge,
		steering:          newSteeringQueue(parseSteeringMode(cfg.Agents.Defaults.SteeringMode)),
		workerSem:         make(chan struct{}, workerPoolSize),
		usageAnchors:      newUsageAnchorStore(),
		tokenBudget:       newDailyTokenBudget(tokenBudgetPath),
		recentSubTurns:    newSubagentRecentStore(),
		ownsRuntimeEvents: true,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(al)
		}
	}
	if al.runtimeEvents == nil {
		al.runtimeEvents = runtimeevents.NewBus()
		al.ownsRuntimeEvents = true
	}
	if bridge != nil {
		bridge.setCurrentCheck(al.isCurrentEvolutionBridge)
		if err := bridge.subscribeRuntimeEvents(al.runtimeEvents.Channel()); err != nil {
			logger.WarnCF("agent", "Failed to subscribe evolution bridge to runtime events", map[string]any{
				"error": err.Error(),
			})
		}
	}
	al.activeReqCond = sync.NewCond(&al.activeReqMu)
	al.refreshRuntimeEventLogger(cfg)
	al.providerFactory = providers.CreateProviderFromConfig
	al.hooks = NewHookManager(al.runtimeEvents.Channel())
	configureHookManagerFromConfig(al.hooks, cfg)
	execApprovalHook := NamedHook(
		"exec-unknown-command-approval",
		&execUnknownCommandApprovalHook{agent: al},
	)
	// Run after operator-configured approval hooks: a plugin can still deny a
	// command without prompting the user.
	execApprovalHook.Priority = 100
	if err := al.MountHook(execApprovalHook); err != nil {
		logger.WarnCF("agent", "Failed to mount exec approval hook", map[string]any{
			"error": err.Error(),
		})
	}
	al.contextManager = al.resolveContextManager()

	// Register shared tools to all agents (now that al is created)
	registerSharedTools(al, cfg, msgBus, registry, provider)

	return al
}

func registerSharedTools(
	al *AgentLoop,
	cfg *config.Config,
	msgBus interfaces.MessageBus,
	registry *AgentRegistry,
	provider providers.LLMProvider,
) {
	allowReadPaths := buildAllowReadPatterns(cfg)
	var ttsProvider tts.TTSProvider
	if cfg.Tools.IsToolEnabled("send_tts") {
		ttsProvider = tts.DetectTTS(cfg)
		if ttsProvider == nil {
			logger.WarnCF("voice-tts", "send_tts enabled but no TTS provider configured", nil)
		}
	}
	if ttsProvider == nil && cfg.Voice.EffectiveMode() != "off" {
		logger.WarnCF("voice-tts", "voice.mode is set but no TTS provider is configured; voice replies stay disabled",
			map[string]any{"mode": cfg.Voice.EffectiveMode()})
	}
	al.mu.Lock()
	al.ttsProvider = ttsProvider
	al.mu.Unlock()

	for _, agentID := range registry.ListAgentIDs() {
		agent, ok := registry.GetAgent(agentID)
		if !ok {
			continue
		}

		if cfg.Tools.IsToolEnabled("self") {
			agent.Tools.Register(newSelfTool(al, cfg.Tools.Self.Write))
		}
		// Past-session recall exists for the legacy context manager, whose
		// compaction deletes what it summarizes; seahorse has short_grep. The
		// runtime type is checked, not the config string: seahorse falls back to
		// legacy when it cannot start. Ephemeral sessions never read persisted
		// transcripts, so they must not expose tools backed by workspace/sessions.
		if _, legacy := al.contextManager.(*legacyContextManager); legacy &&
			!cfg.EphemeralSessions && cfg.Tools.IsToolEnabled("session_search") {
			search, history := recalltools.NewSessionTools(
				filepath.Join(agent.Workspace, "sessions"), cfg.Tools.SessionSearch.Visibility)
			agent.Tools.Register(search)
			agent.Tools.Register(history)
		}
		if cfg.Tools.IsToolEnabled("web") {
			searchTool, err := integrationtools.NewWebSearchTool(integrationtools.WebSearchToolOptionsFromConfig(cfg))
			if err != nil {
				logger.ErrorCF("agent", "Failed to create web search tool", map[string]any{"error": err.Error()})
			} else if searchTool != nil {
				agent.Tools.Register(searchTool)
			}
		}
		if cfg.Tools.IsToolEnabled("web_fetch") {
			fetchTool, err := integrationtools.NewWebFetchToolWithProxy(
				// No agent-level preview budget: the model serving each turn
				// supplies its own through the execution context, and a zero
				// here keeps the tool's flood-guard fallback for paths that run
				// outside the agent pipeline.
				0,
				cfg.Tools.Web.Proxy,
				cfg.Tools.Web.Format,
				cfg.Tools.Web.FetchLimitBytes,
				cfg.Tools.Web.PrivateHostWhitelist)
			if err != nil {
				logger.ErrorCF("agent", "Failed to create web fetch tool", map[string]any{"error": err.Error()})
			} else {
				agent.Tools.Register(fetchTool)
			}
		}

		// Hardware tools (I2C, SPI) - Linux only, returns error on other platforms
		if cfg.Tools.IsToolEnabled("i2c") {
			agent.Tools.Register(hardwaretools.NewI2CTool())
		}
		if cfg.Tools.IsToolEnabled("spi") {
			agent.Tools.Register(hardwaretools.NewSPITool())
		}
		if cfg.Tools.IsToolEnabled("serial") {
			agent.Tools.Register(hardwaretools.NewSerialTool())
		}

		// Message tool
		if cfg.Tools.IsToolEnabled("message") {
			messageTool := integrationtools.NewMessageTool()
			if cfg.Tools.Message.MediaEnabled {
				messageTool.ConfigureLocalMedia(
					agent.Workspace,
					cfg.Agents.Defaults.RestrictToWorkspace,
					cfg.Agents.Defaults.GetMaxMediaSize(),
					allowReadPaths,
				)
			}
			messageTool.SetSendCallback(func(
				ctx context.Context,
				channel, chatID, content, replyToMessageID string,
				mediaParts []bus.MediaPart,
			) (err error) {
				// A send from another session (cron, subagent) would otherwise be
				// missing from the destination chat's own history.
				defer func() {
					if err == nil {
						note := content
						if n := len(mediaParts); n > 0 {
							note = strings.TrimSpace(fmt.Sprintf("%s [%d attachment(s)]", content, n))
						}
						al.RecordDelivered(ctx, toolshared.ToolSessionKey(ctx), channel, chatID, note)
					}
				}()
				outboundCtx := bus.NewOutboundContext(channel, chatID, replyToMessageID)
				outboundAgentID, outboundSessionKey, outboundScope := outboundTurnMetadata(
					toolshared.ToolAgentID(ctx),
					toolshared.ToolSessionKey(ctx),
					toolshared.ToolSessionScope(ctx),
				)
				if len(mediaParts) > 0 {
					outboundMedia := bus.OutboundMediaMessage{
						Channel:    channel,
						ChatID:     chatID,
						Context:    outboundCtx,
						AgentID:    outboundAgentID,
						SessionKey: outboundSessionKey,
						Scope:      outboundScope,
						Parts:      mediaParts,
					}
					if al.channelManager != nil && channel != "" {
						return al.channelManager.SendMedia(ctx, outboundMedia)
					}
					pubCtx, pubCancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer pubCancel()
					return msgBus.PublishOutboundMedia(pubCtx, outboundMedia)
				}
				outboundMessage := bus.OutboundMessage{
					Channel:          channel,
					ChatID:           chatID,
					Context:          outboundCtx,
					AgentID:          outboundAgentID,
					SessionKey:       outboundSessionKey,
					Scope:            outboundScope,
					Content:          content,
					ReplyToMessageID: replyToMessageID,
				}
				if al.channelManager != nil && channel != "" {
					return al.channelManager.SendMessage(ctx, outboundMessage)
				}
				pubCtx, pubCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer pubCancel()
				return msgBus.PublishOutbound(pubCtx, outboundMessage)
			})
			agent.Tools.Register(messageTool)
		}
		if cfg.Tools.IsToolEnabled("reaction") {
			reactionTool := integrationtools.NewReactionTool()
			reactionTool.SetReactionCallback(func(ctx context.Context, channel, chatID, messageID string) error {
				if al.channelManager == nil {
					return fmt.Errorf("channel manager not configured")
				}
				ch, ok := al.channelManager.GetChannel(channel)
				if !ok {
					return fmt.Errorf("channel %s not found", channel)
				}
				rc, ok := ch.(channels.ReactionCapable)
				if !ok {
					return fmt.Errorf("channel %s does not support reactions", channel)
				}
				_, err := rc.ReactToMessage(ctx, chatID, messageID)
				return err
			})
			agent.Tools.Register(reactionTool)
		}

		// Send file tool (outbound media via MediaStore — store injected later by SetMediaStore)
		if cfg.Tools.IsToolEnabled("send_file") {
			sendFileTool := fstools.NewSendFileTool(
				agent.Workspace,
				cfg.Agents.Defaults.RestrictToWorkspace,
				cfg.Agents.Defaults.GetMaxMediaSize(),
				nil,
				allowReadPaths,
			)
			agent.Tools.Register(sendFileTool)
		}

		if cfg.Tools.IsToolEnabled("image_generate") {
			imageGenerateTool := integrationtools.NewImageGenerateTool(
				cfg,
				cfg.Agents.Defaults.GetMaxMediaSize(),
				nil,
			)
			agent.Tools.Register(imageGenerateTool)
		}

		if ttsProvider != nil {
			agent.Tools.Register(integrationtools.NewSendTTSTool(ttsProvider, nil))
		}

		if cfg.Tools.IsToolEnabled("load_image") {
			loadImageTool := fstools.NewLoadImageTool(
				agent.Workspace,
				cfg.Agents.Defaults.RestrictToWorkspace,
				cfg.Agents.Defaults.GetMaxMediaSize(),
				nil,
				allowReadPaths,
			)
			agent.Tools.Register(loadImageTool)
		}

		if cfg.Tools.IsToolEnabled("load_video") {
			agent.Tools.Register(fstools.NewLoadVideoTool(
				cfg,
				agent.Workspace,
				cfg.Agents.Defaults.RestrictToWorkspace,
				allowReadPaths,
			))
		}

		// Skill discovery and installation tools
		skills_enabled := cfg.Tools.IsToolEnabled("skills")
		find_skills_enable := cfg.Tools.IsToolEnabled("find_skills")
		install_skills_enable := cfg.Tools.IsToolEnabled("install_skill")
		if skills_enabled && (find_skills_enable || install_skills_enable) {
			registryMgr := skills.NewRegistryManagerFromToolsConfig(cfg.Tools.Skills)

			if find_skills_enable {
				agent.Tools.Register(integrationtools.NewFindSkillsTool(registryMgr))
			}

			if install_skills_enable {
				agent.Tools.Register(integrationtools.NewInstallSkillTool(registryMgr, agent.Workspace))
			}
		}

		// spawn and spawn_status share the SubTurn engine. The status tool reads
		// the live turn registry directly, so there is no second task ledger.
		spawnEnabled := cfg.Tools.IsToolEnabled("spawn")
		spawnStatusEnabled := cfg.Tools.IsToolEnabled("spawn_status")
		if (spawnEnabled || spawnStatusEnabled) && cfg.Tools.IsToolEnabled("subagent") {
			if spawnEnabled {
				spawnTool := tools.NewSpawnTool()
				spawnTool.SetSpawner(NewSubTurnSpawner(al))
				currentAgentID := agentID
				spawnTool.SetAllowlistChecker(func(targetAgentID string) bool {
					return registry.CanSpawnSubagent(currentAgentID, targetAgentID)
				})

				agent.Tools.Register(spawnTool)
			}
			if spawnStatusEnabled {
				statusTool := tools.NewSpawnStatusTool()
				statusTool.SetStatusProvider(newSubagentStatusProvider(al))
				statusTool.SetController(newSubagentController(al))
				statusTool.SetSpawner(NewSubTurnSpawner(al))
				agent.Tools.Register(statusTool)
			}
		} else if (spawnEnabled || spawnStatusEnabled) && !cfg.Tools.IsToolEnabled("subagent") {
			logger.WarnCF("agent", "spawn/spawn_status tools require subagent to be enabled", nil)
		}

		// A2A tools call configured remote agents and forked child processes
		// registered dynamically at runtime.
		a2aHub := integrationtools.NewA2AHub(cfg.A2AAgents)
		forkEnabled := cfg.Tools.IsToolEnabled("fork")
		killEnabled := cfg.Tools.IsToolEnabled("kill")
		if a2aHub.HasPeers() || forkEnabled {
			for _, tool := range a2aHub.Tools() {
				agent.Tools.Register(tool)
			}
		}
		if forkEnabled || killEnabled {
			forkManager := forkpkg.NewManager(forkpkg.Config{})
			if forkEnabled {
				agent.Tools.Register(integrationtools.NewForkTool(forkManager, a2aHub))
			}
			if killEnabled {
				agent.Tools.Register(integrationtools.NewKillTool(forkManager, a2aHub))
			}
		}

		warnOnUnknownAgentToolDeclarations(agentID, agent.Workspace, agent.Definition, agent.Tools)
	}
}
