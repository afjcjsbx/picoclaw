// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package agent

import (
	"os"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

// agentModelSnapshot returns the agent model state under the model lock.
func agentModelSnapshot(
	agent *AgentInstance,
) (model string, candidates []providers.FallbackCandidate, workspace string) {
	if agent == nil {
		return "", nil, ""
	}
	modelMu := agent.modelStateMutex()
	modelMu.RLock()
	defer modelMu.RUnlock()
	return agent.Model, append([]providers.FallbackCandidate(nil), agent.Candidates...), agent.Workspace
}

// fallbackModelConfigForAudioCheck synthesizes a model config when the active
// model has no model_list entry (for example an injected provider in tests or
// a legacy provider/model string).
func fallbackModelConfigForAudioCheck(
	candidates []providers.FallbackCandidate,
	modelName string,
) *config.ModelConfig {
	if len(candidates) > 0 {
		candidate := candidates[0]
		if strings.TrimSpace(candidate.Provider) != "" || strings.TrimSpace(candidate.Model) != "" {
			return &config.ModelConfig{
				Provider: candidate.Provider,
				Model:    candidate.Model,
			}
		}
	}
	if strings.TrimSpace(modelName) != "" {
		return &config.ModelConfig{Model: modelName}
	}
	return nil
}

// audioModelConfig resolves the config of the model that serves a call,
// falling back to a synthesized one when it has no model_list entry.
func audioModelConfig(
	cfg *config.Config,
	workspace string,
	candidates []providers.FallbackCandidate,
	modelName string,
) *config.ModelConfig {
	modelCfg := resolveActiveModelConfig(
		cfg,
		workspace,
		candidates,
		modelName,
		cfg.Agents.Defaults.Provider,
	)
	if modelCfg == nil {
		modelCfg = fallbackModelConfigForAudioCheck(candidates, modelName)
	}
	return modelCfg
}

// modelConfigSupportsNativeAudio reports whether the resolved model config for
// the active candidate supports native audio input.
func modelConfigSupportsNativeAudio(
	cfg *config.Config,
	workspace string,
	candidates []providers.FallbackCandidate,
	modelName string,
) bool {
	if cfg == nil {
		return false
	}
	return providers.ModelSupportsAudioInput(audioModelConfig(cfg, workspace, candidates, modelName))
}

// nativeAudioModelConfig returns the config of the model that will handle msg
// when that model can receive audio clips directly, and nil when it cannot (the
// clips then go through transcription).
func (al *AgentLoop) nativeAudioModelConfig(msg bus.InboundMessage) *config.ModelConfig {
	if al == nil {
		return nil
	}
	cfg := al.GetConfig()
	if cfg == nil {
		return nil
	}
	route, agent, err := al.resolveMessageRoute(msg)
	if err != nil || agent == nil {
		return nil
	}
	sessionKey := resolveScopeKey(
		al.allocateRouteSession(route, msg).SessionKey,
		effectiveSessionKey(msg),
	)
	modelName, candidates, workspace := agentModelSnapshot(agent)
	if override := al.sessionModel(sessionModelKey{agentID: agent.ID, sessionKey: sessionKey}); override != nil {
		modelName = override.model
		candidates = append([]providers.FallbackCandidate(nil), override.candidates...)
	}
	modelCfg := audioModelConfig(cfg, workspace, candidates, modelName)
	if !providers.ModelSupportsAudioInput(modelCfg) {
		return nil
	}
	return modelCfg
}

// audioClipInlinable reports whether the stored clip can be sent inline to
// modelCfg, so the caller can keep it as media instead of transcribing it. It
// mirrors what media resolution will do: the container must be one the model's
// wire format accepts and the file must fit in maxSize bytes, otherwise the
// clip would be dropped there and the model would never hear it.
func audioClipInlinable(modelCfg *config.ModelConfig, localPath string, meta media.MediaMeta, maxSize int) bool {
	info, err := os.Stat(localPath)
	if err != nil || info.Size() > int64(maxSize) {
		return false
	}
	mime, ok := canonicalAudioMIME(localPath, detectMIME(localPath, meta), meta)
	return ok && providers.ModelAcceptsAudioMIME(modelCfg, mime)
}

// withAudioModel enables inline audio for modelCfg when it takes audio natively,
// limited to the containers its wire format accepts.
func (o *mediaResolveOptions) withAudioModel(modelCfg *config.ModelConfig) {
	if !providers.ModelSupportsAudioInput(modelCfg) {
		return
	}
	o.includeAudio = true
	o.audioMIMEOK = func(mime string) bool { return providers.ModelAcceptsAudioMIME(modelCfg, mime) }
}

// hasAudioMedia reports whether msg carries a resolvable audio attachment.
func (al *AgentLoop) hasAudioMedia(msg bus.InboundMessage) bool {
	for _, ref := range msg.Media {
		if al.mediaStore == nil {
			if strings.HasPrefix(strings.ToLower(ref), "data:audio/") {
				return true
			}
			continue
		}
		_, meta, err := al.mediaStore.ResolveWithMeta(ref)
		if err != nil {
			if strings.HasPrefix(strings.ToLower(ref), "data:audio/") {
				return true
			}
			continue
		}
		if utils.IsAudioFile(meta.Filename, meta.ContentType) {
			return true
		}
	}
	return false
}

// mediaResolveOptionsForTurn builds media resolution options for the agent's
// primary model serving the turn.
func mediaResolveOptionsForTurn(cfg *config.Config, agent *AgentInstance) mediaResolveOptions {
	opts := mediaResolveOptionsFor(cfg)
	if agent != nil {
		modelName, candidates, workspace := agentModelSnapshot(agent)
		opts.withAudioModel(audioModelConfig(cfg, workspace, candidates, modelName))
	}
	return opts
}

// mediaResolveOptionsForActiveModel builds media resolution options for the
// model currently serving the turn. Steering messages that arrive mid-turn are
// resolved with these options so audio keeps flowing to an audio-capable model.
func mediaResolveOptionsForActiveModel(
	cfg *config.Config,
	ts *turnState,
	exec *turnExecution,
) mediaResolveOptions {
	opts := mediaResolveOptionsFor(cfg)
	if exec != nil && exec.activeModelConfig != nil {
		opts.withAudioModel(exec.activeModelConfig)
		return opts
	}
	if ts != nil && ts.agent != nil {
		var modelName string
		var candidates []providers.FallbackCandidate
		if exec != nil {
			modelName = exec.activeModel
			candidates = exec.activeCandidates
		}
		if len(candidates) == 0 {
			modelName, candidates, _ = agentModelSnapshot(ts.agent)
		}
		opts.withAudioModel(audioModelConfig(cfg, ts.agent.Workspace, candidates, modelName))
	}
	return opts
}

func currentTurnHasInlineAudio(messages []providers.Message) bool {
	for _, msg := range messages {
		for _, media := range msg.Media {
			if strings.HasPrefix(media, "data:audio/") {
				return true
			}
		}
	}
	return false
}
