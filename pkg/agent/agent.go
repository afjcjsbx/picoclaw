// PicoClaw - Ultra-lightweight personal AI agent
// Inspired by and based on nanobot: https://github.com/HKUDS/nanobot
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package agent

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/agent/interfaces"
	"github.com/afjcjsbx/picoclaw/pkg/audio/asr"
	"github.com/afjcjsbx/picoclaw/pkg/audio/tts"
	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/commands"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/constants"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/redact"
	"github.com/afjcjsbx/picoclaw/pkg/security"
	"github.com/afjcjsbx/picoclaw/pkg/session"
	"github.com/afjcjsbx/picoclaw/pkg/state"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

type AgentLoop struct {
	// Core dependencies
	bus      interfaces.MessageBus
	cfg      *config.Config
	registry *AgentRegistry
	state    *state.Manager

	// Runtime event system
	runtimeEvents      runtimeevents.Bus
	ownsRuntimeEvents  bool
	runtimeEventLogMu  sync.RWMutex
	runtimeEventLogger *runtimeEventLogger
	runtimeEventLogSub runtimeevents.Subscription
	hooks              *HookManager

	// Persistent /goal loop runtime (no goroutines while idle).
	goals *goalRuntime

	// Runtime state
	running        atomic.Bool
	stopCh         chan struct{}
	stopOnce       sync.Once
	contextManager ContextManager
	// usageAnchors keeps the last provider-reported prompt size per session so
	// compaction can use real usage instead of re-estimating history.
	usageAnchors   *usageAnchorStore
	tokenBudget    *dailyTokenBudget
	fallback       *providers.FallbackChain
	channelManager interfaces.ChannelManager
	mediaStore     media.MediaStore
	transcriber    asr.Transcriber
	ttsProvider    tts.TTSProvider
	cmdRegistry    *commands.Registry
	mcp            mcpRuntime
	plugins        pluginRuntime
	evolution      *evolutionBridge
	hookRuntime    hookRuntime
	steering       *steeringQueue
	pendingSkills  sync.Map
	voiceModes     sync.Map
	pendingStops   sync.Map

	sessionModelsMu sync.Mutex
	sessionModels   map[sessionModelKey]*sessionModelOverride

	// pendingExecApprovals maps approval tokens to the user waiting for an
	// answer when exec cannot classify a command.
	pendingExecApprovals sync.Map
	mu                   sync.RWMutex

	// workerSem limits concurrent turn processing workers.
	workerSem chan struct{}

	// activeTurnStates tracks active turns per session to prevent duplicates.
	activeTurnStates sync.Map
	subTurnCounter   atomic.Int64
	recentSubTurns   *subagentRecentStore

	turnSeq atomic.Uint64

	// activeReqMu/activeReqCond/activeReqCount replace sync.WaitGroup to
	// avoid the "WaitGroup is reused before previous Wait has returned" panic
	// that occurs when Add(1) races with a goroutine-launched Wait().
	activeReqMu    sync.Mutex
	activeReqCond  *sync.Cond
	activeReqCount int

	reloadFunc func() error

	providerFactory func(*config.ModelConfig) (providers.LLMProvider, string, error)
}

// processOptions configures how a message is processed
type processOptions struct {
	Dispatch                 DispatchRequest // Normalized routed request boundary for this turn
	SenderDisplayName        string          // Current sender display name for dynamic context
	ForcedSkills             []string        // Skills explicitly requested for this message
	TurnProfile              config.EffectiveTurnProfile
	SystemPromptOverride     string              // Override the default system prompt (Used by SubTurns)
	InitialSteeringMessages  []providers.Message // Steering messages from refactor/agent
	DefaultResponse          string              // Response when LLM returns empty
	EnableSummary            bool                // Whether to trigger summarization
	SendResponse             bool                // Whether to send response via bus
	AllowInterimPicoPublish  bool                // Whether pico tool-call interim text can be published when SendResponse is false
	SuppressToolFeedback     bool                // Whether to suppress inline tool feedback messages
	SuppressSubagentGuidance bool                // Whether to omit the "when to delegate" prompt block (leaf sub-turns)
	NoHistory                bool                // If true, don't load session history (for heartbeat)
	TokenBudgetExempt        bool                // If true, neither charge nor block daily token budgets (heartbeat)
	SeedHistory              []providers.Message // Optional history used when NoHistory is set (SubTurn continuation)
	SkipInitialSteeringPoll  bool                // If true, skip the steering poll at loop start (used by Continue)
	JoinSubTurns             bool                // Root turn waits for spawned children before answering (CLI)
	// HookContext carries additional context returned by portable
	// UserPromptSubmit hooks for the first model request of this turn.
	HookContext []string
	// portableNewSession reports that this root session identity did not exist
	// in the session store before this turn, so SessionStart applies to it.
	portableNewSession bool

	// /goal command kickoff state: when set by the command handler, the
	// normal command reply becomes a notice and this prompt becomes the turn.
	goalKickoff          string
	goalKickoffKeepMedia bool
}

