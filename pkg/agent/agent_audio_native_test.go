package agent

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/audio/asr"
	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

type countingTranscriber struct {
	calls atomic.Int32
	text  string
}

func (c *countingTranscriber) Name() string { return "counting" }

func (c *countingTranscriber) Transcribe(context.Context, string) (*asr.TranscriptionResponse, error) {
	c.calls.Add(1)
	return &asr.TranscriptionResponse{Text: c.text}, nil
}

type nativeAudioCaptureProvider struct {
	messages []providers.Message
}

func (p *nativeAudioCaptureProvider) Chat(
	_ context.Context,
	messages []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.messages = append([]providers.Message(nil), messages...)
	return &providers.LLMResponse{Content: "heard it"}, nil
}

func (p *nativeAudioCaptureProvider) GetDefaultModel() string { return "capture-model" }

// storeTestAudio stores a small fake clip and returns its media ref.
func storeTestAudio(t *testing.T, store *media.FileMediaStore, name, contentType string) string {
	t.Helper()
	audioPath := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(audioPath, []byte("fake audio"), 0o600); err != nil {
		t.Fatalf("write audio fixture: %v", err)
	}
	ref, err := store.Store(audioPath, media.MediaMeta{
		Filename:      name,
		ContentType:   contentType,
		CleanupPolicy: media.CleanupPolicyForgetOnly,
	}, "scope-audio")
	if err != nil {
		t.Fatalf("store audio fixture: %v", err)
	}
	return ref
}

func audioNativeTestConfig(
	t *testing.T,
	modelEntry *config.ModelConfig,
) (*config.Config, *media.FileMediaStore, string) {
	t.Helper()
	workspace := t.TempDir()
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         workspace,
				ModelName:         modelEntry.ModelName,
				MaxTokens:         4096,
				MaxToolIterations: 5,
			},
		},
		ModelList: []*config.ModelConfig{modelEntry},
	}
	store := media.NewFileMediaStore()
	ref := storeTestAudio(t, store, "voice.wav", "audio/wav")
	return cfg, store, ref
}

func TestPrepareInboundMessageForAgent_PassesAudioThroughForAudioCapableModel(t *testing.T) {
	cfg, store, ref := audioNativeTestConfig(t, &config.ModelConfig{
		ModelName: "audio-model",
		Model:     "openai/gpt-4o-audio-preview",
	})
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &simpleMockProvider{response: "ok"})
	al.SetMediaStore(store)
	transcriber := &countingTranscriber{text: "transcribed"}
	al.SetTranscriber(transcriber)
	cm := &placeholderRecordingManager{}
	al.channelManager = cm

	msg := testInboundMessage(bus.InboundMessage{
		Channel:  "telegram",
		ChatID:   "chat-1",
		SenderID: "user-1",
		Content:  "[voice]",
		Media:    []string{ref},
	})
	got := al.prepareInboundMessageForAgent(context.Background(), msg)

	if transcriber.calls.Load() != 0 {
		t.Fatalf("transcoder calls = %d, want 0 for an audio-capable model", transcriber.calls.Load())
	}
	if len(got.Media) != 1 || got.Media[0] != ref {
		t.Fatalf("media = %v, want the original audio ref preserved", got.Media)
	}
	if got.Content != "[voice]" {
		t.Fatalf("content = %q, want the audio annotation left for the model", got.Content)
	}
	if got.Context.Raw[metadataKeyInputAudio] != "true" {
		t.Fatalf("metadata %s = %q, want true", metadataKeyInputAudio, got.Context.Raw[metadataKeyInputAudio])
	}
	if len(cm.placeholders) != 1 {
		t.Fatalf("placeholder calls = %v, want 1", cm.placeholders)
	}
}

