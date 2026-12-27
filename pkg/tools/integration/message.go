package integrationtools

import (
	"context"
	"fmt"
	"maps"
	"mime"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/h2non/filetype"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	fstools "github.com/afjcjsbx/picoclaw/pkg/tools/fs"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type SendCallbackWithContext func(
	ctx context.Context,
	channel, chatID, content, replyToMessageID string,
	mediaParts []bus.MediaPart,
) error

type messageMediaArg struct {
	Path     string
	Type     string
	Filename string
}

// sentTarget records the channel+chatID that the message tool sent to.
type sentTarget struct {
	Channel string
	ChatID  string
}

type MessageTool struct {
	sendCallback      SendCallbackWithContext
	workspace         string
	restrict          bool
	maxFileSize       int
	mediaStore        media.MediaStore
	allowPaths        []*regexp.Regexp
	localMediaEnabled bool
	targets           map[string]config.MessageTarget
	mu                sync.Mutex
	sentTargets       map[string][]sentTarget
}

func NewMessageTool() *MessageTool {
	return &MessageTool{
		sentTargets: make(map[string][]sentTarget),
	}
}

func (t *MessageTool) Name() string {
	return "message"
}

func (t *MessageTool) Description() string {
	if !t.localMediaEnabled {
		return "Send a text message to the user on a chat channel."
	}
	return "Send a message to the user on a chat channel. Supports text-only, media-only, or text with media attachments."
}

func (t *MessageTool) Parameters() map[string]any {
	properties := map[string]any{
		"content": map[string]any{
			"type":        "string",
			"description": "Optional message text. When media is present, this text is used as the caption/body for the media message.",
		},
		"channel": map[string]any{
			"type":        "string",
			"description": "Optional: target channel (telegram, whatsapp, etc.)",
		},
		"chat_id": map[string]any{
			"type":        "string",
			"description": "Optional: target chat/user ID. Defaults to the current conversation; required when channel is a different channel",
		},
		"reply_to_message_id": map[string]any{
			"type":        "string",
			"description": "Optional: reply target message ID for channels that support threaded replies",
		},
	}
	if len(t.targets) > 0 {
		properties["target"] = map[string]any{
			"type": "string",
			"description": "Optional: named destination, used instead of channel and chat_id. Available: " +
				strings.Join(slices.Sorted(maps.Keys(t.targets)), ", "),
		}
	}
	params := map[string]any{
		"type":       "object",
		"properties": properties,
		"required":   []string{"content"},
	}
	if t.localMediaEnabled {
		properties["media"] = map[string]any{
			"type":        "array",
			"description": "Optional local media attachments to send with the message. Requires tools.message.media_enabled.",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{
						"type":        "string",
						"description": "Path to the local file. Relative paths are resolved from workspace.",
					},
					"type": map[string]any{
						"type":        "string",
						"description": "Optional media type hint: image, audio, video, or file.",
					},
					"filename": map[string]any{
						"type":        "string",
						"description": "Optional display filename. Defaults to the basename of path.",
					},
				},
				"required": []string{"path"},
			},
		}
		delete(params, "required")
		params["anyOf"] = []map[string]any{
			{"required": []string{"content"}},
			{"required": []string{"media"}},
		}
	}
	return params
}

func (t *MessageTool) ConfigureLocalMedia(
	workspace string,
	restrict bool,
	maxFileSize int,
	allowPaths []*regexp.Regexp,
) {
	t.workspace = workspace
	t.restrict = restrict
	if maxFileSize <= 0 {
		maxFileSize = config.DefaultMaxMediaSize
	}
	t.maxFileSize = maxFileSize
	t.allowPaths = allowPaths
	t.localMediaEnabled = true
}

func (t *MessageTool) SetMediaStore(store media.MediaStore) {
	t.mediaStore = store
}

// ResetSentInRound resets the per-round send tracker for the given session key.
// Called by the agent loop at the start of each inbound message processing round.
func (t *MessageTool) ResetSentInRound(sessionKey string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	// Delete the key entirely to prevent unbounded map growth over time
	// with many unique sessions. Truncating the slice keeps the key alive.
	delete(t.sentTargets, sessionKey)
}

// HasSentInRound returns true if the message tool sent a message during the current round.
func (t *MessageTool) HasSentInRound(sessionKey string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.sentTargets[sessionKey]) > 0
}

// HasSentTo returns true if the message tool sent to the specific channel+chatID
// during the current round. Used by PublishResponseIfNeeded to avoid suppressing
// the final response when the message tool only sent to a different conversation.
func (t *MessageTool) HasSentTo(sessionKey, channel, chatID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, st := range t.sentTargets[sessionKey] {
		if st.Channel == channel && st.ChatID == chatID {
			return true
		}
	}
	return false
}

