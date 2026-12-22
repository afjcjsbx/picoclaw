// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

func (al *AgentLoop) transcribeAudioInMessage(ctx context.Context, msg bus.InboundMessage) (bus.InboundMessage, bool) {
	cfg := al.GetConfig()
	if cfg == nil || !al.hasAudioMedia(msg) {
		return msg, false
	}
	opts := mediaResolveOptionsFor(cfg)
	opts.withAudioModels(cfg, al.nativeAudioModels(msg)...)
	if al.mediaStore == nil {
		// Refs are not resolved without a store, so inline audio reaches a
		// native model untouched.
		return msg, opts.includeAudio
	}
	if !opts.includeAudio && al.transcriber == nil {
		return msg, false
	}

	content, keptMedia, inline, attempted := al.transcribeAudioRefs(ctx, msg.Content, msg.Media, opts)
	if inline > 0 {
		logger.InfoCF("voice", "Passing audio directly to audio-capable model", map[string]any{
			"channel": msg.Channel,
			"chat_id": msg.ChatID,
			"media":   inline,
		})
	}
	if len(attempted) == 0 {
		return msg, inline > 0
	}

	al.sendTranscriptionFeedback(ctx, msg.Channel, msg.ChatID, msg.MessageID, attempted)
	msg.Content = content
	msg.Media = keptMedia
	return msg, true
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
	if al.transcriber == nil || al.mediaStore == nil || len(msg.Media) == 0 {
		return msg
	}
	content, keptMedia, _, attempted := al.transcribeAudioRefs(ctx, msg.Content, msg.Media, opts)
	if len(attempted) == 0 {
		return msg
	}
	msg.Content = content
	msg.Media = keptMedia
	return msg
}

// transcribeAudioRefs walks the media refs of a message and transcribes the
// audio clips that opts would not send inline. It returns the content with the
// transcripts in place of their annotations, the refs that stay attached, how
// many clips stay inline, and the result of every transcription attempt (empty
// for a failed one).
func (al *AgentLoop) transcribeAudioRefs(
	ctx context.Context,
	content string,
	refs []string,
	opts mediaResolveOptions,
) (newContent string, keptMedia []string, inline int, attempted []string) {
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
		slots = append(slots, result.Text)
		attempted = append(attempted, result.Text)
	}
	if len(attempted) == 0 {
		return content, keptMedia, inline, attempted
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
	return newContent, keptMedia, inline, attempted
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