func TestPrepareInboundMessageForAgent_ExplicitAudioModalitySkipsTranscription(t *testing.T) {
	cfg, store, ref := audioNativeTestConfig(t, &config.ModelConfig{
		ModelName:       "custom-voice",
		Model:           "openai/custom-voice",
		InputModalities: []string{"text", "audio"},
	})
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &simpleMockProvider{response: "ok"})
	al.SetMediaStore(store)
	transcriber := &countingTranscriber{text: "transcribed"}
	al.SetTranscriber(transcriber)

	msg := testInboundMessage(bus.InboundMessage{
		Channel:  "pico",
		ChatID:   "chat-1",
		SenderID: "user-1",
		Content:  "[audio: voice.wav]",
		Media:    []string{ref},
	})
	got := al.prepareInboundMessageForAgent(context.Background(), msg)

	if transcriber.calls.Load() != 0 {
		t.Fatalf("transcriber calls = %d, want 0", transcriber.calls.Load())
	}
	if len(got.Media) != 1 || got.Media[0] != ref {
		t.Fatalf("media = %v, want audio ref preserved", got.Media)
	}
}

func TestPrepareInboundMessageForAgent_TranscribesForTextOnlyModel(t *testing.T) {
	cfg, store, ref := audioNativeTestConfig(t, &config.ModelConfig{
		ModelName: "text-model",
		Model:     "openai/gpt-5.4",
	})
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &simpleMockProvider{response: "ok"})
	al.SetMediaStore(store)
	transcriber := &countingTranscriber{text: "hello there"}
	al.SetTranscriber(transcriber)

	msg := testInboundMessage(bus.InboundMessage{
		Channel:  "telegram",
		ChatID:   "chat-1",
		SenderID: "user-1",
		Content:  "[voice]",
		Media:    []string{ref},
	})
	got := al.prepareInboundMessageForAgent(context.Background(), msg)

	if transcriber.calls.Load() != 1 {
		t.Fatalf("transcriber calls = %d, want 1", transcriber.calls.Load())
	}
	if strings.TrimSpace(got.Content) != "[voice: hello there]" {
		t.Fatalf("content = %q, want transcribed annotation", got.Content)
	}
	if len(got.Media) != 0 {
		t.Fatalf("media = %v, want audio ref consumed by transcription", got.Media)
	}
}

func TestProcessMessage_SendsInlineAudioToAudioCapableModel(t *testing.T) {
	cfg, store, ref := audioNativeTestConfig(t, &config.ModelConfig{
		ModelName: "audio-model",
		Model:     "openai/gpt-4o-audio-preview",
	})
	provider := &nativeAudioCaptureProvider{}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	al.SetMediaStore(store)
	transcriber := &countingTranscriber{text: "transcribed"}
	al.SetTranscriber(transcriber)

	ctx, cancel := context.WithTimeout(context.Background(), responseTimeout)
	defer cancel()
	resp, err := al.processMessage(ctx, testInboundMessage(bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:   "telegram",
			ChatID:    "chat-1",
			ChatType:  "direct",
			SenderID:  "user-1",
			MessageID: "m1",
		},
		Content:    "[voice]",
		Media:      []string{ref},
		SessionKey: "agent:main:telegram:direct:user-1",
	}))
	if err != nil {
		t.Fatalf("processMessage() error = %v", err)
	}
	if resp != "heard it" {
		t.Fatalf("response = %q, want heard it", resp)
	}
	if transcriber.calls.Load() != 0 {
		t.Fatalf("transcriber calls = %d, want 0", transcriber.calls.Load())
	}

	var audioURL string
	for _, message := range provider.messages {
		if message.Role != "user" {
			continue
		}
		for _, item := range message.Media {
			if strings.HasPrefix(item, "data:audio/wav;base64,") {
				audioURL = item
			}
		}
	}
	wantData := "data:audio/wav;base64," + base64.StdEncoding.EncodeToString([]byte("fake audio"))
	if audioURL != wantData {
		t.Fatalf("inline audio = %q, want %q", audioURL, wantData)
	}
	localPath, _, _ := store.ResolveWithMeta(ref)
	foundPathTag := false
	for _, message := range provider.messages {
		if message.Role == "user" && strings.Contains(message.Content, "[audio:"+localPath+"]") {
			foundPathTag = true
		}
	}
	if !foundPathTag {
		t.Fatalf("provider messages did not include the audio path tag for %s: %#v", localPath, provider.messages)
	}
}

