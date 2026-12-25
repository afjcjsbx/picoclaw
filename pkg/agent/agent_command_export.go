package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/constants"
	"github.com/afjcjsbx/picoclaw/pkg/media"
)

// supportsFileDelivery reports whether channel can receive an exported file as
// a downloadable attachment through the channel manager.
func (al *AgentLoop) supportsFileDelivery(channel string) bool {
	if al == nil || al.channelManager == nil || al.mediaStore == nil {
		return false
	}
	channel = strings.TrimSpace(channel)
	if channel == "" || constants.IsInternalChannel(channel) {
		return false
	}
	ch, ok := al.channelManager.GetChannel(channel)
	if !ok || ch == nil {
		return false
	}
	_, ok = ch.(channels.MediaSender)
	return ok
}

// deliverCommandFile registers an exported file in the media store and sends it
// synchronously to the current chat. Files are cleaned up by the media store's
// cleanup policy, so channels that hand out download URLs (such as the Pico web
// UI) can keep serving the attachment after this call returns.
func (al *AgentLoop) deliverCommandFile(
	ctx context.Context,
	channel string,
	dispatch DispatchRequest,
	agentID, filename, contentType string,
	data []byte,
	caption string,
) error {
	if al.mediaStore == nil {
		return fmt.Errorf("media store not configured")
	}

	filename = sanitizeCommandExportFilename(filename)
	localPath, err := writeUniqueMediaFile(media.TempDir(), filename, data)
	if err != nil {
		return fmt.Errorf("write export file: %w", err)
	}

	// Each export gets its own scope so releasing a failed delivery cannot
	// remove files from earlier or concurrent exports in the same chat.
	scope := fmt.Sprintf("command:export:%s:%s:%s", channel, dispatch.ChatID(), uuid.NewString())
	ref, err := al.mediaStore.Store(localPath, media.MediaMeta{
		Filename:      filename,
		ContentType:   contentType,
		Source:        "command:export",
		CleanupPolicy: media.CleanupPolicyDeleteOnCleanup,
	}, scope)
	if err != nil {
		_ = os.Remove(localPath)
		return fmt.Errorf("register export file: %w", err)
	}

	outbound := bus.OutboundMediaMessage{
		Channel: channel,
		ChatID:  dispatch.ChatID(),
		Context: outboundContextFromInbound(
			dispatch.InboundContext,
			channel,
			dispatch.ChatID(),
			dispatch.ReplyToMessageID(),
		),
		AgentID:    agentID,
		SessionKey: dispatch.SessionKey,
		Scope:      outboundScopeFromSessionScope(dispatch.SessionScope),
		Parts: []bus.MediaPart{{
			Type:        "file",
			Ref:         ref,
			Caption:     caption,
			Filename:    filename,
			ContentType: contentType,
		}},
	}

	if al.channelManager == nil {
		_ = al.mediaStore.ReleaseAll(scope)
		return fmt.Errorf("channel manager not configured")
	}
	if err := al.channelManager.SendMedia(ctx, outbound); err != nil {
		_ = al.mediaStore.ReleaseAll(scope)
		return err
	}
	return nil
}

func sanitizeCommandExportFilename(filename string) string {
	filename = strings.ReplaceAll(strings.TrimSpace(filename), "\\", "/")
	filename = filepath.Base(filename)
	if filename == "" || filename == "." || filename == ".." {
		return "conversation-export.txt"
	}
	return filename
}

func writeUniqueMediaFile(dir, name string, data []byte) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for attempt := 0; attempt < 100; attempt++ {
		candidate := name
		if attempt > 0 {
			candidate = fmt.Sprintf("%s-%d%s", base, attempt, ext)
		}
		path := filepath.Join(dir, candidate)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, writeErr := f.Write(data)
		closeErr := f.Close()
		if writeErr != nil {
			_ = os.Remove(path)
			return "", writeErr
		}
		if closeErr != nil {
			_ = os.Remove(path)
			return "", closeErr
		}
		return path, nil
	}
	return "", fmt.Errorf("could not allocate a unique export filename")
}
