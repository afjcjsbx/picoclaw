// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/constants"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	cliprovider "github.com/afjcjsbx/picoclaw/pkg/providers/cli"
)

// CallLLM performs an LLM call with fallback support, hook invocation, and retry logic.
// It handles PreLLM setup, the actual LLM invocation with retry, and AfterLLM processing.
// Returns Control indicating what the coordinator should do next.
func (p *Pipeline) CallLLM(
	ctx context.Context,
	turnCtx context.Context,
	ts *turnState,
	exec *turnExecution,
	iteration int,
) (Control, error) {
	al := p.al
	mediaOpts := mediaResolveOptionsForActiveModel(p.Cfg, ts, exec)

	if notice, exceeded := al.tokenBudgetBlockedNoticeForTurn(ts); notice != "" {
		meta := ts.eventMeta("runTurn", "token_budget.blocked")
		for _, payload := range exceeded {
			al.emitEvent(runtimeevents.KindAgentTokenBudgetExceeded, meta, payload)
		}
		exec.finalContent = notice
		return ControlBreak, nil
	}

	// PreLLM: resolve media refs (except on iteration 1 where user media is already resolved)
	if iteration > 1 {
		exec.messages = resolveMediaRefsWithOptions(exec.messages, p.MediaStore, mediaOpts, exec.currentTurnStart)
	}

	// PreLLM: graceful terminal handling
	exec.gracefulTerminal, _ = ts.gracefulInterruptRequested()
	exec.providerToolDefs = ts.agent.Tools.ToProviderDefs()
	exec.providerToolDefs = filterToolsByTurnProfile(exec.providerToolDefs, ts.profile)

	// Native web search support
	webSearchEnabled := al.cfg.Tools.IsToolEnabled("web") && turnProfileToolAllowed(ts.profile, "web_search")
	exec.useNativeSearch = webSearchEnabled && al.cfg.Tools.Web.PreferNative &&
		func() bool {
			if ns, ok := exec.activeProvider.(providers.NativeSearchCapable); ok {
				return ns.SupportsNativeSearch()
			}
			return false
		}()
	if exec.useNativeSearch {
		filtered := make([]providers.ToolDefinition, 0, len(exec.providerToolDefs))
		for _, td := range exec.providerToolDefs {
			if td.Function.Name != "web_search" {
				filtered = append(filtered, td)
			}
		}
		exec.providerToolDefs = filtered
	}

	exec.callMessages = projectMessagesForProvider(exec.messages, p.promptInjectionConfig(), ts.sessionKey)
	if exec.gracefulTerminal {
		exec.callMessages = append(append([]providers.Message(nil), exec.callMessages...), ts.interruptHintMessage())
		exec.providerToolDefs = nil
		ts.markGracefulTerminalUsed()
	}
	if err := p.routeMediaTurn(ts, exec); err != nil {
		return ControlBreak, err
	}

	maxTokens, temperature := ts.agent.llmSampling(p.Cfg, exec.activeModelConfig)
	exec.llmOpts = map[string]any{
		"max_tokens":       maxTokens,
		"temperature":      temperature,
		"prompt_cache_key": ts.agent.ID,
		"session_key":      ts.sessionKey,
	}
	if exec.useNativeSearch {
		exec.llmOpts["native_search"] = true
	}
	applyTurnThinkingOptions(exec, ts.agent, exec.activeProvider, true)

	exec.llmModel = exec.activeModel
	if exec.escalatedToPrimary {
		exec.llmModelName = resolvedCandidateModelName(exec.activeCandidates, exec.activeModel)
	}

	// BeforeLLM hook
	if p.Hooks != nil {
		llmReq, decision := p.Hooks.BeforeLLM(turnCtx, &LLMHookRequest{
			Meta:             ts.eventMeta("runTurn", "turn.llm.request"),
			Context:          cloneTurnContext(ts.turnCtx),
			Model:            exec.llmModel,
			Messages:         exec.callMessages,
			Tools:            exec.providerToolDefs,
			Options:          exec.llmOpts,
			GracefulTerminal: exec.gracefulTerminal,
		})
		switch decision.normalizedAction() {
		case HookActionContinue, HookActionModify:
			if llmReq != nil {
				prevModel := exec.llmModel
				exec.llmModel = llmReq.Model
				exec.callMessages = llmReq.Messages
				exec.providerToolDefs = filterToolsByTurnProfile(llmReq.Tools, ts.profile)
				exec.llmOpts = llmReq.Options
				if strings.TrimSpace(exec.llmModel) != "" && exec.llmModel != prevModel {
					if err := p.applyBeforeLLMModelRewrite(ts, exec); err != nil {
						return ControlBreak, err
					}
					applyTurnThinkingOptions(exec, ts.agent, exec.activeProvider, true)
				}
			}
		case HookActionAbortTurn:
			cancelConfiguredStreamingLLM(turnCtx, exec)
			exec.abortedByHook = true
			return ControlBreak, nil
		case HookActionHardAbort:
			cancelConfiguredStreamingLLM(turnCtx, exec)
			_ = ts.requestHardAbort()
			exec.abortedByHardAbort = true
			return ControlBreak, nil
		}
	}
	// refreshNativeSearch re-derives native search from the active provider and
	// adjusts the tool definitions and options to match. It must run again
	// whenever the active provider changes after the request was built.
	refreshNativeSearch := func() {
		wasNative := exec.useNativeSearch
		exec.useNativeSearch = webSearchEnabled && al.cfg.Tools.Web.PreferNative &&
			func() bool {
				if ns, ok := exec.activeProvider.(providers.NativeSearchCapable); ok {
					return ns.SupportsNativeSearch()
				}
				return false
			}()
		if wasNative && !exec.useNativeSearch && !exec.gracefulTerminal {
			exec.providerToolDefs = restoreToolDefinition(
				exec.providerToolDefs,
				filterToolsByTurnProfile(ts.agent.Tools.ToProviderDefs(), ts.profile),
				"web_search",
			)
		}
		if exec.useNativeSearch {
			exec.providerToolDefs = filterClientWebSearch(exec.providerToolDefs)
			if exec.llmOpts == nil {
				exec.llmOpts = make(map[string]any)
			}
			exec.llmOpts["native_search"] = true
		} else {
			delete(exec.llmOpts, "native_search")
		}
	}
	refreshNativeSearch()

	al.emitEvent(
		runtimeevents.KindAgentLLMRequest,
		ts.eventMeta("runTurn", "turn.llm.request"),
		LLMRequestPayload{
			Model:         exec.llmModel,
			MessagesCount: len(exec.callMessages),
			ToolsCount:    len(exec.providerToolDefs),
			MaxTokens:     maxTokens,
			Temperature:   temperature,
		},
	)

	// The full-log payload walks the whole conversation and tool set, so only
	// build it when DEBUG is actually enabled.
	if logger.IsDebugEnabled() {
		logger.DebugCF("agent", "LLM request",
			map[string]any{
				"agent_id":          ts.agent.ID,
				"iteration":         iteration,
				"model":             exec.llmModel,
				"messages_count":    len(exec.callMessages),
				"tools_count":       len(exec.providerToolDefs),
				"max_tokens":        maxTokens,
				"temperature":       temperature,
				"system_prompt_len": len(exec.callMessages[0].Content),
			})
		logger.DebugCF("agent", "Full LLM request",
			map[string]any{
				"iteration":     iteration,
				"messages_json": formatMessagesForLog(exec.callMessages),
				"tools_json":    formatToolsForLog(exec.providerToolDefs),
			})
	}

	// Transport retries are handled per candidate by callCandidateWithRetry.
	// The outer loop still uses this budget for semantic and context retries.
	llmRetrySettings := llmRetryFromConfig(p.Cfg)
	usedFallbackChain := false

	// LLM call closure with fallback support
	callLLM := func(
		messagesForCall []providers.Message,
		toolDefsForCall []providers.ToolDefinition,
	) (*providers.LLMResponse, error) {
		usedFallbackChain = false
		// Rebuilt prompts (compaction retries) still carry raw messages with
		// ExternalContent metadata; project them at the provider boundary.
		// Messages already projected for this call have no metadata left, so
		// hook additions and retries are never wrapped twice.
		messagesForCall = projectMessagesForProvider(messagesForCall, p.promptInjectionConfig(), ts.sessionKey)
		providerCtx, providerCancel := context.WithCancel(turnCtx)
		ts.setProviderCancel(providerCancel)
		defer func() {
			providerCancel()
			ts.clearProviderCancel(providerCancel)
		}()

		al.activeRequestsInc()
		defer al.activeRequestsDec()

		// Honor the configured per-model RPM limit even when there is only one
		// candidate. For multi-candidate configs the fallback chain acquires a
		// token per candidate; configured streaming requires exactly one
		// candidate, so acquire here to cover both streaming and the direct
		// single-candidate call.
		if p.Fallback != nil && len(exec.activeCandidates) == 1 {
			acquireStart := time.Now()
			acquireErr := p.Fallback.Acquire(providerCtx, exec.activeCandidates[0].StableKey())
			if waited := time.Since(acquireStart); waited >= time.Second {
				logger.InfoCF("agent", "Waited for local RPM rate limit token", map[string]any{
					"agent_id": ts.agent.ID,
					"model":    exec.llmModel,
					"waited":   waited.String(),
					"canceled": acquireErr != nil,
				})
			}
			if acquireErr != nil {
				return nil, acquireErr
			}
		}

		if len(exec.activeCandidates) <= 1 {
			messagesForCall = p.hideUnsupportedAudio(ts, exec.activeCandidates, exec.activeModel, messagesForCall)
		}

		if response, handled, streamErr := p.tryConfiguredStreamingLLM(
			providerCtx,
			ts,
			exec,
			messagesForCall,
			toolDefsForCall,
		); handled {
			return response, streamErr
		}

		// The fallback chain treats any error as a candidate failure and moves
		// to the next candidate. Keep the last response that was delivered but
		// unusable so it can still be used as the final answer when every
		// candidate returns nothing better.
		var lastUnusableResponse *providers.LLMResponse

		runCandidate := func(
			ctx context.Context,
			candidate providers.FallbackCandidate,
		) (*providers.LLMResponse, error) {
			candidateProvider, err := providerForFallbackCandidate(
				ts.agent,
				exec.activeProvider,
				exec.activeCandidates,
				candidate,
			)
			if err != nil {
				return nil, err
			}
			callOpts := shallowCloneLLMOptions(exec.llmOpts)
			delete(callOpts, "thinking_level")
			candidateTools := toolDefsForCall
			candidateNativeSearch := webSearchEnabled && al.cfg.Tools.Web.PreferNative &&
				func() bool {
					if ns, ok := candidateProvider.(providers.NativeSearchCapable); ok {
						return ns.SupportsNativeSearch()
					}
					return false
				}()
			if candidateNativeSearch {
				candidateTools = filterClientWebSearch(candidateTools)
				callOpts["native_search"] = true
			} else {
				delete(callOpts, "native_search")
				if exec.useNativeSearch {
					candidateTools = restoreToolDefinition(
						candidateTools,
						filterToolsByTurnProfile(ts.agent.Tools.ToProviderDefs(), ts.profile),
						"web_search",
					)
				}
			}
			candidateCfg := resolveActiveModelConfig(
				p.Cfg,
				ts.agent.Workspace,
				[]providers.FallbackCandidate{candidate},
				candidate.Model,
				p.Cfg.Agents.Defaults.Provider,
			)
			p.applyCandidateSampling(ts.agent, exec.activeModelConfig, candidateCfg, callOpts)
			candidateThinking := thinkingSettingsFromModelConfig(candidateCfg)
			applyThinkingOption(callOpts, candidateProvider, candidateThinking, true, ts.agent.ID)
			exec.suppressReasoning = shouldSuppressReasoningFor(candidateThinking)

			resp, err := p.callCandidateWithRetry(
				ctx,
				ts,
				iteration,
				candidateProvider,
				p.hideUnsupportedAudio(ts, []providers.FallbackCandidate{candidate}, candidate.Model, messagesForCall),
				candidateTools,
				candidate.Model,
				callOpts,
				ts.implicitCallTimeout(candidateCfg),
				candidate.StableKey(),
				llmRetrySettings,
			)
			if err != nil {
				return nil, err
			}
			// Reject an unusable response here, not after the chain returns:
			// the chain only advances on an error, and a retry of the whole
			// call would otherwise hit the same empty primary again.
			if p.Cfg != nil {
				if semanticErr := semanticRetryError(p.Cfg.Agents.Defaults, resp); semanticErr != nil {
					// Prefer a candidate that returned partial text over an
					// empty one: a cut-off answer is still better than losing
					// it to a later candidate that returned nothing.
					if lastUnusableResponse == nil ||
						(strings.TrimSpace(lastUnusableResponse.Content) == "" &&
							strings.TrimSpace(resp.Content) != "") {
						lastUnusableResponse = resp
					}
					return nil, &providers.FailoverError{
						Reason:  providers.FailoverUnusable,
						Wrapped: semanticErr,
					}
				}
			}
			// The candidate that answered serves the next request too: its
			// context window drives the tool-result and compaction budgets, and
			// they follow it back up when a larger candidate answers again, so one
			// transient failover does not pin the rest of the turn to the
			// fallback's small window. A candidate with no model config says
			// nothing about its window, so the current budgets stay.
			if candidateCfg != nil {
				exec.setActiveToolBudget(candidateCfg, p.Cfg, ts.agent)
			}
			return resp, nil
		}

		if len(exec.activeCandidates) > 1 && p.Fallback != nil {
			usedFallbackChain = true
			var (
				fbResult *providers.FallbackResult
				fbErr    error
			)
			if hasImageMedia(messagesForCall) {
				fbResult, fbErr = p.Fallback.ExecuteImageCandidate(
					providerCtx,
					exec.activeCandidates,
					func(ctx context.Context, candidate providers.FallbackCandidate) (*providers.LLMResponse, error) {
						return runCandidate(ctx, candidate)
					},
				)
			} else {
				fbResult, fbErr = p.Fallback.ExecuteCandidate(
					providerCtx,
					exec.activeCandidates,
					runCandidate,
				)
			}
			if fbErr != nil {
				al.publishPicoModelFailover(
					turnCtx,
					ts,
					exec.activeCandidates,
					fallbackAttemptsFromError(fbErr),
					"",
					"",
					true,
				)
				// Every candidate was reachable but none returned anything
				// usable: hand the last such response back so the retry loop
				// keeps its usual budget and fallback messages.
				if resp := unusableFallbackResponse(fbErr, lastUnusableResponse); resp != nil {
					return resp, nil
				}
				return nil, fbErr
			}
			if len(fbResult.Attempts) > 0 {
				al.publishPicoModelFailover(
					turnCtx,
					ts,
					exec.activeCandidates,
					fbResult.Attempts,
					fbResult.Provider,
					fbResult.Model,
					false,
				)
			}
			if fbResult.Provider != "" && len(fbResult.Attempts) > 0 {
				logger.InfoCF(
					"agent",
					fmt.Sprintf("Fallback: succeeded with %s/%s after %d attempts",
						fbResult.Provider, fbResult.Model, len(fbResult.Attempts)+1),
					map[string]any{"agent_id": ts.agent.ID, "iteration": iteration},
				)
			}
			for _, candidate := range exec.activeCandidates {
				if candidate.StableKey() != fbResult.IdentityKey {
					continue
				}
				exec.llmModelName = resolvedCandidateModelName(
					[]providers.FallbackCandidate{candidate},
					exec.llmModelName,
				)
				break
			}
			return fbResult.Response, nil
		}
		return chatWithDuration(
			providerCtx, exec.activeProvider, messagesForCall, toolDefsForCall, exec.llmModel, exec.llmOpts,
		)
	}

	// Retry loop
	var err error
	maxRetries := llmRetrySettings.max
	for {
		skipPrimaryFallback := false
		for retry := 0; retry <= maxRetries; retry++ {
			// Push the live prompt size before the request so capable channels
			// (the Web UI context ring) update as the turn grows, including
			// after a mid-turn compaction or a model switch.
			al.notifyContextUsage(ts, exec)
			exec.response, err = callLLM(exec.callMessages, exec.providerToolDefs)
			if err == nil {
				// A provider can answer successfully with nothing usable:
				// empty content or a truncating finish_reason. Retry those
				// through the same budget as network errors, unless the model
				// asked for a tool or the stream already reached the user
				// (a second answer would duplicate it).
				if !streamPublishedVisible(exec) && p.Cfg != nil {
					err = semanticRetryError(p.Cfg.Agents.Defaults, exec.response)
				}
				if err == nil {
					break
				}
				if retry >= maxRetries {
					// Budget exhausted: keep the response and let the turn's
					// normal empty/truncated fallback explain it, instead of
					// turning a routine empty reply into a hard failure.
					logger.WarnCF("agent", "LLM response still unusable after retries", map[string]any{
						"agent_id":      ts.agent.ID,
						"iteration":     iteration,
						"finish_reason": exec.response.FinishReason,
						"retries":       maxRetries,
					})
					err = nil
					break
				}
			}
			if ts.hardAbortRequested() && errors.Is(err, context.Canceled) {
				_ = ts.requestHardAbort()
				exec.abortedByHardAbort = true
				return ControlBreak, nil
			}
			if isConfiguredStreamingVisibleError(err) {
				// The user already saw partial output; switching models now would
				// duplicate or contradict it.
				skipPrimaryFallback = true
				break
			}

			if hasImageMedia(exec.callMessages) && isVisionUnsupportedError(err) {
				return ControlBreak, visionUnsupportedModelError(
					exec.llmModelName,
					len(ts.agent.ImageCandidates) > 0,
				)
			}

			errMsg := strings.ToLower(err.Error())
			retryReason, isTransientError := transientLLMRetryReason(err)
			isContextError := !isTransientError && (strings.Contains(errMsg, "context_length_exceeded") ||
				strings.Contains(errMsg, "context window") ||
				strings.Contains(errMsg, "context_window") ||
				strings.Contains(errMsg, "maximum context length") ||
				strings.Contains(errMsg, "token limit") ||
				strings.Contains(errMsg, "too many tokens") ||
				strings.Contains(errMsg, "max_tokens") ||
				strings.Contains(errMsg, "invalidparameter") ||
				strings.Contains(errMsg, "prompt is too long") ||
				strings.Contains(errMsg, "request too large"))

			// Transport errors inside a fallback chain were already retried per
			// candidate before the chain moved on. The outer loop only retries
			// semantic failures (every candidate returned an unusable response)
			// and single-candidate calls, which do not use the chain.
			if isTransientError && retry < maxRetries &&
				(!usedFallbackChain || retryReason == "semantic") {
				backoff := llmRetrySettings.wait(retry)
				al.emitEvent(
					runtimeevents.KindAgentLLMRetry,
					ts.eventMeta("runTurn", "turn.llm.retry"),
					LLMRetryPayload{
						Attempt:    retry + 1,
						MaxRetries: maxRetries,
						Reason:     retryReason,
						Error:      err.Error(),
						Backoff:    backoff,
					},
				)
				logger.WarnCF("agent", "Transient LLM error, retrying after backoff", map[string]any{
					"error":   err.Error(),
					"reason":  retryReason,
					"retry":   retry,
					"backoff": backoff.String(),
				})
				if sleepErr := sleepWithContext(turnCtx, backoff); sleepErr != nil {
					if ts.hardAbortRequested() {
						_ = ts.requestHardAbort()
						return ControlBreak, nil
					}
					err = sleepErr
					break
				}
				continue
			}

			if isContextError && retry < maxRetries && !ts.opts.NoHistory {
				al.emitEvent(
					runtimeevents.KindAgentLLMRetry,
					ts.eventMeta("runTurn", "turn.llm.retry"),
					LLMRetryPayload{
						Attempt:    retry + 1,
						MaxRetries: maxRetries,
						Reason:     "context_limit",
						Error:      err.Error(),
					},
				)
				logger.WarnCF(
					"agent",
					"Context window error detected, attempting compression",
					map[string]any{
						"error": err.Error(),
						"retry": retry,
					},
				)

				if retry == 0 && !constants.IsInternalChannel(ts.channel) {
					al.bus.PublishOutbound(ctx, outboundMessageForTurn(
						ts,
						"Context window exceeded. Compressing history and retrying...",
					))
				}

				if compactErr := p.ContextManager.Compact(ctx, &CompactRequest{
					SessionKey:         ts.sessionKey,
					Reason:             ContextCompressReasonRetry,
					Budget:             exec.activePromptBudget(),
					Protection:         exec.activeProtection(p.Cfg, ts.agent),
					ActiveTurnMessages: activeTurnMessageCount(ts, exec),
				}); compactErr != nil {
					logger.WarnCF("agent", "Context overflow compact failed", map[string]any{
						"session_key": ts.sessionKey,
						"error":       compactErr.Error(),
					})
				} else {
					p.invalidateUsageAnchor(ts)
				}
				// The retry compacts and trims the prompt, so earlier read
				// results may no longer be visible.
				forgetSeenReads(ts.agent, ts.sessionKey)
				rebuilt := p.reassembleActiveTurn(ctx, ts, exec, skillContextTriggerContextRetryRebuild)
				stableHistory, protectedTurnTail, buildMessages := rebuilt.stable, rebuilt.protected, rebuilt.build
				originalHistoryCount := len(exec.history)
				trimProvider := exec.activeProvider
				if trimProvider == nil {
					trimProvider = ts.agent.Provider
				}
				var fit bool
				var trimmedStableHistory []providers.Message //nolint:prealloc // Replaced by the slice returned from trimming below.
				trimmedStableHistory, exec.callMessages, fit = trimHistoryToFitContextWindowForProvider(
					trimProvider,
					stableHistory,
					func(trimmedHistory []providers.Message) []providers.Message {
						rebuilt := buildMessages(trimmedHistory)
						if exec.gracefulTerminal {
							return append(append([]providers.Message(nil), rebuilt...), ts.interruptHintMessage())
						}
						return rebuilt
					},
					exec.contextWindow,
					exec.providerToolDefs,
					exec.maxTokens,
				)
				exec.history = append(trimmedStableHistory, protectedTurnTail...)
				exec.messages = buildMessages(trimmedStableHistory)
				exec.currentTurnStart = len(exec.messages) - len(protectedTurnTail) - len(exec.loopWarnings)
				if exec.gracefulTerminal {
					msgs := append([]providers.Message(nil), exec.messages...)
					exec.callMessages = append(msgs, ts.interruptHintMessage())
				}
				if dropped := originalHistoryCount - len(exec.history); dropped > 0 {
					logger.WarnCF("agent", "Trimmed rebuilt history after context retry compaction", map[string]any{
						"session_key":     ts.sessionKey,
						"retry":           retry,
						"dropped_msgs":    dropped,
						"remaining_msgs":  len(exec.history),
						"context_window":  exec.contextWindow,
						"max_tokens":      exec.maxTokens,
						"still_overlimit": !fit,
					})
				} else if !fit {
					logger.WarnCF(
						"agent",
						"Context still exceeds budget after retry compaction rebuild",
						map[string]any{
							"session_key":         ts.sessionKey,
							"retry":               retry,
							"history_msgs":        len(exec.history),
							"protected_turn_msgs": len(protectedTurnTail),
							"context_window":      exec.contextWindow,
							"max_tokens":          exec.maxTokens,
						},
					)
				}
				if !fit {
					err = fmt.Errorf(
						"context window still exceeded after retry compaction; refusing to drop active turn messages: %w",
						err,
					)
					break
				}
				continue
			}
			break
		}

		if err == nil || skipPrimaryFallback {
			break
		}
		// A canceled call or turn is not a model failure; the next model
		// would be canceled too.
		if turnCtx.Err() != nil || errors.Is(err, context.Canceled) {
			break
		}
		if baseModelName := p.degradeFromImageModel(ts, exec, err); baseModelName != "" {
			exec.llmModel = exec.activeModel
			exec.llmModelName = baseModelName
			applyTurnThinkingOptions(exec, ts.agent, exec.activeProvider, true)
			refreshNativeSearch()
			err = nil
			continue
		}
		if !exec.usedLight {
			break
		}
		if !p.promoteToPrimary(ts, exec, "light model candidates failed: "+err.Error()) {
			break
		}
		exec.llmModel = exec.activeModel
		exec.llmModelName = resolvedCandidateModelName(exec.activeCandidates, exec.activeModel)
		applyTurnThinkingOptions(exec, ts.agent, exec.activeProvider, true)
		refreshNativeSearch()
		logger.WarnCF("agent", "Light model candidates failed; falling back to primary model", map[string]any{
			"agent_id":  ts.agent.ID,
			"iteration": iteration,
			"error":     err.Error(),
		})
		err = nil
	}

	if err != nil {
		al.emitEvent(
			runtimeevents.KindAgentError,
			ts.eventMeta("runTurn", "turn.error"),
			ErrorPayload{
				Stage:   "llm",
				Message: err.Error(),
			},
		)
		logger.ErrorCF("agent", "LLM call failed",
			map[string]any{
				"agent_id":  ts.agent.ID,
				"iteration": iteration,
				"model":     exec.llmModel,
				"error":     err.Error(),
			})
		return ControlBreak, fmt.Errorf("LLM call failed after retries: %w", err)
	}

	// AfterLLM hook
	if p.Hooks != nil {
		llmResp, decision := p.Hooks.AfterLLM(turnCtx, &LLMHookResponse{
			Meta:     ts.eventMeta("runTurn", "turn.llm.response"),
			Context:  cloneTurnContext(ts.turnCtx),
			Model:    exec.llmModel,
			Response: exec.response,
		})
		switch decision.normalizedAction() {
		case HookActionContinue, HookActionModify:
			if llmResp != nil && llmResp.Response != nil {
				exec.response = llmResp.Response
			}
		case HookActionAbortTurn:
			cancelConfiguredStreamingLLM(turnCtx, exec)
			exec.abortedByHook = true
			return ControlBreak, nil
		case HookActionHardAbort:
			cancelConfiguredStreamingLLM(turnCtx, exec)
			_ = ts.requestHardAbort()
			exec.abortedByHardAbort = true
			return ControlBreak, nil
		}
	}

	// Save finishReason and accumulate usage on the turn state. Use ts directly
	// (the authoritative turn state for this call) rather than a context lookup:
	// the raw ctx passed to CallLLM is not seeded with turnState (only turnCtx
	// is), so turnStateFromContext(ctx) returns nil here and silently dropped
	// both the finish reason and the per-turn token usage. ts is also exactly
	// what the streaming publisher reads via GetTurnUsage at finalize.
	if ts != nil {
		ts.SetLastFinishReason(exec.response.FinishReason)
		ts.AddUsage(exec.llmModelName, exec.response.Usage)
		al.recordTokenBudgetUsage(ts, exec.response.Usage)
	}
	// Remember the real prompt size so the next compaction decision extends it
	// with only the appended messages instead of re-estimating all history.
	p.recordUsageAnchor(ts, exec)

	// Mid-turn routing guard: a light-model turn that grows too large or keeps
	// requesting tools moves the remaining iterations to the primary model.
	p.maybeEscalateLightModel(ts, exec)

	if exec.suppressReasoning {
		exec.response.Reasoning = ""
		exec.response.ReasoningContent = ""
		exec.response.ReasoningDetails = nil
	}
	reasoningContent := responseReasoningContent(exec.response)
	shouldPublishPicoToolCallInterim := ts.channel == "pico" && len(exec.response.ToolCalls) > 0
	if shouldPublishPicoToolCallInterim {
		// Pico tool-call turns publish their reasoning/content/tool summary as a
		// structured sequence after the tool-call payload is normalized below.
	} else if ts.channel == "pico" {
		if exec.streamingPublisher != nil && exec.streamingPublisher.ReasoningPublished() {
			if err := exec.streamingPublisher.FinalizeReasoning(turnCtx, reasoningContent); err != nil {
				logger.WarnCF("agent", "Failed to finalize streamed pico reasoning", map[string]any{
					"channel": ts.channel,
					"chat_id": ts.chatID,
					"error":   err.Error(),
				})
			}
		} else {
			// Publish pico thoughts before the turn context is canceled at return time.
			// The async variant can race with turn teardown and intermittently drop the
			// thought message in CI even though the LLM produced reasoning content.
			al.publishPicoReasoning(turnCtx, reasoningContent, ts.chatID, ts.sessionKey, exec.llmModelName)
		}
	} else {
		go al.handleReasoning(
			turnCtx,
			reasoningContent,
			ts.channel,
			al.targetReasoningChannelID(ts.channel),
		)
	}
	llmResponsePayload := LLMResponsePayload{
		ContentLen:   len(exec.response.Content),
		ToolCalls:    len(exec.response.ToolCalls),
		HasReasoning: exec.response.Reasoning != "" || exec.response.ReasoningContent != "",
	}
	if exec.response.Usage != nil {
		llmResponsePayload.InputTokens = exec.response.Usage.PromptTokens
		llmResponsePayload.OutputTokens = exec.response.Usage.CompletionTokens
		llmResponsePayload.TotalTokens = exec.response.Usage.TotalTokens
	}
	al.emitEvent(
		runtimeevents.KindAgentLLMResponse,
		ts.eventMeta("runTurn", "turn.llm.response"),
		llmResponsePayload,
	)

	llmResponseFields := map[string]any{
		"agent_id":       ts.agent.ID,
		"iteration":      iteration,
		"content_chars":  len(exec.response.Content),
		"tool_calls":     len(exec.response.ToolCalls),
		"finish_reason":  exec.response.FinishReason,
		"reasoning":      exec.response.Reasoning,
		"target_channel": al.targetReasoningChannelID(ts.channel),
		"channel":        ts.channel,
	}
	if exec.response.Usage != nil {
		llmResponseFields["prompt_tokens"] = exec.response.Usage.PromptTokens
		llmResponseFields["completion_tokens"] = exec.response.Usage.CompletionTokens
		llmResponseFields["total_tokens"] = exec.response.Usage.TotalTokens
		llmResponseFields["cache_read_tokens"] = exec.response.Usage.CacheReadTokens
		llmResponseFields["cache_creation_tokens"] = exec.response.Usage.CacheCreationTokens
	}
	logger.DebugCF("agent", "LLM response", llmResponseFields)

	// A tool call written as text is not executed: ask the model once to
	// invoke it natively instead of ending the turn on half-done work. Skipped
	// once the stream already showed the text to the user (a retry would
	// duplicate it). The correction is turn-local like a loop warning.
	if len(exec.response.ToolCalls) == 0 && !exec.gracefulTerminal &&
		exec.textToolCallRetries < maxTextToolCallRetries && !streamPublishedVisible(exec) &&
		looksLikeTextToolCall(exec.response.Content, exec.providerToolDefs) {
		exec.textToolCallRetries++
		cancelConfiguredStreamingLLM(turnCtx, exec)
		logger.WarnCF("agent", "Tool call written as text; asking the model to retry natively",
			map[string]any{
				"agent_id":  ts.agent.ID,
				"iteration": iteration,
				"model":     exec.llmModelName,
			})
		corrected := providers.Message{Role: "assistant", Content: exec.response.Content}
		correction := providers.Message{Role: "system", Content: textToolCallCorrection}
		exec.messages = append(exec.messages, corrected, correction)
		exec.loopWarnings = append(exec.loopWarnings, corrected, correction)
		return ControlContinue, nil
	}

	// No-tool-call path: steering check and direct response
	if len(exec.response.ToolCalls) == 0 || exec.gracefulTerminal {
		responseContent := exec.response.Content
		if responseContent == "" && exec.response.ReasoningContent != "" && ts.channel != "pico" {
			responseContent = exec.response.ReasoningContent
		}
		if steerMsgs := al.dequeueSteeringMessagesForScope(ts.sessionKey); len(steerMsgs) > 0 {
			cancelConfiguredStreamingLLM(turnCtx, exec)
			logger.InfoCF("agent", "Steering arrived after direct LLM response; continuing turn",
				map[string]any{
					"agent_id":       ts.agent.ID,
					"iteration":      iteration,
					"steering_count": len(steerMsgs),
				})
			exec.pendingMessages = append(exec.pendingMessages, steerMsgs...)
			return ControlContinue, nil
		}
		// A SubTurn (and a CLI root turn) may not finish before its async
		// children: let the model react to their results instead of orphaning
		// them.
		if (ts.parentTurnState != nil || ts.joinSubTurns) && !exec.gracefulTerminal {
			if msgs := ts.joinChildren(turnCtx, al.cfg.FilterSensitiveData); len(msgs) > 0 {
				cancelConfiguredStreamingLLM(turnCtx, exec)
				logger.InfoCF("agent", "Joined async children after direct LLM response; continuing turn",
					map[string]any{
						"agent_id":  ts.agent.ID,
						"iteration": iteration,
						"results":   len(msgs),
					})
				exec.pendingMessages = append(exec.pendingMessages, msgs...)
				return ControlContinue, nil
			}
		}

		exec.finalContent = responseContent
		logger.InfoCF("agent", "LLM response without tool calls (direct answer)",
			map[string]any{
				"agent_id":      ts.agent.ID,
				"iteration":     iteration,
				"content_chars": len(exec.finalContent),
			})
		return ControlBreak, nil
	}
	cancelConfiguredStreamingLLM(turnCtx, exec)

	// Tool-call path: normalize and prepare for tool execution
	exec.normalizedToolCalls = make([]providers.ToolCall, 0, len(exec.response.ToolCalls))
	for _, tc := range exec.response.ToolCalls {
		exec.normalizedToolCalls = append(exec.normalizedToolCalls, cliprovider.NormalizeToolCall(tc))
	}

	toolNames := make([]string, 0, len(exec.normalizedToolCalls))
	for _, tc := range exec.normalizedToolCalls {
		toolNames = append(toolNames, tc.Name)
	}
	logger.InfoCF("agent", "LLM requested tool calls",
		map[string]any{
			"agent_id":  ts.agent.ID,
			"tools":     toolNames,
			"count":     len(exec.normalizedToolCalls),
			"iteration": iteration,
		})

	exec.allResponsesHandled = len(exec.normalizedToolCalls) > 0
	assistantMsg := providers.Message{
		Role:             "assistant",
		Content:          exec.response.Content,
		ModelName:        exec.llmModelName,
		ReasoningContent: reasoningContent,
	}
	for _, tc := range exec.normalizedToolCalls {
		argumentsJSON, _ := json.Marshal(tc.Arguments)
		toolFeedbackExplanation := toolFeedbackExplanationForToolCall(
			exec.response,
			tc,
			exec.messages,
		)
		extraContent := tc.ExtraContent
		if strings.TrimSpace(toolFeedbackExplanation) != "" {
			if extraContent == nil {
				extraContent = &providers.ExtraContent{}
			}
			extraContent.ToolFeedbackExplanation = toolFeedbackExplanation
		}
		thoughtSignature := ""
		if tc.Function != nil {
			thoughtSignature = tc.Function.ThoughtSignature
		}
		assistantMsg.ToolCalls = append(assistantMsg.ToolCalls, providers.ToolCall{
			ID:   tc.ID,
			Type: "function",
			Name: tc.Name,
			Function: &providers.FunctionCall{
				Name:             tc.Name,
				Arguments:        string(argumentsJSON),
				ThoughtSignature: thoughtSignature,
			},
			ExtraContent:     extraContent,
			ThoughtSignature: thoughtSignature,
		})
	}
	exec.messages = append(exec.messages, assistantMsg)
	if !ts.opts.NoHistory {
		warnSessionStoreError(
			ts.sessionKey,
			"add full message",
			ts.agent.Sessions.AddFullMessage(ctx, ts.sessionKey, assistantMsg),
		)
		ts.recordPersistedMessage(assistantMsg)
		ts.ingestMessage(turnCtx, al, assistantMsg)
	}
	if shouldPublishPicoToolCallInterim {
		al.publishPicoToolCallInterim(
			turnCtx,
			ts,
			exec.llmModelName,
			reasoningContent,
			exec.response.Content,
			assistantMsg.ToolCalls,
		)
	}

	return ControlToolLoop, nil
}