func TestCanonicalAudioMIME(t *testing.T) {
	cases := []struct {
		name     string
		path     string
		mime     string
		filename string
		want     string
		wantOK   bool
	}{
		{"audio type kept", "/tmp/a.ogg", "audio/ogg", "a.ogg", "audio/ogg", true},
		{"ogg application alias", "/tmp/a.ogg", "application/ogg", "a.ogg", "audio/ogg", true},
		{"codec parameters are dropped", "/tmp/a.webm", "audio/webm;codecs=opus", "a.webm", "audio/webm", true},
		{"mp3 alias", "/tmp/a.mp3", "audio/mp3", "a.mp3", "audio/mpeg", true},
		{"missing type uses extension", "/tmp/a.mp3", "", "a.mp3", "audio/mpeg", true},
		{"generic type uses extension", "/tmp/a.webm", "application/octet-stream", "a.webm", "audio/webm", true},
		{"video webm is not audio", "/tmp/screen.webm", "video/webm", "screen.webm", "", false},
		{"video ogg is not audio", "/tmp/clip.ogg", "video/ogg", "clip.ogg", "", false},
		{"non audio extension", "/tmp/a.txt", "", "a.txt", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := canonicalAudioMIME(tc.path, tc.mime, media.MediaMeta{Filename: tc.filename})
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("canonicalAudioMIME() = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestInjectPathTagsKeepsVoiceTranscript(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{
			"pending placeholder is replaced",
			"[voice]",
			"[audio:/p2.ogg]",
		},
		{
			"transcript of another clip survives",
			"[voice: hi there] [voice]",
			"[voice: hi there] [audio:/p2.ogg]",
		},
		{
			"transcript only appends the tag",
			"[voice: hi there]",
			"[voice: hi there] [audio:/p2.ogg]",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := injectPathTags(tc.content, []string{"[audio:/p2.ogg]"}); got != tc.want {
				t.Fatalf("injectPathTags(%q) = %q, want %q", tc.content, got, tc.want)
			}
		})
	}
}

func TestPrepareInboundMessageForAgent_TranscribesClipsTheModelCannotTake(t *testing.T) {
	cases := []struct {
		name      string
		model     string
		wantCalls int32
	}{
		{"openai rejects ogg", "openai/gpt-4o-audio-preview", 1},
		{"gemini takes ogg", "gemini/gemini-2.5-flash", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, store, _ := audioNativeTestConfig(t, &config.ModelConfig{ModelName: "audio-model", Model: tc.model})
			oggRef := storeTestAudio(t, store, "voice.ogg", "audio/ogg")
			al := NewAgentLoop(cfg, bus.NewMessageBus(), &simpleMockProvider{response: "ok"})
			al.SetMediaStore(store)
			transcriber := &countingTranscriber{text: "hello there"}
			al.SetTranscriber(transcriber)

			got := al.prepareInboundMessageForAgent(context.Background(), testInboundMessage(bus.InboundMessage{
				Channel:  "telegram",
				ChatID:   "chat-1",
				SenderID: "user-1",
				Content:  "[voice]",
				Media:    []string{oggRef},
			}))

			if transcriber.calls.Load() != tc.wantCalls {
				t.Fatalf("transcriber calls = %d, want %d", transcriber.calls.Load(), tc.wantCalls)
			}
			if tc.wantCalls == 1 && (got.Content != "[voice: hello there]" || len(got.Media) != 0) {
				t.Fatalf("content = %q media = %v, want the transcript and no media", got.Content, got.Media)
			}
			if tc.wantCalls == 0 && (got.Content != "[voice]" || len(got.Media) != 1) {
				t.Fatalf("content = %q media = %v, want the clip passed through", got.Content, got.Media)
			}
		})
	}
}