// SetTargets installs the named destinations accepted by the target argument.
func (t *MessageTool) SetTargets(targets map[string]config.MessageTarget) {
	t.targets = targets
}

// usableTarget returns the named target when it exists and the current
// session may use it. Unknown and unavailable targets are indistinguishable to
// the caller.
func (t *MessageTool) usableTarget(ctx context.Context, name string) (config.MessageTarget, bool) {
	target, ok := t.targets[name]
	if !ok || !target.UsableFrom(toolshared.ToolChannel(ctx), toolshared.ToolChatID(ctx)) {
		return config.MessageTarget{}, false
	}
	return target, true
}

func (t *MessageTool) SetSendCallback(callback SendCallbackWithContext) {
	t.sendCallback = callback
}

// resolveDestination fills in the channel and chat ID of a message or reaction
// call from the current conversation. A chat ID only identifies a chat on the
// transport that issued it, so it is inherited only when the target channel is
// the current one; any other channel needs an explicit chat_id.
func resolveDestination(ctx context.Context, channel, chatID string) (string, string, error) {
	current := toolshared.ToolChannel(ctx)
	if channel == "" {
		channel = current
	}
	if chatID == "" {
		if channel != current {
			return "", "", fmt.Errorf(
				"chat_id is required when targeting channel %q from a different conversation; "+
					"pass the platform chat ID (for webhook channels, the webhook target name such as \"default\")",
				channel,
			)
		}
		chatID = toolshared.ToolChatID(ctx)
	}
	return channel, chatID, nil
}

func (t *MessageTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	content, _ := args["content"].(string)
	content = strings.TrimSpace(content)
	mediaArgs, err := parseMessageMediaArgs(args["media"])
	if err != nil {
		return &toolshared.ToolResult{ForLLM: err.Error(), IsError: true}
	}
	if len(mediaArgs) > 0 && !t.localMediaEnabled {
		return &toolshared.ToolResult{
			ForLLM:  "message media attachments are disabled; enable tools.message.media_enabled to send local media through message",
			IsError: true,
		}
	}
	if content == "" && len(mediaArgs) == 0 {
		return &toolshared.ToolResult{ForLLM: "content or media is required", IsError: true}
	}

	channel, _ := args["channel"].(string)
	chatID, _ := args["chat_id"].(string)
	targetName, _ := args["target"].(string)
	targetName = strings.TrimSpace(targetName)
	replyToMessageID, _ := args["reply_to_message_id"].(string)

	// label names the destination in everything the model sees. For a named
	// target it is the alias, so the platform chat ID never reaches the model.
	var label string
	if targetName != "" {
		if channel != "" || chatID != "" {
			return &toolshared.ToolResult{ForLLM: "target cannot be combined with channel or chat_id", IsError: true}
		}
		target, ok := t.usableTarget(ctx, targetName)
		if !ok {
			return &toolshared.ToolResult{ForLLM: fmt.Sprintf("unknown message target %q", targetName), IsError: true}
		}
		channel, chatID, label = target.Channel, string(target.ChatID), fmt.Sprintf("target %q", targetName)
	} else {
		var destErr error
		channel, chatID, destErr = resolveDestination(ctx, channel, chatID)
		if destErr != nil {
			return &toolshared.ToolResult{ForLLM: destErr.Error(), IsError: true}
		}
		label = channel + ":" + chatID
	}

	if channel == "" || chatID == "" {
		return &toolshared.ToolResult{ForLLM: "No target channel/chat specified", IsError: true}
	}

	if t.sendCallback == nil {
		return &toolshared.ToolResult{ForLLM: "Message sending not configured", IsError: true}
	}

	parts, err := t.buildMediaParts(channel, chatID, content, mediaArgs)
	if err != nil {
		return &toolshared.ToolResult{ForLLM: err.Error(), IsError: true, Err: err}
	}

	if err := t.sendCallback(ctx, channel, chatID, content, replyToMessageID, parts); err != nil {
		forLLM := fmt.Sprintf("sending message: %v", err)
		if targetName != "" {
			// Channel errors embed the destination chat ID; keep the cause in
			// Err for the gateway log and give the model only the alias.
			forLLM = fmt.Sprintf("sending message to %s failed; see the gateway log for the cause", label)
		}
		return &toolshared.ToolResult{ForLLM: forLLM, IsError: true, Err: err}
	}

	sessionKey := toolshared.ToolSessionKey(ctx)
	t.mu.Lock()
	t.sentTargets[sessionKey] = append(t.sentTargets[sessionKey], sentTarget{Channel: channel, ChatID: chatID})
	t.mu.Unlock()

	status := fmt.Sprintf("Message sent to %s", label)
	if len(parts) > 0 {
		status = fmt.Sprintf("Message with %d media attachment(s) sent to %s", len(parts), label)
	}

	return &toolshared.ToolResult{
		ForLLM: status,
		Silent: true,
	}
}