func restoreToolDefinition(
	current,
	available []providers.ToolDefinition,
	name string,
) []providers.ToolDefinition {
	for _, tool := range current {
		if strings.EqualFold(tool.Function.Name, name) {
			return current
		}
	}
	for _, tool := range available {
		if strings.EqualFold(tool.Function.Name, name) {
			return append(current, tool)
		}
	}
	return current
}

func (p *Pipeline) applyBeforeLLMModelRewrite(ts *turnState, exec *turnExecution) error {
	if p == nil || ts == nil || ts.agent == nil || exec == nil {
		return nil
	}
	rawModel := strings.TrimSpace(exec.llmModel)
	if rawModel == "" {
		return nil
	}

	defaultProvider := "openai"
	if p.Cfg != nil {
		if provider := strings.TrimSpace(p.Cfg.Agents.Defaults.Provider); provider != "" {
			defaultProvider = provider
		}
	}
	defaultProvider = effectiveDefaultProvider(defaultProvider)
	candidates := resolveModelCandidates(p.Cfg, defaultProvider, rawModel, nil)
	if len(candidates) == 0 {
		return fmt.Errorf("hook-selected model %q could not be resolved", rawModel)
	}
	candidate := candidates[0]
	provider := ts.agent.CandidateProviders[candidateProviderKey(candidate)]
	if provider == nil {
		if candidate.ConfigKey == "" && candidate.ConfigIndex == 0 {
			if len(exec.activeCandidates) > 0 &&
				providers.NormalizeProvider(exec.activeCandidates[0].Provider) !=
					providers.NormalizeProvider(candidate.Provider) {
				return fmt.Errorf("hook-selected model %q has no configured provider %q", rawModel, candidate.Provider)
			}
			provider = exec.activeProvider
		} else if len(exec.activeCandidates) > 0 &&
			providers.NormalizeProvider(exec.activeCandidates[0].Provider) ==
				providers.NormalizeProvider(candidate.Provider) &&
			candidateCanInheritProvider(p.Cfg, ts.agent.Workspace, candidate) {
			provider = exec.activeProvider
		} else {
			modelCfg, err := resolvedCandidateModelConfig(p.Cfg, candidate, ts.agent.Workspace)
			if err != nil {
				return fmt.Errorf("resolve hook-selected model %q: %w", rawModel, err)
			}
			factory := providers.CreateProviderFromConfig
			if p.al != nil && p.al.providerFactory != nil {
				factory = p.al.providerFactory
			}
			provider, _, err = factory(modelCfg)
			if err != nil {
				return fmt.Errorf("initialize hook-selected model %q: %w", rawModel, err)
			}
			exec.ownedProviders = append(exec.ownedProviders, provider)
		}
	}
	if provider == nil {
		return fmt.Errorf("hook-selected model %q has no active provider", rawModel)
	}
	exec.activeCandidates = candidates
	exec.activeProvider = provider
	exec.activeModel = resolvedCandidateModel(candidates, rawModel)
	exec.llmModel = exec.activeModel
	modelCfg := resolveActiveModelConfig(p.Cfg, ts.agent.Workspace, candidates, rawModel, defaultProvider)
	exec.setActiveModelConfig(modelCfg, p.Cfg, ts.agent)
	return nil
}

