// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/usage"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

// transcriptionUsage is the usage reported by one successful transcription,
// ready to be recorded under the model that served it.
type transcriptionUsage struct {
	Model string
	Usage providers.UsageInfo
}

func (al *AgentLoop) transcribeAudioInMessage(ctx context.Context, msg bus.InboundMessage) (bus.InboundMessage, bool) {
	prepared, hadAudio, usages := al.transcribeAudioInMessageWithUsage(ctx, msg)
	al.recordInboundTranscriptionUsage(ctx, msg, usages)
	return prepared, hadAudio
}

func (al *AgentLoop) transcribeAudioInMessageWithUsage(
	ctx context.Context, msg bus.InboundMessage,
) (bus.InboundMessage, bool, []transcriptionUsage) {
	cfg := al.GetConfig()
	if cfg == nil || !al.hasAudioMedia(msg) {
		return msg, false, nil
	}
	opts := mediaResolveOptionsFor(cfg)
	opts.withAudioModels(cfg, al.nativeAudioModels(msg)...)
	if al.mediaStore == nil {
		// Refs are not resolved without a store, so inline audio reaches a
		// native model untouched.
		return msg, opts.includeAudio, nil
	}
	if !opts.includeAudio && al.transcriber == nil {
		return msg, false, nil
	}

	content, keptMedia, inline, attempted, usages := al.transcribeAudioRefs(ctx, msg.Content, msg.Media, opts)
	if inline > 0 {
		logger.InfoCF("voice", "Passing audio directly to audio-capable model", map[string]any{
			"channel": msg.Channel,
			"chat_id": msg.ChatID,
			"media":   inline,
		})
	}
	if len(attempted) == 0 {
		return msg, inline > 0, usages
	}

	al.sendTranscriptionFeedback(ctx, msg.Channel, msg.ChatID, msg.MessageID, attempted)
	msg.Content = content
	msg.Media = keptMedia
	return msg, true, usages
}

// transcribeUninlinableAudio transcribes the audio refs of a steering message
// that the model now serving the turn cannot take inline. The message was
// prepared against the model that was active when it arrived, which may not be
// the one that picks it up.
func (al *AgentLoop) transcribeUninlinableAudio(
	ctx context.Context,
	msg providers.Message,
	opts mediaResolveOptions,
) providers.Message {
	prepared, _ := al.transcribeUninlinableAudioWithUsage(ctx, msg, opts)
	return prepared
}

// transcribeUninlinableAudioForSession is transcribeUninlinableAudio with the
// turn's session attached, so reported usage is recorded for that session.
func (al *AgentLoop) transcribeUninlinableAudioForSession(
	ctx context.Context,
	agent *AgentInstance,
	sessionKey string,
	msg providers.Message,
	opts mediaResolveOptions,
) providers.Message {
	prepared, usages := al.transcribeUninlinableAudioWithUsage(ctx, msg, opts)
	recordTranscriptionUsages(ctx, agent, sessionKey, usages)
	return prepared
}

func (al *AgentLoop) transcribeUninlinableAudioWithUsage(
	ctx context.Context,
	msg providers.Message,
	opts mediaResolveOptions,
) (providers.Message, []transcriptionUsage) {
	if al.transcriber == nil || al.mediaStore == nil || len(msg.Media) == 0 {
		return msg, nil
	}
	content, keptMedia, _, attempted, usages := al.transcribeAudioRefs(ctx, msg.Content, msg.Media, opts)
	if len(attempted) == 0 {
		return msg, usages
	}
	msg.Content = content
	msg.Media = keptMedia
	return msg, usages
}