func parseMessageMediaArgs(raw any) ([]messageMediaArg, error) {
	if raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("media must be an array")
	}
	result := make([]messageMediaArg, 0, len(items))
	for i, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("media[%d] must be an object", i)
		}
		path, _ := obj["path"].(string)
		path = strings.TrimSpace(path)
		if path == "" {
			return nil, fmt.Errorf("media[%d].path is required", i)
		}
		typ, _ := obj["type"].(string)
		filename, _ := obj["filename"].(string)
		result = append(result, messageMediaArg{
			Path:     path,
			Type:     strings.TrimSpace(typ),
			Filename: strings.TrimSpace(filename),
		})
	}
	return result, nil
}

func (t *MessageTool) buildMediaParts(
	channel, chatID, content string,
	mediaArgs []messageMediaArg,
) ([]bus.MediaPart, error) {
	if len(mediaArgs) == 0 {
		return nil, nil
	}
	if !t.localMediaEnabled {
		return nil, fmt.Errorf("message media attachments are disabled")
	}
	if t.mediaStore == nil {
		return nil, fmt.Errorf("media store not configured")
	}
	if strings.TrimSpace(t.workspace) == "" {
		return nil, fmt.Errorf("message media delivery is not configured")
	}

	scope := fmt.Sprintf("tool:message:%s:%s", channel, chatID)
	parts := make([]bus.MediaPart, 0, len(mediaArgs))
	for i, item := range mediaArgs {
		resolved, err := fstools.ValidateReadablePathWithAllowPaths(item.Path, t.workspace, t.restrict, t.allowPaths)
		if err != nil {
			return nil, fmt.Errorf("invalid media[%d].path: %w", i, err)
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return nil, fmt.Errorf("media[%d] file not found: %w", i, err)
		}
		if info.IsDir() {
			return nil, fmt.Errorf("media[%d] path is a directory, expected a file", i)
		}
		if t.maxFileSize > 0 && info.Size() > int64(t.maxFileSize) {
			return nil, fmt.Errorf("media[%d] file too large: %d bytes (max %d bytes)", i, info.Size(), t.maxFileSize)
		}

		filename := item.Filename
		if filename == "" {
			filename = filepath.Base(resolved)
		}
		contentType := detectMessageMediaType(resolved)
		partType := normalizeMessageMediaType(item.Type, filename, contentType)
		ref, err := t.mediaStore.Store(resolved, media.MediaMeta{
			Filename:      filename,
			ContentType:   contentType,
			Source:        "tool:message",
			CleanupPolicy: media.CleanupPolicyForgetOnly,
		}, scope)
		if err != nil {
			return nil, fmt.Errorf("failed to register media[%d]: %w", i, err)
		}

		part := bus.MediaPart{
			Type:        partType,
			Ref:         ref,
			Filename:    filename,
			ContentType: contentType,
		}
		if i == 0 && content != "" {
			part.Caption = content
		}
		parts = append(parts, part)
	}
	return parts, nil
}

func detectMessageMediaType(path string) string {
	kind, err := filetype.MatchFile(path)
	if err == nil && kind != filetype.Unknown {
		return kind.MIME.Value
	}
	if ext := filepath.Ext(path); ext != "" {
		if t := mime.TypeByExtension(ext); t != "" {
			return t
		}
	}
	return "application/octet-stream"
}

func normalizeMessageMediaType(typeHint, filename, contentType string) string {
	switch strings.ToLower(strings.TrimSpace(typeHint)) {
	case "image", "audio", "video", "file":
		return strings.ToLower(strings.TrimSpace(typeHint))
	}

	ct := strings.ToLower(strings.TrimSpace(contentType))
	switch {
	case strings.HasPrefix(ct, "image/"):
		return "image"
	case strings.HasPrefix(ct, "audio/"):
		return "audio"
	case strings.HasPrefix(ct, "video/"):
		return "video"
	}

	switch strings.ToLower(filepath.Ext(filename)) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp":
		return "image"
	case ".mp3", ".wav", ".ogg", ".oga", ".m4a", ".flac":
		return "audio"
	case ".mp4", ".mov", ".mkv", ".webm", ".avi":
		return "video"
	default:
		return "file"
	}
}