func providerForFallbackCandidate(
	agent *AgentInstance,
	activeProvider providers.LLMProvider,
	activeCandidates []providers.FallbackCandidate,
	candidate providers.FallbackCandidate,
) (providers.LLMProvider, error) {
	if agent != nil {
		if cp, ok := agent.CandidateProviders[candidateProviderKey(candidate)]; ok && cp != nil {
			return cp, nil
		}
	}
	if len(activeCandidates) > 0 &&
		activeCandidates[0].StableKey() == candidate.StableKey() &&
		activeProvider != nil {
		return activeProvider, nil
	}
	if candidate.ConfigKey != "" || candidate.ConfigIndex > 0 {
		return nil, fmt.Errorf("fallback model %q has no initialized configured provider", candidate.Model)
	}
	if len(activeCandidates) > 0 &&
		providers.NormalizeProvider(activeCandidates[0].Provider) != providers.NormalizeProvider(candidate.Provider) {
		return nil, fmt.Errorf("fallback model %q has no configured provider %q", candidate.Model, candidate.Provider)
	}
	if activeProvider == nil {
		return nil, fmt.Errorf("fallback model %q has no active provider", candidate.Model)
	}
	return activeProvider, nil
}

func transientLLMRetryReason(err error) (string, bool) {
	if err == nil {
		return "", false
	}

	// Semantic retries (empty content, retriable finish_reason) use the same
	// budget and backoff as transport failures.
	if errors.Is(err, errSemanticRetry) {
		return "semantic", true
	}

	if failErr := providers.ClassifyError(err, "", ""); failErr != nil {
		switch failErr.Reason {
		case providers.FailoverTimeout:
			if failErr.Status >= 500 {
				return "server_error", true
			}
			return "timeout", true
		case providers.FailoverNetwork:
			return "network", true
		case providers.FailoverRateLimit, providers.FailoverOverloaded:
			return "rate_limit", true
		}
	}

	errMsg := strings.ToLower(err.Error())
	if errors.Is(err, context.DeadlineExceeded) ||
		strings.Contains(errMsg, "deadline exceeded") ||
		strings.Contains(errMsg, "client.timeout") ||
		strings.Contains(errMsg, "timed out") ||
		strings.Contains(errMsg, "timeout exceeded") {
		return "timeout", true
	}

	if strings.Contains(errMsg, "connection reset") ||
		strings.Contains(errMsg, "connection refused") ||
		strings.Contains(errMsg, "broken pipe") ||
		strings.Contains(errMsg, "no such host") ||
		strings.Contains(errMsg, "network is unreachable") ||
		strings.Contains(errMsg, "read tcp") ||
		strings.Contains(errMsg, "write tcp") ||
		strings.Contains(errMsg, "eof") {
		return "network", true
	}

	return "", false
}