func TestPrepareInboundMessageForAgent_MixedClipsKeepAnnotationAlignment(t *testing.T) {
	cfg, store, wavRef := audioNativeTestConfig(t, &config.ModelConfig{
		ModelName: "audio-model",
		Model:     "openai/gpt-4o-audio-preview",
	})
	oggRef := storeTestAudio(t, store, "voice.ogg", "audio/ogg")
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &simpleMockProvider{response: "ok"})
	al.SetMediaStore(store)
	transcriber := &countingTranscriber{text: "hello there"}
	al.SetTranscriber(transcriber)

	got := al.prepareInboundMessageForAgent(context.Background(), testInboundMessage(bus.InboundMessage{
		Channel:  "telegram",
		ChatID:   "chat-1",
		SenderID: "user-1",
		Content:  "[voice] [voice]",
		Media:    []string{wavRef, oggRef},
	}))

	if got.Content != "[voice] [voice: hello there]" {
		t.Fatalf("content = %q, want only the ogg clip transcribed in its own slot", got.Content)
	}
	if len(got.Media) != 1 || got.Media[0] != wavRef {
		t.Fatalf("media = %v, want only the wav clip kept for the model", got.Media)
	}
}

func TestPrepareInboundMessageForAgent_TranscribesClipAboveMaxMediaSize(t *testing.T) {
	cfg, store, ref := audioNativeTestConfig(t, &config.ModelConfig{
		ModelName: "audio-model",
		Model:     "openai/gpt-4o-audio-preview",
	})
	// "fake audio" is 10 bytes: too big to be inlined, so the model would never
	// hear it unless the transcriber picks the clip up.
	cfg.Agents.Defaults.MaxMediaSize = 4
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &simpleMockProvider{response: "ok"})
	al.SetMediaStore(store)
	transcriber := &countingTranscriber{text: "hello there"}
	al.SetTranscriber(transcriber)

	got := al.prepareInboundMessageForAgent(context.Background(), testInboundMessage(bus.InboundMessage{
		Channel:  "telegram",
		ChatID:   "chat-1",
		SenderID: "user-1",
		Content:  "[voice]",
		Media:    []string{ref},
	}))

	if transcriber.calls.Load() != 1 || got.Content != "[voice: hello there]" || len(got.Media) != 0 {
		t.Fatalf("calls = %d content = %q media = %v, want the oversized clip transcribed",
			transcriber.calls.Load(), got.Content, got.Media)
	}
}

func TestHideUnsupportedAudio(t *testing.T) {
	p := &Pipeline{Cfg: &config.Config{}}
	ts := &turnState{agent: &AgentInstance{Workspace: t.TempDir()}}
	wav := "data:audio/wav;base64,AAAA"
	messages := []providers.Message{
		{Role: "user", Content: "[audio:/tmp/voice.wav]", Media: []string{wav}},
	}

	cases := []struct {
		name      string
		candidate providers.FallbackCandidate
		keep      bool
	}{
		{
			"audio model keeps the clip",
			providers.FallbackCandidate{Provider: "openai", Model: "gpt-4o-audio-preview"},
			true,
		},
		{"text model loses the clip", providers.FallbackCandidate{Provider: "openai", Model: "gpt-5.4"}, false},
		{
			"anthropic loses the clip",
			providers.FallbackCandidate{Provider: "anthropic", Model: "claude-sonnet-4.6"},
			false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := p.hideUnsupportedAudio(ts, []providers.FallbackCandidate{tc.candidate}, tc.candidate.Model, messages)
			if tc.keep {
				if len(got[0].Media) != 1 || got[0].Content != messages[0].Content {
					t.Fatalf("got %+v, want the clip kept", got[0])
				}
				return
			}
			if len(got[0].Media) != 0 || !strings.Contains(got[0].Content, audioUnavailableNote) {
				t.Fatalf("got %+v, want the clip replaced by a note", got[0])
			}
		})
	}
	if len(messages[0].Media) != 1 || messages[0].Content != "[audio:/tmp/voice.wav]" {
		t.Fatalf("original message mutated: %+v", messages[0])
	}

	if hasImageMedia(messages) {
		t.Fatal("an audio-only turn must not count as image media")
	}
	if !hasImageMedia([]providers.Message{{Media: []string{wav, "data:image/png;base64,AAAA"}}}) {
		t.Fatal("inline image must count as image media")
	}
}

