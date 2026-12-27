package agent

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/media"
)

type voiceTestTTSProvider struct{}

func (voiceTestTTSProvider) Name() string { return "test-tts" }

func (voiceTestTTSProvider) Synthesize(_ context.Context, text string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(text)), nil
}

func TestVoiceModeSendsAudioForFinalChatResponse(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mode      string
		withAudio bool
		wantAudio bool
	}{
		{name: "tts text", mode: "tts", wantAudio: true},
		{name: "on text", mode: "on"},
		{name: "on audio", mode: "on", withAudio: true, wantAudio: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{Agents: config.AgentsConfig{Defaults: config.AgentDefaults{
				Workspace: t.TempDir(), ModelName: "test-model", MaxTokens: 4096, MaxToolIterations: 10,
			}}}
			msgBus := bus.NewMessageBus()
			al := NewAgentLoop(cfg, msgBus, &simpleMockProvider{response: "spoken reply"})
			store := media.NewFileMediaStore()
			al.SetMediaStore(store)
			al.mu.Lock()
			al.ttsProvider = voiceTestTTSProvider{}
			al.mu.Unlock()

			msg := testInboundMessage(bus.InboundMessage{
				Channel: "telegram", ChatID: "chat-1", SenderID: "user-1", Content: "hello",
			})
			if tc.withAudio {
				path := filepath.Join(t.TempDir(), "voice.ogg")
				if err := os.WriteFile(path, []byte("audio"), 0o600); err != nil {
					t.Fatal(err)
				}
				ref, err := store.Store(path, media.MediaMeta{
					Filename: "voice.ogg", ContentType: "audio/ogg",
				}, "incoming")
				if err != nil {
					t.Fatal(err)
				}
				msg.Media = []string{ref}
			}
			route, _, err := al.resolveMessageRoute(msg)
			if err != nil {
				t.Fatal(err)
			}
			sessionKey := resolveScopeKey(al.allocateRouteSession(route, msg).SessionKey, msg.SessionKey)
			if err := al.setVoiceMode(sessionKey, tc.mode); err != nil {
				t.Fatal(err)
			}

			al.runTurnWithSteering(context.Background(), msg)

			select {
			case got := <-msgBus.OutboundChan():
				if got.Content != "spoken reply" {
					t.Fatalf("outbound content = %q", got.Content)
				}
			default:
				t.Fatal("missing final text response")
			}
			select {
			case got := <-msgBus.OutboundMediaChan():
				if !tc.wantAudio {
					t.Fatalf("unexpected voice response: %+v", got)
				}
				if len(got.Parts) != 1 {
					t.Fatalf("voice response parts = %d", len(got.Parts))
				}
				path, _, err := store.ResolveWithMeta(got.Parts[0].Ref)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Remove(path) })
			default:
				if tc.wantAudio {
					t.Fatal("missing voice response")
				}
			}
		})
	}
}

type voiceTypingChannel struct {
	fakeChannel
	mu     sync.Mutex
	starts int
	stops  int
}

func (c *voiceTypingChannel) StartTyping(_ context.Context, _ string) (func(), error) {
	c.mu.Lock()
	c.starts++
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		c.stops++
		c.mu.Unlock()
	}, nil
}

func (c *voiceTypingChannel) counts() (starts, stops int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.starts, c.stops
}

type voiceTypingChannelManager struct {
	recordingChannelManager
	channel       channels.Channel
	typingChannel *voiceTypingChannel
	media         []bus.OutboundMediaMessage
	stopsAtSend   int
}

func (m *voiceTypingChannelManager) GetChannel(_ string) (channels.Channel, bool) {
	if m.channel != nil {
		return m.channel, true
	}
	return nil, false
}

func (m *voiceTypingChannelManager) SendMedia(_ context.Context, msg bus.OutboundMediaMessage) error {
	if m.typingChannel != nil {
		_, m.stopsAtSend = m.typingChannel.counts()
	}
	m.media = append(m.media, msg)
	return nil
}

type voiceTypingProbeProvider struct {
	channel               *voiceTypingChannel
	startsDuringSynthesis int
	stopsDuringSynthesis  int
	synthesizeErr         error
}