type continuationTarget struct {
	SessionKey string
	Channel    string
	ChatID     string
}

const (
	defaultResponse            = "The model returned an empty response. This may indicate a provider error or token limit."
	panicNoticeMessage         = "I hit an internal error while processing your message and could not finish. Please send it again."
	truncatedResponse          = "The model hit the token limit (`max_tokens`) and the response was truncated before any final text. Increase `max_tokens` in config.json or shorten the request, then try again."
	toolLimitResponse          = "I've reached `max_tool_iterations` without a final response. Increase `max_tool_iterations` in config.json if this task needs more tool steps."
	loopDetectionResponse      = "I stopped because the same tool call was repeated too many times without making progress. Try refining the request or adjusting `loop_detection` in config.json."
	loopFailureResponse        = "I stopped because the same tool kept failing without progress. Try refining the request or adjusting `loop_detection` in config.json."
	handledToolResponseSummary = "Requested output delivered via tool attachment."
	sessionKeyAgentPrefix      = "agent:"
	pendingTurnPrefix          = "pending-"
	providerReloadGracePeriod  = 30 * time.Second
	metadataKeyMessageKind     = "message_kind"
	metadataKeyToolCalls       = "tool_calls"
	metadataKeyToolCallID      = "tool_call_id"
	metadataKeyModelFailover   = "model_failover"
	metadataKeyOutboundKind    = "outbound_kind"
	messageKindThought         = "thought"
	messageKindToolFeedback    = "tool_feedback"
	messageKindToolCalls       = "tool_calls"
	messageKindToolResult      = "tool_result"
	messageKindApproval        = "approval"
	messageKindApprovalNotice  = "approval_notice"
	messageKindModelFailover   = "model_failover"
	outboundKindFinal          = "final"
	metadataKeyApprovalToken   = "approval_token"
	metadataKeyApprovalCommand = "approval_command"
	metadataKeyApprovalReason  = "approval_reason"
	metadataKeyApprovalExpires = "approval_expires_at"
	metadataKeyAccountID       = "account_id"
	metadataKeyGuildID         = "guild_id"
	metadataKeyTeamID          = "team_id"
	metadataKeyReplyToMessage  = "reply_to_message_id"
	metadataKeyParentPeerKind  = "parent_peer_kind"
	metadataKeyParentPeerID    = "parent_peer_id"
	metadataKeyInputAudio      = "voice_input_audio"
)

// budgetNoticePrefix opens the iteration-budget checkpoint notice. The pruner
// recognizes it to keep the notice from inflating a result's size.
const budgetNoticePrefix = "[SYSTEM NOTICE — iteration budget checkpoint]"

// iterationBudgetWarningTemplate is appended (as plain text, not a system
// message) to the last tool result of the iteration that crosses the
// max_tool_budget_warning_ratio threshold. Args: iterations used, maximum.
const iterationBudgetWarningTemplate = budgetNoticePrefix + " You have used %d of %d iterations. Checkpoint durable progress now, then continue the task; do not stop solely because of this warning."

// runBudgetNotice is appended (as plain text, not a system message) to the last
// tool result of the first batch that finishes after run_budget_warning_threshold
// of the wall-clock run budget has elapsed. Nothing is interrupted.
const runBudgetNotice = "SYSTEM NOTICE — Run time budget nearly exhausted. Stop new discovery/verification work now. Produce the required final answer from the state you already have, completing only mandatory writes."

// maxIterationsSummaryRequest is the user message sent on the one tool-less
// grace call granted when the iteration budget runs out.
const maxIterationsSummaryRequest = "You've reached the maximum number of tool-calling iterations allowed. Please provide a final response summarizing what you've found and accomplished so far, without calling any more tools."