func TestHideUnsupportedAudioRejectsContainerTheModelCannotTake(t *testing.T) {
	p := &Pipeline{Cfg: &config.Config{}}
	ts := &turnState{agent: &AgentInstance{Workspace: t.TempDir()}}
	messages := []providers.Message{{Role: "user", Content: "hi", Media: []string{"data:audio/webm;base64,AAAA"}}}

	// Gemini takes audio, but not webm: the clip must not reach it.
	candidate := providers.FallbackCandidate{Provider: "gemini", Model: "gemini-2.5-flash"}
	got := p.hideUnsupportedAudio(ts, []providers.FallbackCandidate{candidate}, candidate.Model, messages)
	if len(got[0].Media) != 0 {
		t.Fatalf("media = %v, want the webm clip hidden", got[0].Media)
	}
}

var tinyPNG = []byte{
	0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
	0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x08, 0x02,
	0x00, 0x00, 0x00, 0x90, 0x77, 0x53, 0xDE,
}

// audioImageTestLoop builds a loop whose base model takes audio and whose
// image model is imageModel, with a wav clip and a png in the media store.
func audioImageTestLoop(
	t *testing.T,
	imageModel string,
) (al *AgentLoop, wavRef, pngRef string) {
	t.Helper()
	cfg, store, wavRef := audioNativeTestConfig(t, &config.ModelConfig{
		ModelName: "audio-model",
		Model:     "openai/gpt-4o-audio-preview",
	})
	cfg.Agents.Defaults.ImageModel = "vision-model"
	cfg.ModelList = append(cfg.ModelList, &config.ModelConfig{ModelName: "vision-model", Model: imageModel})

	pngPath := filepath.Join(t.TempDir(), "photo.png")
	if err := os.WriteFile(pngPath, tinyPNG, 0o600); err != nil {
		t.Fatalf("write png fixture: %v", err)
	}
	pngRef, err := store.Store(pngPath, media.MediaMeta{
		Filename:      "photo.png",
		ContentType:   "image/png",
		CleanupPolicy: media.CleanupPolicyForgetOnly,
	}, "scope-audio")
	if err != nil {
		t.Fatalf("store png fixture: %v", err)
	}
	al = NewAgentLoop(cfg, bus.NewMessageBus(), &nativeAudioCaptureProvider{})
	al.SetMediaStore(store)
	return al, wavRef, pngRef
}

func TestPrepareInboundMessageForAgent_ImageModelDecidesNativeAudio(t *testing.T) {
	cases := []struct {
		name       string
		imageModel string
		wantCalls  int32
	}{
		{"image model without audio gets a transcript", "openai/vision-model", 1},
		{"audio-capable image model gets the clip", "gemini/gemini-2.5-flash", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			al, wavRef, pngRef := audioImageTestLoop(t, tc.imageModel)
			transcriber := &countingTranscriber{text: "hello there"}
			al.SetTranscriber(transcriber)

			got := al.prepareInboundMessageForAgent(context.Background(), testInboundMessage(bus.InboundMessage{
				Channel:  "telegram",
				ChatID:   "chat-1",
				SenderID: "user-1",
				Content:  "[voice]",
				Media:    []string{wavRef, pngRef},
			}))

			if transcriber.calls.Load() != tc.wantCalls {
				t.Fatalf("transcriber calls = %d, want %d", transcriber.calls.Load(), tc.wantCalls)
			}
			wantMedia := 2
			if tc.wantCalls == 1 {
				wantMedia = 1
			}
			if len(got.Media) != wantMedia {
				t.Fatalf("media = %v, want %d refs", got.Media, wantMedia)
			}
		})
	}
}

