package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

var imagePathTagPattern = regexp.MustCompile(`\[image:([^\]\s][^\]]*)\]`)

func hasInlineImage(messages []providers.Message) bool {
	for _, msg := range messages {
		for _, ref := range msg.Media {
			if strings.HasPrefix(ref, "data:image/") {
				return true
			}
		}
	}
	return false
}

func firstImagePathTag(messages []providers.Message) (string, bool) {
	for _, msg := range messages {
		match := imagePathTagPattern.FindStringSubmatch(msg.Content)
		if len(match) == 2 {
			return match[1], true
		}
	}
	return "", false
}

type followUpImageProvider struct {
	calls           int
	firstTurnInline bool
	followUpInline  bool
	loadedPath      string
}

func (p *followUpImageProvider) Chat(
	ctx context.Context,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	opts map[string]any,
) (*providers.LLMResponse, error) {
	p.calls++

	switch p.calls {
	case 1:
		p.firstTurnInline = hasInlineImage(messages)
		if !p.firstTurnInline {
			return nil, fmt.Errorf("first turn did not receive the inline user image")
		}
		return &providers.LLMResponse{Content: "ok"}, nil
	case 2:
		path, ok := firstImagePathTag(messages)
		if !ok {
			return nil, fmt.Errorf("follow-up turn did not receive the historical image path tag")
		}
		p.loadedPath = path
		return &providers.LLMResponse{
			ToolCalls: []providers.ToolCall{{
				ID:        "call_load_image_followup",
				Type:      "function",
				Name:      "load_image",
				Arguments: map[string]any{"path": path},
			}},
		}, nil
	default:
		p.followUpInline = hasInlineImage(messages)
		if !p.followUpInline {
			return nil, fmt.Errorf("load_image follow-up did not reach the model inline")
		}
		return &providers.LLMResponse{Content: "icon description"}, nil
	}
}

func (p *followUpImageProvider) GetDefaultModel() string { return "follow-up-image-model" }

// TestAgentLoop_FollowUpLoadsImageFromPreviousTurn is the regression test for
// an image sent in turn N that is still available in turn N+1. The first turn
// must deliver the image inline; after that turn the media ref must survive so
// the follow-up can resolve its path tag and reload it through load_image.
func TestAgentLoop_FollowUpLoadsImageFromPreviousTurn(t *testing.T) {
	workspace := t.TempDir()
	if err := os.MkdirAll(media.TempDir(), 0o700); err != nil {
		t.Fatalf("MkdirAll(media.TempDir()) error = %v", err)
	}
	mediaDir, err := os.MkdirTemp(media.TempDir(), "follow-up-image-*")
	if err != nil {
		t.Fatalf("MkdirTemp() error = %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(mediaDir) })

	// Keep the image in the shared media dir, like a real channel download, so
	// the test also proves load_image can read it under workspace restriction.
	pngPath := filepath.Join(mediaDir, "photo.png")
	pngBytes := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x08, 0x02,
		0x00, 0x00, 0x00, 0x90, 0x77, 0x53, 0xDE,
	}
	if writeErr := os.WriteFile(pngPath, pngBytes, 0o644); writeErr != nil {
		t.Fatalf("WriteFile() error = %v", writeErr)
	}

	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:           workspace,
				ModelName:           "text-model",
				MaxTokens:           4096,
				MaxToolIterations:   5,
				RestrictToWorkspace: true,
			},
		},
		Tools: config.ToolsConfig{
			LoadImage: config.ToolConfig{Enabled: true},
		},
	}

	store := media.NewFileMediaStore()
	ref, err := store.Store(
		pngPath,
		media.MediaMeta{
			Filename:      "photo.png",
			ContentType:   "image/png",
			CleanupPolicy: media.CleanupPolicyDeleteOnCleanup,
		},
		"telegram:chat1:m1",
	)
	if err != nil {
		t.Fatalf("Store() error = %v", err)
	}

	provider := &followUpImageProvider{}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	al.SetMediaStore(store)

	sessionKey := "agent:main:telegram:direct:user1"

	turnCtx, cancel := context.WithTimeout(context.Background(), responseTimeout)
	defer cancel()
	resp1, err := al.processMessage(turnCtx, testInboundMessage(bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:   "telegram",
			ChatID:    "chat1",
			ChatType:  "direct",
			SenderID:  "user1",
			MessageID: "m1",
		},
		Content:    "[image: photo 1]",
		Media:      []string{ref},
		MediaScope: "telegram:chat1:m1",
		SessionKey: sessionKey,
	}))
	if err != nil {
		t.Fatalf("first processMessage() error = %v", err)
	}
	if resp1 != "ok" {
		t.Fatalf("first response = %q, want %q", resp1, "ok")
	}

	// The turn is over; the inbound media must still be resolvable for the
	// follow-up.
	if _, resolveErr := store.Resolve(ref); resolveErr != nil {
		t.Fatalf("inbound media was released after turn N: %v", resolveErr)
	}

	followUpCtx, cancelFollowUp := context.WithTimeout(context.Background(), responseTimeout)
	defer cancelFollowUp()
	resp2, err := al.processMessage(followUpCtx, testInboundMessage(bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:   "telegram",
			ChatID:    "chat1",
			ChatType:  "direct",
			SenderID:  "user1",
			MessageID: "m2",
		},
		Content:    "what is that icon?",
		SessionKey: sessionKey,
	}))
	if err != nil {
		t.Fatalf("follow-up processMessage() error = %v", err)
	}
	if resp2 != "icon description" {
		t.Fatalf("follow-up response = %q, want %q", resp2, "icon description")
	}
	if provider.calls != 3 {
		t.Fatalf("provider calls = %d, want 3", provider.calls)
	}
	if !provider.firstTurnInline {
		t.Fatal("first turn did not receive the inline image")
	}
	if provider.loadedPath != pngPath {
		t.Fatalf("load_image path = %q, want %q", provider.loadedPath, pngPath)
	}
	if !provider.followUpInline {
		t.Fatal("load_image result did not reach the follow-up model inline")
	}
}