// emptyResponseFallback selects the user-facing content used when a turn ends
// without any assistant text or tool calls. When the model was cut off by the
// output token limit, a dedicated message is returned so the user knows to raise
// max_tokens instead of seeing the generic provider-error hint.
func emptyResponseFallback(ts *turnState) string {
	// Internal turns (heartbeat, subturn) opt out of user-facing fallbacks by
	// leaving DefaultResponse empty; preserve that behavior.
	if ts.opts.DefaultResponse == "" {
		return ""
	}
	if isTruncatedFinishReason(ts.GetLastFinishReason()) {
		return truncatedResponse
	}
	return ts.opts.DefaultResponse
}

// isTruncatedFinishReason reports whether a provider finish_reason means the
// model stopped because it reached the output token limit. Providers normalize
// the raw value to "length" (Anthropic/Bedrock/Gemini, and the OpenAI-compatible
// streaming path) or "truncated" (OpenAI-compatible non-streaming).
func isTruncatedFinishReason(reason string) bool {
	return reason == "length" || reason == "truncated"
}

// registerSharedTools registers tools that are shared across all agents (web, message, spawn).

func (al *AgentLoop) Run(ctx context.Context) error {
	al.running.Store(true)
	al.startPlugins()
	defer al.running.Store(false)

	if err := al.ensureHooksInitialized(ctx); err != nil {
		return err
	}
	if err := al.ensureMCPInitialized(ctx); err != nil {
		al.warnMCPInitFailure(err)
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-al.stopCh:
			return nil
		case msg, ok := <-al.bus.InboundChan():
			if !ok {
				return nil
			}

			// Approval replies must be consumed before steering and routing:
			// the turn that asked is still blocked inside the approval hook.
			if al.tryHandleExecApproval(ctx, msg) {
				continue
			}

			// Resolve the session key for this message
			sessionKey, agentID, ok := al.resolveSteeringTarget(msg)
			if !ok {
				// Non-routable message (e.g., system) — process immediately.
				// Note: system messages are processed in the main goroutine,
				// so they block the receive loop but guarantee session serialization.
				al.processMessageSync(ctx, msg)
				continue
			}

			// Atomically claim the session key with a unique placeholder sentinel
			// to prevent a TOCTOU race where multiple messages for the same session
			// pass the Load check before either registers.
			// The placeholder ensures GetActiveTurnBySession() never returns nil
			// during turn setup. Each placeholder has a unique turnID to prevent
			// cross-worker cleanup issues.
			placeholder := &turnState{
				turnID: makePendingTurnID(sessionKey, al.turnSeq.Add(1)),
				phase:  TurnPhaseSetup,
			}
			if _, loaded := al.activeTurnStates.LoadOrStore(sessionKey, placeholder); loaded {
				if msg.GoalContinuation {
					// Never inject a goal continuation into an active turn's
					// steering queue; replay it after the current turn ends.
					if al.goals != nil {
						al.goals.deferContinuation(sessionKey, msg)
					}
					continue
				}
				if msg.Channel == "system" {
					// Producer text is not a command or a media upload: it
					// joins the running turn as-is.
					al.enqueueSystemSteering(msg, sessionKey, agentID)
					continue
				}

				if al.tryHandleStopCommand(ctx, msg, sessionKey) {
					continue
				}

				msg = al.prepareInboundMessageForAgent(ctx, msg)

				// Slash commands must not be injected as plain steering text.
				if al.tryHandleActiveTurnCommand(ctx, msg, sessionKey, agentID) {
					continue
				}

				// Custom prompt commands become expanded steering text so the
				// running turn sees the prompt template, not the slash syntax.
				var customReply string
				msg.Content, customReply = al.expandCustomCommandContent(msg.Content, agentID)
				if customReply != "" {
					al.publishActiveTurnCommandReply(ctx, msg, sessionKey, customReply)
					continue
				}

				// A running turn cannot be interrupted by the pre-turn budget
				// check in processMessage, so enforce the sender's budget before
				// admitting more work into its steering queue.
				if msg.Channel != "system" {
					if notice, exceeded := al.tokenBudgetBlockedNotice(
						sessionKey,
						msg.Channel,
						msg.SenderID,
					); notice != "" {
						meta := HookMeta{
							AgentID:    agentID,
							SessionKey: sessionKey,
							Source:     "token_budget",
							turnContext: newTurnContext(
								&msg.Context,
								nil,
								nil,
							),
						}
						al.emitTokenBudgetExceeded(meta, exceeded)
						al.publishActiveTurnCommandReply(ctx, msg, sessionKey, notice)
						continue
					}
				}

				content := al.secureInboundContent(msg)

				// A steered follow-up is still a newly submitted external user
				// request, so run UserPromptSubmit before admitting it.
				denyReason, contexts := al.portableUserPromptSubmit(
					ctx,
					agentID,
					sessionKey,
					al.agentWorkspace(agentID),
					content,
				)
				if denyReason != "" {
					al.publishActiveTurnCommandReply(ctx, msg, sessionKey, denyReason)
					continue
				}
				for _, hookContext := range contexts {
					content += "\n\n" + wrapHookContext(
						al.GetConfig(),
						hookContext,
						security.SourcePluginHook,
					)
				}

				// Another turn is already active (or reserved) for this session — enqueue
				if err := al.enqueueSteeringMessageFrom(sessionKey, agentID, providers.Message{
					Role:    "user",
					Content: content,
					Media:   append([]string(nil), msg.Media...),
				}, msg.SenderID); err != nil {
					logger.WarnCF("agent", "Failed to enqueue steering message",
						map[string]any{
							"error":       err.Error(),
							"channel":     msg.Channel,
							"chat_id":     msg.ChatID,
							"session_key": sessionKey,
						})
				}
				continue
			}

			// Session claimed — spawn a worker goroutine that acquires a semaphore
			// slot. The goroutine is spawned immediately so the main loop keeps
			// draining the inbound channel. The goroutine blocks on the semaphore.
			go func(m bus.InboundMessage, ph *turnState) {
				// Runs last (after the placeholder cleanup) so a deferred
				// continuation sees the session idle.
				defer func() {
					if al.goals != nil {
						al.goals.flushDeferred(sessionKey)
					}
				}()
				var releaseSession bool
				// Acquire semaphore slot (blocks if at capacity)
				select {
				case al.workerSem <- struct{}{}:
					// Got slot, start worker
				case <-ctx.Done():
					// Context canceled while waiting for a slot — clean up the
					// placeholder to prevent session-level deadlock.
					al.releaseSessionTurnState(sessionKey, nil)
					return
				}

				// Safety-net cleanup: if the placeholder was never replaced by a real
				// turnState (e.g., error before runTurn), delete it here. When runTurn
				// completes normally, clearActiveTurn deletes the real turnState and
				// this becomes a no-op (the key is already gone).
				defer func() {
					if releaseSession {
						// Conditional delete: only remove the entry if it still points
						// to our placeholder. A new message may have claimed the slot
						// between the panic and this defer.
						if actual, ok := al.activeTurnStates.Load(sessionKey); ok {
							if ts, ok := actual.(*turnState); ok && ts == ph {
								al.releaseSessionTurnState(sessionKey, ts)
							}
						}
						return
					}
					if actual, ok := al.activeTurnStates.Load(sessionKey); ok {
						if ts, ok := actual.(*turnState); ok && strings.HasPrefix(ts.turnID, pendingTurnPrefix) {
							// Placeholder still present — runTurn never replaced it.
							al.releaseSessionTurnState(sessionKey, ts)
						}
					}
				}()

				defer func() {
					if r := recover(); r != nil {
						releaseSession = true
						logger.RecoverPanicNoExit(r)
						logger.ErrorCF("agent", "Worker goroutine panicked",
							map[string]any{
								"session_key": sessionKey,
								"channel":     m.Channel,
								"chat_id":     m.ChatID,
								"panic":       fmt.Sprintf("%v", r),
							})
						// The turn died without producing a reply. Tell the user
						// instead of leaving the chat waiting on a silent failure.
						al.publishTurnFailure(ctx, &m.Context, m.Channel, m.ChatID, sessionKey, newPanicTurnFailure(r))
					}
				}()
				defer func() { <-al.workerSem }() // Release slot

				if al.channelManager != nil {
					defer al.channelManager.InvokeTypingStop(m.Channel, m.ChatID)
				}

				if al.takePendingStop(sessionKey) {
					al.releaseSessionTurnState(sessionKey, nil)
					target := &continuationTarget{
						SessionKey: sessionKey,
						Channel:    m.Channel,
						ChatID:     m.ChatID,
					}
					continued, continueErr := al.drainQueuedSteeringContinuations(ctx, target)
					if continueErr != nil {
						al.maybePublishError(ctx, &m.Context, m.Channel, m.ChatID, sessionKey, continueErr)
						return
					}
					if continued != "" {
						al.PublishResponseForInbound(
							ctx,
							&m.Context,
							target.Channel,
							target.ChatID,
							target.SessionKey,
							continued,
						)
					}
					return
				}

				// Inbound media is intentionally left to the media-store TTL
				// cleaner. Releasing the per-message scope here deleted files
				// that later turns still reference from session history, so a
				// follow-up could not reload the image with load_image.
				al.runTurnWithSteering(ctx, m)
			}(msg, placeholder)
		}
	}
}