func TestProcessMessage_ImageTurnWithAudioReachesImageModelWithoutTheClip(t *testing.T) {
	al, wavRef, pngRef := audioImageTestLoop(t, "openai/vision-model")
	// No transcriber: the clip stays attached and must be hidden from the
	// image model instead of keeping the turn on the base model.
	agent := al.registry.GetDefaultAgent()
	vision := &nativeAudioCaptureProvider{}
	agent.CandidateProviders[candidateProviderKey(agent.ImageCandidates[0])] = vision

	ctx, cancel := context.WithTimeout(context.Background(), responseTimeout)
	defer cancel()
	resp, err := al.processMessage(ctx, testInboundMessage(bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:   "telegram",
			ChatID:    "chat-1",
			ChatType:  "direct",
			SenderID:  "user-1",
			MessageID: "m1",
		},
		Content:    "[voice] what is in this photo?",
		Media:      []string{wavRef, pngRef},
		SessionKey: "agent:main:telegram:direct:user-1",
	}))
	if err != nil {
		t.Fatalf("processMessage() error = %v", err)
	}
	if resp != "heard it" {
		t.Fatalf("response = %q, want the image model's answer", resp)
	}

	var images, audio int
	var note bool
	for _, m := range vision.messages {
		for _, item := range m.Media {
			if strings.HasPrefix(item, "data:image/") {
				images++
			}
			if isInlineAudio(item) {
				audio++
			}
		}
		note = note || strings.Contains(m.Content, audioUnavailableNote)
	}
	if images != 1 || audio != 0 || !note {
		t.Fatalf("image model saw images=%d audio=%d note=%v, want 1 image, no audio and a note", images, audio, note)
	}
}

func TestTranscribeUninlinableAudio_SteeringFollowsTheActiveModel(t *testing.T) {
	cfg, store, ref := audioNativeTestConfig(t, &config.ModelConfig{
		ModelName: "audio-model",
		Model:     "openai/gpt-4o-audio-preview",
	})
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &simpleMockProvider{response: "ok"})
	al.SetMediaStore(store)
	transcriber := &countingTranscriber{text: "hello there"}
	al.SetTranscriber(transcriber)

	// The message arrived while an audio model was active, so its clip was left
	// attached. The model that picks it up decides whether it can be inlined.
	pending := providers.Message{Role: "user", Content: "[voice]", Media: []string{ref}}

	audioOpts := mediaResolveOptionsFor(cfg)
	audioOpts.withAudioModels(cfg, &config.ModelConfig{Model: "openai/gpt-4o-audio-preview"})
	if got := al.transcribeUninlinableAudio(context.Background(), pending, audioOpts); transcriber.calls.Load() != 0 ||
		got.Content != "[voice]" || len(got.Media) != 1 {
		t.Fatalf("audio model: calls = %d, got %+v, want the clip left for inlining", transcriber.calls.Load(), got)
	}

	textOpts := mediaResolveOptionsFor(cfg)
	textOpts.withAudioModels(cfg, &config.ModelConfig{Model: "openai/gpt-5.4"})
	got := al.transcribeUninlinableAudio(context.Background(), pending, textOpts)
	if transcriber.calls.Load() != 1 || got.Content != "[voice: hello there]" || len(got.Media) != 0 {
		t.Fatalf("text model: calls = %d, got %+v, want the clip transcribed", transcriber.calls.Load(), got)
	}
	if len(pending.Media) != 1 || pending.Content != "[voice]" {
		t.Fatalf("original steering message mutated: %+v", pending)
	}
}

func TestPrepareInboundMessageForAgent_ConfiguredTranscriberBeatsNameDetection(t *testing.T) {
	cases := []struct {
		name       string
		modalities []string
		wantCalls  int32
	}{
		{"detected by name only", nil, 1},
		{"declared in input_modalities", []string{"text", "audio"}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, store, ref := audioNativeTestConfig(t, &config.ModelConfig{
				ModelName:       "audio-model",
				Model:           "openai/gpt-4o-audio-preview",
				InputModalities: tc.modalities,
			})
			cfg.Voice.ModelName = "whisper"
			al := NewAgentLoop(cfg, bus.NewMessageBus(), &simpleMockProvider{response: "ok"})
			al.SetMediaStore(store)
			transcriber := &countingTranscriber{text: "hello there"}
			al.SetTranscriber(transcriber)

			al.prepareInboundMessageForAgent(context.Background(), testInboundMessage(bus.InboundMessage{
				Channel:  "telegram",
				ChatID:   "chat-1",
				SenderID: "user-1",
				Content:  "[voice]",
				Media:    []string{ref},
			}))

			if transcriber.calls.Load() != tc.wantCalls {
				t.Fatalf("transcriber calls = %d, want %d", transcriber.calls.Load(), tc.wantCalls)
			}
		})
	}
}
