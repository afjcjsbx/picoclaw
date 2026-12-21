// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

func (al *AgentLoop) transcribeAudioInMessage(ctx context.Context, msg bus.InboundMessage) (bus.InboundMessage, bool) {
	if !al.hasAudioMedia(msg) {
		return msg, false
	}
	nativeModels := al.nativeAudioModels(msg)
	if al.mediaStore == nil {
		// Refs are not resolved without a store, so inline audio reaches a
		// native model untouched.
		return msg, nativeModels != nil
	}
	if nativeModels == nil && al.transcriber == nil {
		return msg, false
	}

	maxSize := 0
	if nativeModels != nil {
		maxSize = al.GetConfig().Agents.Defaults.GetMaxMediaSize()
	}

	// Walk the audio media refs in order. Every audio clip takes one slot, so a
	// transcript lines up with the annotation it belongs to even when a clip
	// before it is passed on natively or could not be transcribed.
	var slots, attempted []string
	var keptMedia []string
	native := 0
	for _, ref := range msg.Media {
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
		if nativeModels != nil && audioClipInlinable(nativeModels, path, meta, maxSize) {
			// The selected model takes this clip as audio input: leave the
			// attachment in place so media resolution inlines it instead of
			// calling the transcriber.
			native++
			slots = append(slots, "")
			keptMedia = append(keptMedia, ref)
			continue
		}
		if nativeModels != nil {
			logger.InfoCF("voice", "Audio clip cannot be sent inline, transcribing instead", map[string]any{
				"ref":      ref,
				"max_size": maxSize,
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

	if native > 0 {
		logger.InfoCF("voice", "Passing audio directly to audio-capable model", map[string]any{
			"channel": msg.Channel,
			"chat_id": msg.ChatID,
			"media":   native,
		})
	}
	if len(attempted) == 0 {
		return msg, native > 0
	}

	al.sendTranscriptionFeedback(ctx, msg.Channel, msg.ChatID, msg.MessageID, attempted)

	// Replace audio annotations sequentially with transcriptions.
	idx := 0
	newContent := audioAnnotationRe.ReplaceAllStringFunc(msg.Content, func(match string) string {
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

	msg.Content = newContent
	msg.Media = keptMedia
	return msg, true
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