// processMessageSync processes a message synchronously (for non-routable/system messages).

// runTurnWithSteering runs a complete turn for a message and drains its steering queue.

// maybePublishError publishes an error response unless the error is context.Canceled.
// Returns true if processing should continue (non-cancellation error or no error),
// false if context was canceled and the caller should return.

// publishResponseOrError publishes the response, or an error message if processing failed.

func (al *AgentLoop) Stop() {
	al.running.Store(false)
	al.stopOnce.Do(func() {
		if al.stopCh != nil {
			close(al.stopCh)
		}
	})
}

// Close releases resources held by agent session stores. Call after Stop.
func (al *AgentLoop) Close() {
	al.tokenBudget.Flush()
	if al.goals != nil {
		al.goals.Close()
	}
	al.clearSessionModelOverrides()
	// Drain runtime-event observers before closing plugin/MCP servers. A
	// turn_completed capture hook still needs its MCP connection; closing the
	// servers first makes the final hook of a one-shot CLI turn fail.
	if al.hooks != nil {
		al.hooks.Close()
	}
	al.closePlugins(true)
	mcpManager := al.mcp.takeManager()

	if mcpManager != nil {
		if err := mcpManager.Close(); err != nil {
			logger.ErrorCF("agent", "Failed to close MCP manager",
				map[string]any{
					"error": err.Error(),
				})
		}
	}
	evolution := al.currentEvolutionBridge()
	if evolution != nil {
		if err := evolution.Close(); err != nil {
			logger.ErrorCF("agent", "Failed to close evolution bridge",
				map[string]any{
					"error": err.Error(),
				})
		}
	}

	al.GetRegistry().Close()
	al.closeRuntimeEventLogger()
	if al.runtimeEvents != nil && al.ownsRuntimeEvents {
		if err := al.runtimeEvents.Close(); err != nil {
			logger.ErrorCF("agent", "Failed to close runtime event bus",
				map[string]any{
					"error": err.Error(),
				})
		}
	}

	if closer, ok := al.contextManager.(interface{ Close() error }); ok {
		if err := closer.Close(); err != nil {
			logger.ErrorCF("agent", "Failed to close context manager",
				map[string]any{
					"error": err.Error(),
				})
		}
	}
}