func (p *voiceTypingProbeProvider) Name() string { return "probe-tts" }

func (p *voiceTypingProbeProvider) Synthesize(_ context.Context, text string) (io.ReadCloser, error) {
	p.startsDuringSynthesis, p.stopsDuringSynthesis = p.channel.counts()
	if p.synthesizeErr != nil {
		return nil, p.synthesizeErr
	}
	return io.NopCloser(strings.NewReader(text)), nil
}

func newVoiceTypingTestLoop(
	t *testing.T,
	manager *voiceTypingChannelManager,
	provider *voiceTypingProbeProvider,
) *AgentLoop {
	t.Helper()

	cfg := &config.Config{Agents: config.AgentsConfig{Defaults: config.AgentDefaults{
		Workspace: t.TempDir(), ModelName: "test-model", MaxTokens: 4096, MaxToolIterations: 10,
	}}}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &simpleMockProvider{response: "spoken reply"})
	al.SetMediaStore(media.NewFileMediaStore())
	al.mu.Lock()
	al.ttsProvider = provider
	al.mu.Unlock()
	al.channelManager = manager
	if err := al.setVoiceMode("session", "tts"); err != nil {
		t.Fatalf("setVoiceMode: %v", err)
	}
	return al
}

func TestVoiceResponseKeepsTypingIndicatorUntilAudioSent(t *testing.T) {
	ch := &voiceTypingChannel{}
	mgr := &voiceTypingChannelManager{channel: ch, typingChannel: ch}
	provider := &voiceTypingProbeProvider{channel: ch}
	al := newVoiceTypingTestLoop(t, mgr, provider)

	al.sendVoiceResponseIfEnabled(context.Background(), al.GetRegistry().GetDefaultAgent(), processOptions{
		Dispatch: DispatchRequest{
			SessionKey:     "session",
			InboundContext: &bus.InboundContext{Channel: "telegram", ChatID: "chat-1"},
		},
	}, "spoken reply")

	if provider.startsDuringSynthesis != 1 || provider.stopsDuringSynthesis != 0 {
		t.Fatalf("typing during synthesis = starts %d, stops %d; want starts 1, stops 0",
			provider.startsDuringSynthesis, provider.stopsDuringSynthesis)
	}
	if len(mgr.media) != 1 {
		t.Fatalf("media sent = %d, want 1", len(mgr.media))
	}
	if mgr.stopsAtSend != 0 {
		t.Fatalf("typing stopped (%d) before the voice note was sent", mgr.stopsAtSend)
	}
	starts, stops := ch.counts()
	if starts != 1 || stops != 1 {
		t.Fatalf("typing starts/stops = %d/%d, want 1/1", starts, stops)
	}
}

func TestVoiceResponseStopsTypingIndicatorWhenSynthesisFails(t *testing.T) {
	ch := &voiceTypingChannel{}
	mgr := &voiceTypingChannelManager{channel: ch, typingChannel: ch}
	provider := &voiceTypingProbeProvider{channel: ch, synthesizeErr: errors.New("tts failed")}
	al := newVoiceTypingTestLoop(t, mgr, provider)

	al.sendVoiceResponseIfEnabled(context.Background(), al.GetRegistry().GetDefaultAgent(), processOptions{
		Dispatch: DispatchRequest{
			SessionKey:     "session",
			InboundContext: &bus.InboundContext{Channel: "telegram", ChatID: "chat-1"},
		},
	}, "spoken reply")

	if len(mgr.media) != 0 {
		t.Fatalf("media sent = %d, want 0", len(mgr.media))
	}
	starts, stops := ch.counts()
	if starts != 1 || stops != 1 {
		t.Fatalf("typing starts/stops = %d/%d, want 1/1", starts, stops)
	}
}

func TestVoiceModeConcurrentWithProviderReload(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &mockProvider{})

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 1000 {
			_ = al.setVoiceMode("session", "tts")
		}
	}()
	for range 5 {
		if err := al.ReloadProviderAndConfig(context.Background(), &mockProvider{}, cfg); err != nil {
			t.Fatal(err)
		}
	}
	<-done
}