// errSemanticRetry marks a well-formed LLM response that should still be
// retried: the model returned no usable answer, or stopped on a finish_reason
// the operator listed in llm_retry_on_finish_reasons.
var errSemanticRetry = errors.New("llm semantic retry")

// semanticRetryError reports whether a successful LLM response should be
// retried. It returns nil when the response is usable as-is.
func semanticRetryError(defaults config.AgentDefaults, resp *providers.LLMResponse) error {
	if resp == nil {
		return nil
	}
	// A tool call carries no assistant text by design; retrying it would
	// throw the call away.
	if len(resp.ToolCalls) > 0 {
		return nil
	}
	if defaults.LLMRetryOnEmptyContent && strings.TrimSpace(resp.Content) == "" {
		return fmt.Errorf("%w: empty content (finish_reason=%q)", errSemanticRetry, resp.FinishReason)
	}
	for _, reason := range defaults.LLMRetryOnFinishReasons {
		if finishReasonMatches(reason, resp.FinishReason) {
			return fmt.Errorf("%w: finish_reason=%q", errSemanticRetry, resp.FinishReason)
		}
	}
	return nil
}

// finishReasonMatches reports whether the response's finish_reason matches a
// configured one. Providers spell truncation two ways: openai_compat rewrites
// "length" to "truncated" on the non-streaming path, while the streaming path
// and the other providers keep "length". Both mean the same thing, so a config
// entry for either must match both.
func finishReasonMatches(configured, actual string) bool {
	if configured == "" || actual == "" {
		return false
	}
	if configured == actual {
		return true
	}
	return isTruncatedFinishReason(configured) && isTruncatedFinishReason(actual)
}