// MountHook registers an in-process hook on the agent loop.

// UnmountHook removes a previously registered in-process hook.

type turnEventScope struct {
	agentID    string
	sessionKey string
	turnID     string
	context    *TurnContext
}

// ReloadProviderAndConfig atomically swaps the provider and config with proper synchronization.
// It uses a context to allow timeout control from the caller.
// Returns an error if the reload fails or context is canceled.
func (al *AgentLoop) ReloadProviderAndConfig(
	ctx context.Context,
	provider providers.LLMProvider,
	cfg *config.Config,
) error {
	// Validate inputs
	if provider == nil {
		return fmt.Errorf("provider cannot be nil")
	}
	if cfg == nil {
		return fmt.Errorf("config cannot be nil")
	}

	// Build the new hook set before mutating live state. A broken hook must
	// abort the reload while the previous gate is still mounted.
	newHooks, err := al.buildConfiguredHooks(ctx, cfg)
	if err != nil {
		return fmt.Errorf("configure hooks: %w", err)
	}
	defer func() { closeHookRegistrations(newHooks) }()

	var registry *AgentRegistry
	func() {
		defer func() {
			if r := recover(); r != nil {
				logger.RecoverPanicNoExit(r)
				logger.ErrorCF("agent", "Panic during registry creation",
					map[string]any{"panic": r})
				registry = nil
			}
		}()
		registry = NewAgentRegistry(cfg, provider)
	}()
	if registry == nil {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("context canceled during registry creation: %w", err)
		}
		return fmt.Errorf("registry creation failed")
	}

	// Check context again before proceeding
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context canceled after registry creation: %w", err)
	}

	// Ensure shared tools are re-registered on the new registry
	registerSharedTools(al, cfg, al.bus, registry, provider)

	newEvolution, evolutionErr := newEvolutionBridge(registry, cfg, provider)
	if evolutionErr != nil {
		logger.WarnCF("agent", "Failed to reinitialize evolution bridge during reload",
			map[string]any{"error": evolutionErr.Error()})
	}
	if newEvolution != nil {
		newEvolution.setCurrentCheck(al.isCurrentEvolutionBridge)
		if err := newEvolution.subscribeRuntimeEvents(al.runtimeEvents.Channel()); err != nil {
			logger.WarnCF("agent", "Failed to subscribe reloaded evolution bridge to runtime events",
				map[string]any{"error": err.Error()})
		}
	}

	if err := al.hookRuntime.replace(al, newHooks); err != nil {
		if newEvolution != nil {
			if closeErr := newEvolution.Close(); closeErr != nil {
				logger.WarnCF("agent", "Failed to close reinitialized evolution bridge after hook replacement failure",
					map[string]any{"error": closeErr.Error()})
			}
		}
		registry.Close()
		return fmt.Errorf("reinitialize hooks: %w", err)
	}
	newHooks = nil
	configureHookManagerFromConfig(al.hooks, cfg)

	// Atomically swap the config and registry under write lock
	// This ensures readers see a consistent pair
	al.mu.Lock()
	oldRegistry := al.registry
	oldEvolution := al.evolution

	// Store new values
	al.cfg = cfg
	al.registry = registry
	al.evolution = newEvolution
	contextManager := al.contextManager

	// Also update fallback chain with new config; rebuild rate limiter registry.
	al.fallback = providers.NewFallbackChain(providers.NewCooldownTracker(), newRateLimiterRegistry(registry))

	al.mu.Unlock()
	logSummarizerReloadTarget(contextManager, registry, cfg)
	// The reloaded config is live: swap the exact-masking set with it, so a
	// rotated key is masked and a retired one is dropped.
	redact.SetSecrets(cfg.SensitiveValues())
	if dropped := al.clearSessionModelOverrides(); dropped > 0 {
		logger.WarnCF("agent", "Reload reset session model overrides to the configured model",
			map[string]any{"sessions": dropped})
	}
	al.refreshRuntimeEventLogger(cfg)

	// An interrupted reload must release the old MCP processes instead of
	// leaving them attached to a runtime that is being torn down.
	oldMCPManager := al.mcp.getManager()
	al.closePlugins(false)
	if err := ctx.Err(); err != nil {
		al.mcp.reset()
		if oldMCPManager != nil {
			_ = oldMCPManager.CloseWithContext(ctx)
		}
		return err
	}

	if oldEvolution != nil {
		if err := oldEvolution.Close(); err != nil {
			logger.WarnCF("agent", "Failed to close previous evolution bridge during reload",
				map[string]any{"error": err.Error()})
		}
	}

	// Reuse live MCP connections when the connection-relevant configuration did
	// not change. Rebuilding tool registries is cheap; reconnecting ten servers
	// on a small board is not.
	mcpCfg, workspacePath, mcpReady := al.mcpInitializationConfig()
	reuseMCP := false
	if mcpReady {
		signature := mcpConnectionSignature(cfg, mcpCfg, workspacePath)
		reuseMCP = al.mcp.matchesSignature(signature)
	}
	if reuseMCP {
		logger.InfoCF("agent", "Reusing existing MCP server connections after reload",
			map[string]any{"servers": len(mcpCfg.Servers)})
		if err := al.registerMCPTools(oldMCPManager, mcpCfg); err != nil {
			logger.WarnCF("agent", "Failed to re-register MCP tools after reload",
				map[string]any{"error": err.Error()})
		}
	} else {
		al.mcp.reset()
		if oldMCPManager != nil {
			if err := oldMCPManager.CloseWithContext(ctx); err != nil {
				logger.WarnCF("agent", "Failed to close previous MCP manager during reload",
					map[string]any{"error": err.Error()})
			}
		}
		if err := al.ensureMCPInitialized(ctx); err != nil {
			logger.WarnCF("agent", "MCP failed to reinitialize after reload",
				map[string]any{"error": err.Error()})
		}
	}
	al.startPlugins()

	// Close old provider after releasing the lock
	// This prevents blocking readers while closing
	if oldProvider, ok := extractProvider(oldRegistry); ok {
		if stateful, ok := oldProvider.(providers.StatefulProvider); ok {
			al.closeReloadedProvider(ctx, stateful)
		}
	}

	logger.InfoCF("agent", "Provider and config reloaded successfully",
		map[string]any{
			"model": cfg.Agents.Defaults.GetModelName(),
		})

	return nil
}