// transcribeAudioRefs walks the media refs of a message and transcribes the
// audio clips that opts would not send inline. It returns the content with the
// transcripts in place of their annotations, the refs that stay attached, how
// many clips stay inline, the result of every transcription attempt (empty for
// a failed one), and the usage reported by successful transcriptions.
func (al *AgentLoop) transcribeAudioRefs(
	ctx context.Context,
	content string,
	refs []string,
	opts mediaResolveOptions,
) (newContent string, keptMedia []string, inline int, attempted []string, usages []transcriptionUsage) {
	// Every audio clip takes one slot, so a transcript lines up with the
	// annotation it belongs to even when a clip before it stays inline or could
	// not be transcribed.
	var slots []string
	for _, ref := range refs {
		path, meta, err := al.mediaStore.ResolveWithMeta(ref)
		if err != nil {
			logger.WarnCF("voice", "Failed to resolve media ref", map[string]any{"ref": ref, "error": err})
			keptMedia = append(keptMedia, ref)
			continue
		}
		if !utils.IsAudioFile(meta.Filename, meta.ContentType) {
			keptMedia = append(keptMedia, ref)
			continue
		}
		if opts.inlinesAudio(path, meta) {
			// The selected model takes this clip as audio input: leave the
			// attachment in place so media resolution inlines it instead of
			// calling the transcriber.
			inline++
			slots = append(slots, "")
			keptMedia = append(keptMedia, ref)
			continue
		}
		if opts.includeAudio {
			logger.InfoCF("voice", "Audio clip cannot be sent inline, transcribing instead", map[string]any{
				"ref":      ref,
				"max_size": opts.maxSize,
			})
		}
		if al.transcriber == nil {
			slots = append(slots, "")
			keptMedia = append(keptMedia, ref)
			continue
		}
		result, err := al.transcriber.Transcribe(ctx, path)
		if err != nil {
			logger.WarnCF("voice", "Transcription failed", map[string]any{"ref": ref, "error": err})
			slots = append(slots, "")
			attempted = append(attempted, "")
			keptMedia = append(keptMedia, ref)
			continue
		}
		if result != nil && result.Usage != nil && result.Usage.HasUsage() {
			model := strings.TrimSpace(result.Model)
			if model == "" {
				model = al.fallbackTranscriptionModel()
			}
			usages = append(usages, transcriptionUsage{
				Model: model,
				Usage: result.Usage.UsageInfo(),
			})
		}
		slots = append(slots, result.Text)
		attempted = append(attempted, result.Text)
	}
	if len(attempted) == 0 {
		return content, keptMedia, inline, attempted, usages
	}

	// Replace audio annotations sequentially with transcriptions.
	idx := 0
	newContent = audioAnnotationRe.ReplaceAllStringFunc(content, func(match string) string {
		if idx >= len(slots) {
			return match
		}
		text := slots[idx]
		idx++
		if text == "" {
			return match
		}
		return "[voice: " + text + "]"
	})

	// Append any remaining transcriptions not matched by an annotation.
	for ; idx < len(slots); idx++ {
		if slots[idx] != "" {
			newContent += "\n[voice: " + slots[idx] + "]"
		}
	}
	return newContent, keptMedia, inline, attempted, usages
}

func (al *AgentLoop) fallbackTranscriptionModel() string {
	if cfg := al.GetConfig(); cfg != nil {
		if name := strings.TrimSpace(cfg.Voice.ModelName); name != "" {
			return name
		}
	}
	if al.transcriber != nil {
		if name := strings.TrimSpace(al.transcriber.Name()); name != "" {
			return name
		}
	}
	return usage.UnknownModel
}

func (al *AgentLoop) recordInboundTranscriptionUsage(
	ctx context.Context, msg bus.InboundMessage, usages []transcriptionUsage,
) {
	if len(usages) == 0 || msg.Channel == "system" {
		return
	}
	normalized := bus.NormalizeInboundMessage(msg)
	route, agent, err := al.resolveMessageRoute(normalized)
	if err != nil {
		logger.WarnCF("voice", "Failed to resolve session for transcription usage", map[string]any{
			"error": err.Error(),
		})
		return
	}
	if agent == nil {
		return
	}
	allocation := al.allocateRouteSession(route, normalized)
	sessionKey := resolveScopeKey(allocation.SessionKey, effectiveSessionKey(normalized))
	recordTranscriptionUsages(ctx, agent, sessionKey, usages)
}

// RecordTranscriptionUsage attributes transcription usage performed outside the
// agent turn loop (for example by the realtime voice agent) to the session the
// message would route to.
func (al *AgentLoop) RecordTranscriptionUsage(
	ctx context.Context, msg bus.InboundMessage, model string, u providers.UsageInfo,
) {
	if al == nil || !u.HasUsage() {
		return
	}
	al.recordInboundTranscriptionUsage(ctx, msg, []transcriptionUsage{{Model: model, Usage: u}})
}

func recordTranscriptionUsages(
	ctx context.Context, agent *AgentInstance, sessionKey string, usages []transcriptionUsage,
) {
	if agent == nil {
		return
	}
	for _, u := range usages {
		recordSessionUsage(ctx, agent.Sessions, sessionKey, u.Model, u.Usage)
	}
}

func (al *AgentLoop) sendTranscriptionFeedback(
	ctx context.Context,
	channel, chatID, messageID string,
	validTexts []string,
) {
	if !al.cfg.Voice.EchoTranscription {
		return
	}
	if al.channelManager == nil {
		return
	}

	var nonEmpty []string
	for _, t := range validTexts {
		if t != "" {
			nonEmpty = append(nonEmpty, t)
		}
	}

	var feedbackMsg string
	if len(nonEmpty) > 0 {
		feedbackMsg = "Transcript: " + strings.Join(nonEmpty, "\n")
	} else {
		feedbackMsg = "No voice detected in the audio"
	}

	err := al.channelManager.SendMessage(ctx, bus.OutboundMessage{
		Context:          bus.NewOutboundContext(channel, chatID, messageID),
		Content:          feedbackMsg,
		ReplyToMessageID: messageID,
	})
	if err != nil {
		logger.WarnCF("voice", "Failed to send transcription feedback", map[string]any{"error": err.Error()})
	}
}