// chatWithDuration calls provider.Chat and stamps the elapsed time on the
// response usage. Throughput reported to clients divides output tokens by this
// duration, so it measures the provider call only: tool execution between calls
// must not dilute the rate.
func chatWithDuration(
	ctx context.Context,
	llm providers.LLMProvider,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	options map[string]any,
) (*providers.LLMResponse, error) {
	start := time.Now()
	resp, err := llm.Chat(ctx, messages, tools, model, options)
	recordProviderDuration(resp, time.Since(start))
	return resp, err
}

func (p *Pipeline) promptInjectionConfig() config.PromptInjectionConfig {
	if p == nil || p.Cfg == nil {
		return config.PromptInjectionConfig{}
	}
	return p.Cfg.Tools.PromptInjection
}

// callCandidateWithRetry performs one fallback candidate call and retries
// transient failures with the same exponential backoff used by the
// single-model path. When the budget is exhausted it returns the last error to
// the chain, which then applies cooldown and advances to the next candidate.
// Retrying here, before failover, keeps a healthy primary from being skipped
// after a single transient error.
func (p *Pipeline) callCandidateWithRetry(
	ctx context.Context,
	ts *turnState,
	iteration int,
	provider providers.LLMProvider,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	opts map[string]any,
	timeout time.Duration,
	rateLimitKey string,
	retry llmRetry,
) (*providers.LLMResponse, error) {
	for attempt := 0; ; attempt++ {
		callCtx := ctx
		cancel := func() {}
		if timeout > 0 {
			callCtx, cancel = context.WithTimeout(ctx, timeout)
		}
		resp, err := chatWithDuration(callCtx, provider, messages, tools, model, opts)
		cancel()
		if err == nil {
			return resp, nil
		}
		if ctx.Err() != nil {
			return nil, err
		}
		reason, retryable := retry.shouldRetry(err, attempt)
		if !retryable {
			return nil, err
		}
		backoff := retry.wait(attempt)
		p.emitCandidateRetry(ts, iteration, attempt+1, retry.max, reason, backoff, model, err)
		if sleepErr := sleepWithContext(ctx, backoff); sleepErr != nil {
			return nil, sleepErr
		}
		// The chain consumed one rate-limit token before the first attempt;
		// each retry is another provider request and needs its own token.
		if p.Fallback != nil && rateLimitKey != "" {
			if acquireErr := p.Fallback.Acquire(ctx, rateLimitKey); acquireErr != nil {
				return nil, acquireErr
			}
		}
	}
}