// GetRegistry returns the current registry (thread-safe)

// GetConfig returns the current config (thread-safe)

// SetMediaStore injects a MediaStore for media lifecycle management.

// SetTranscriber injects a voice transcriber for agent-level audio transcription.

// SetReloadFunc sets the callback function for triggering config reload.

var audioAnnotationRe = regexp.MustCompile(`\[(voice|audio)(?::[^\]]*)?\]`)

// transcribeAudioInMessage resolves audio media refs, transcribes them, and
// replaces audio annotations in msg.Content with the transcribed text.
// Returns the (possibly modified) message and true if audio was transcribed.

// sendTranscriptionFeedback sends feedback to the user with the result of
// audio transcription if the option is enabled. It uses Manager.SendMessage
// which executes synchronously (rate limiting, splitting, retry) so that
// ordering with the subsequent placeholder is guaranteed.

// inferMediaType determines the media type ("image", "audio", "video", "file")
// from a filename and MIME content type.

// RecordLastChannel records the last active channel for this workspace.
// This uses the atomic state save mechanism to prevent data loss on crash.

// ProcessHeartbeat processes a heartbeat request without session history.
// Each heartbeat is independent and doesn't accumulate context.

// runAgentLoop remains the top-level shell that starts a turn and publishes
// any post-turn work. runTurn owns the full turn lifecycle.
func (al *AgentLoop) runAgentLoop(
	ctx context.Context,
	agent *AgentInstance,
	opts processOptions,
) (string, error) {
	resp, _, err := al.runAgentLoopWithStatus(ctx, agent, opts)
	return resp, err
}

