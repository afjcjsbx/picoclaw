// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package agent

import (
	"os"
	"slices"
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

// nativeAudioModels returns the configs of the models that will serve msg when
// every one of them can receive audio directly, and nil when any cannot (the
// clips then go through transcription). A turn with an image goes to the image
// model, so a clip may only stay inline if both the base model it is resolved
// for and the image model it is routed to take it.
func (al *AgentLoop) nativeAudioModels(msg bus.InboundMessage) []*config.ModelConfig {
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
	models := []*config.ModelConfig{audioModelConfig(cfg, workspace, candidates, modelName)}
	if len(agent.ImageCandidates) > 0 && al.hasImageAttachment(msg) {
		imageCandidates := append([]providers.FallbackCandidate(nil), agent.ImageCandidates...)
		imageModel := resolvedCandidateModel(imageCandidates, strings.TrimSpace(cfg.Agents.Defaults.GetImageModel()))
		models = append(models, audioModelConfig(cfg, workspace, imageCandidates, imageModel))
	}
	for _, modelCfg := range models {
		if !takesAudioNatively(cfg, modelCfg) {
			return nil
		}
	}
	return models
}

// takesAudioNatively reports whether modelCfg should receive audio clips
// directly. A configured voice.model_name is an explicit transcription choice,
// so a model that is only recognized by name (the implicit detection) does not
// override it; declaring audio in the model entry's input_modalities does.
func takesAudioNatively(cfg *config.Config, modelCfg *config.ModelConfig) bool {
	if !providers.ModelSupportsAudioInput(modelCfg) {
		return false
	}
	return len(modelCfg.InputModalities) > 0 || strings.TrimSpace(cfg.Voice.ModelName) == ""
}

// withAudioModels enables inline audio when every model in modelCfgs takes
// audio natively, limited to the containers each of their wire formats accepts.
func (o *mediaResolveOptions) withAudioModels(cfg *config.Config, modelCfgs ...*config.ModelConfig) {
	if len(modelCfgs) == 0 {
		return
	}
	for _, modelCfg := range modelCfgs {
		if !takesAudioNatively(cfg, modelCfg) {
			return
		}
	}
	o.includeAudio = true
	o.audioMIMEOK = func(mime string) bool {
		for _, modelCfg := range modelCfgs {
			if !providers.ModelAcceptsAudioMIME(modelCfg, mime) {
				return false
			}
		}
		return true
	}
}

// inlinesAudio reports whether media resolution under o sends the stored clip
// inline: audio is enabled, the container is one the wire format accepts and the
// file fits in maxSize bytes. Callers use it to transcribe the clips that would
// otherwise be dropped there, leaving the model with a bare path tag.
func (o *mediaResolveOptions) inlinesAudio(localPath string, meta media.MediaMeta) bool {
	if !o.includeAudio {
		return false
	}
	info, err := os.Stat(localPath)
	if err != nil || info.Size() > int64(o.maxSize) {
		return false
	}
	mime, ok := canonicalAudioMIME(localPath, detectMIME(localPath, meta), meta)
	return ok && (o.audioMIMEOK == nil || o.audioMIMEOK(mime))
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

// hasImageAttachment reports whether msg carries an image attachment.
func (al *AgentLoop) hasImageAttachment(msg bus.InboundMessage) bool {
	if al.mediaStore == nil {
		return false
	}
	for _, ref := range msg.Media {
		path, meta, err := al.mediaStore.ResolveWithMeta(ref)
		if err == nil && strings.HasPrefix(detectMIME(path, meta), "image/") {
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
		opts.withAudioModels(cfg, audioModelConfig(cfg, workspace, candidates, modelName))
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
		opts.withAudioModels(cfg, exec.activeModelConfig)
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
		opts.withAudioModels(cfg, audioModelConfig(cfg, ts.agent.Workspace, candidates, modelName))
	}
	return opts
}

func isInlineAudio(media string) bool {
	return strings.HasPrefix(media, "data:audio/")
}

func messageHasInlineAudio(msg providers.Message) bool {
	return slices.ContainsFunc(msg.Media, isInlineAudio)
}

func currentTurnHasInlineAudio(messages []providers.Message) bool {
	return slices.ContainsFunc(messages, messageHasInlineAudio)
}

// inlineAudioAccepted reports whether modelCfg may receive the inline audio in
// messages: it must take audio natively and accept the container of every clip.
func inlineAudioAccepted(cfg *config.Config, modelCfg *config.ModelConfig, messages []providers.Message) bool {
	if !takesAudioNatively(cfg, modelCfg) {
		return false
	}
	for _, msg := range messages {
		for _, item := range msg.Media {
			if !isInlineAudio(item) {
				continue
			}
			header, _, _ := strings.Cut(strings.TrimPrefix(item, "data:"), ",")
			mime, _, _ := strings.Cut(header, ";")
			if !providers.ModelAcceptsAudioMIME(modelCfg, mime) {
				return false
			}
		}
	}
	return true
}

const audioUnavailableNote = "[Audio omitted: the model serving this call cannot process audio]"

// stripInlineAudio returns messages with inline audio removed and a note in its
// place, for a model that cannot take the clip. The original messages stay as
// they are so the next call still sends the clip to a model that can.
func stripInlineAudio(messages []providers.Message) []providers.Message {
	out := make([]providers.Message, len(messages))
	for i, msg := range messages {
		if messageHasInlineAudio(msg) {
			msg.Media = slices.DeleteFunc(slices.Clone(msg.Media), isInlineAudio)
			if len(msg.Media) == 0 {
				msg.Media = nil
			}
			msg.Content = strings.TrimSpace(msg.Content + " " + audioUnavailableNote)
		}
		out[i] = msg
	}
	return out
}