func (p *Pipeline) emitCandidateRetry(
	ts *turnState,
	iteration, attempt, maxRetries int,
	reason string,
	backoff time.Duration,
	model string,
	err error,
) {
	if p == nil || p.al == nil || ts == nil {
		return
	}
	p.al.emitEvent(
		runtimeevents.KindAgentLLMRetry,
		ts.eventMeta("runTurn", "turn.llm.retry"),
		LLMRetryPayload{
			Attempt:    attempt,
			MaxRetries: maxRetries,
			Reason:     reason,
			Error:      err.Error(),
			Backoff:    backoff,
		},
	)
	logger.WarnCF("agent", "Transient LLM error, retrying candidate after backoff", map[string]any{
		"agent_id":    ts.agent.ID,
		"iteration":   iteration,
		"model":       model,
		"attempt":     attempt,
		"max_retries": maxRetries,
		"reason":      reason,
		"backoff":     backoff.String(),
		"error":       err.Error(),
	})
}

// recordProviderDuration stamps the duration of one provider call so the turn
// aggregate can report generation throughput.
func recordProviderDuration(resp *providers.LLMResponse, elapsed time.Duration) {
	if resp == nil || resp.Usage == nil {
		return
	}
	resp.Usage.DurationMS = elapsed.Milliseconds()
}

// unusableFallbackResponse returns the last unusable response when the chain
// failed solely because every attempted candidate returned one, and nil when
// the error came from anything else (so real failures still surface).
func unusableFallbackResponse(
	err error,
	last *providers.LLMResponse,
) *providers.LLMResponse {
	if last == nil {
		return nil
	}
	var exhausted *providers.FallbackExhaustedError
	if !errors.As(err, &exhausted) {
		return nil
	}
	attempted := false
	for _, attempt := range exhausted.Attempts {
		if attempt.Skipped {
			continue
		}
		attempted = true
		if attempt.Reason != providers.FailoverUnusable &&
			!errors.Is(attempt.Error, errSemanticRetry) {
			return nil
		}
	}
	if !attempted {
		return nil
	}
	return last
}

// streamPublishedVisible reports whether the current call already pushed
// content or reasoning to the user, in which case a retry would duplicate it.
func streamPublishedVisible(exec *turnExecution) bool {
	if exec == nil || exec.streamingPublisher == nil {
		return false
	}
	return exec.streamingPublisher.Published() || exec.streamingPublisher.ReasoningPublished()
}