// sessionExistsBeforeTurn reports whether the session identity already exists
// in the store, resolving aliases when the backend supports it.
func sessionExistsBeforeTurn(store session.SessionStore, key string) bool {
	if store == nil {
		return false
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	if checker, ok := store.(interface{ SessionExists(key string) bool }); ok {
		return checker.SessionExists(key)
	}
	var candidates []string
	candidates = append(candidates, key)
	if metaStore, ok := store.(session.MetadataAwareSessionStore); ok {
		if resolved := metaStore.ResolveSessionKey(key); resolved != "" {
			candidates = append(candidates, resolved)
		}
	}
	for _, existing := range store.ListSessions() {
		for _, candidate := range candidates {
			if existing == candidate {
				return true
			}
		}
	}
	return false
}

// runAgentLoopWithStatus is runAgentLoop plus the turn's end status.
func (al *AgentLoop) runAgentLoopWithStatus(
	ctx context.Context,
	agent *AgentInstance,
	opts processOptions,
) (string, TurnEndStatus, error) {
	var err error
	opts, err = resolveTurnProfileOptions(al.GetConfig(), opts)
	if err != nil {
		return "", "", err
	}
	if agent != nil && opts.Dispatch.SessionKey != "" {
		if override := al.acquireSessionModelOverride(sessionModelKey{
			agentID: agent.ID, sessionKey: opts.Dispatch.SessionKey,
		}); override != nil {
			defer al.releaseSessionModelOverride(override)
			agent = override.apply(agent)
		}
	}

	// Record last channel for heartbeat notifications (skip internal channels and cli)
	if opts.Dispatch.Channel() != "" &&
		opts.Dispatch.ChatID() != "" &&
		!constants.IsInternalChannel(opts.Dispatch.Channel()) {
		channelKey := fmt.Sprintf("%s:%s", opts.Dispatch.Channel(), opts.Dispatch.ChatID())
		if recordErr := al.RecordLastChannel(channelKey); recordErr != nil {
			logger.WarnCF(
				"agent",
				"Failed to record last channel",
				map[string]any{"error": recordErr.Error()},
			)
		}
	}

	if agent != nil && opts.Dispatch.SessionKey != "" &&
		al.portableHasSessionStart(agent.ID) {
		opts.portableNewSession = !sessionExistsBeforeTurn(agent.Sessions, opts.Dispatch.SessionKey)
	}

	ensureSessionMetadata(
		agent.Sessions,
		opts.Dispatch.SessionKey,
		opts.Dispatch.SessionScope,
		opts.Dispatch.SessionAliases,
	)

	turnScope := al.newTurnEventScope(
		agent.ID,
		opts.Dispatch.SessionKey,
		newTurnContext(opts.Dispatch.InboundContext, opts.Dispatch.RouteResult, opts.Dispatch.SessionScope),
	)
	ts := newTurnState(agent, opts, turnScope)

	// Every turn owns its SubTurn result channel and concurrency semaphore.
	// Without them, SubTurns spawned by root turns bypass the concurrency limit
	// and async results can never be delivered back to the turn.
	rtCfg := al.getSubTurnConfig()
	ts.pendingResults = make(chan *toolshared.ToolResult, subTurnPendingResultsBuffer)
	ts.concurrencySem = make(chan struct{}, rtCfg.maxConcurrent)
	// Needed by Finish(true) to cascade a hard abort to this turn's SubTurns.
	ts.al = al
	ts.joinSubTurns = opts.JoinSubTurns

	pipeline := NewPipeline(al)
	result, err := al.runTurn(ctx, ts, pipeline)
	if err != nil {
		return "", TurnEndStatusError, err
	}
	if result.status == TurnEndStatusAborted {
		return "", TurnEndStatusAborted, nil
	}

	for _, followUp := range result.followUps {
		if pubErr := al.bus.PublishInbound(ctx, followUp); pubErr != nil {
			logger.WarnCF("agent", "Failed to publish follow-up after turn",
				map[string]any{
					"turn_id": ts.turnID,
					"error":   pubErr.Error(),
				})
		}
	}

	if opts.SendResponse && result.finalContent != "" {
		agentID, sessionKey, scope := outboundTurnMetadata(
			agent.ID,
			opts.Dispatch.SessionKey,
			opts.Dispatch.SessionScope,
		)
		contextUsage, _ := al.currentContextUsage(agent, opts.Dispatch.SessionKey)
		msg := bus.OutboundMessage{
			Context: outboundContextFromInbound(
				opts.Dispatch.InboundContext,
				opts.Dispatch.Channel(),
				opts.Dispatch.ChatID(),
				opts.Dispatch.ReplyToMessageID(),
			),
			AgentID:      agentID,
			SessionKey:   sessionKey,
			Scope:        scope,
			Content:      result.finalContent,
			ContextUsage: contextUsage,
			Usage:        al.latestAssistantUsage(ctx, opts.Dispatch.SessionKey, result.finalContent),
		}
		if modelName := strings.TrimSpace(result.modelName); modelName != "" {
			if msg.Context.Raw == nil {
				msg.Context.Raw = make(map[string]string, 1)
			}
			msg.Context.Raw["model_name"] = modelName
		}
		markFinalOutbound(&msg)
		al.bus.PublishOutbound(ctx, msg)
		if opts.Dispatch.InboundContext != nil {
			al.sendVoiceResponseIfEnabled(ctx, agent, opts, result.finalContent)
		}
	}

	if result.finalContent != "" {
		responsePreview := utils.Truncate(result.finalContent, 120)
		logger.InfoCF("agent", fmt.Sprintf("Response: %s", responsePreview),
			map[string]any{
				"agent_id":     agent.ID,
				"session_key":  opts.Dispatch.SessionKey,
				"iterations":   ts.currentIteration(),
				"final_length": len(result.finalContent),
			})
	}

	return result.finalContent, result.status, nil
}
