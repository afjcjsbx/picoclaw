// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/sipeed/picoclaw/pkg/config"
	anthropicmessages "github.com/sipeed/picoclaw/pkg/providers/anthropic_messages"
	"github.com/sipeed/picoclaw/pkg/providers/azure"
	"github.com/sipeed/picoclaw/pkg/providers/bedrock"
	cliprovider "github.com/sipeed/picoclaw/pkg/providers/cli"
	"github.com/sipeed/picoclaw/pkg/providers/httpapi"
	oauthprovider "github.com/sipeed/picoclaw/pkg/providers/oauth"
	"github.com/sipeed/picoclaw/pkg/providers/openai_compat"
	openairesponses "github.com/sipeed/picoclaw/pkg/providers/openai_responses"
)

// This file is the characterization safety net for the provider profile
// refactor. It records, for every provider exposed by ModelProviderOptions:
//
//   - the protocol selected by the factory;
//   - the default API base;
//   - whether the provider is HTTP-based and allows an empty API key;
//   - the auth header actually sent;
//   - the JSON request body for chat, tool calls and streaming.
//
// The golden file is testdata/provider_profiles.golden.json. Regenerate it only
// when the behavior change is intentional:
//
//	UPDATE_PROVIDER_PROFILES=1 go test ./pkg/providers -run TestProviderProfileCharacterization
//
// The snapshots intentionally exclude the httptest server URL (its port is
// volatile) and response bodies; they capture what goes on the wire.

const providerProfilesGoldenPath = "testdata/provider_profiles.golden.json"

const providerProfilesUpdateEnv = "UPDATE_PROVIDER_PROFILES"

type providerWireCapture struct {
	Path        string            `json:"path"`
	AuthHeaders map[string]string `json:"auth_headers,omitempty"`
	Body        json.RawMessage   `json:"body"`
}

type providerWireCharacterization struct {
	Chat              providerWireCapture  `json:"chat"`
	ToolCall          providerWireCapture  `json:"tool_call"`
	Stream            *providerWireCapture `json:"stream,omitempty"`
	StreamUnsupported string               `json:"stream_unsupported,omitempty"`
}

type providerCharacterization struct {
	ID                 string                        `json:"id"`
	Transport          string                        `json:"transport"`
	DefaultAPIBase     string                        `json:"default_api_base,omitempty"`
	HTTPAPI            bool                          `json:"http_api"`
	EmptyAPIKeyAllowed bool                          `json:"empty_api_key_allowed"`
	Wire               *providerWireCharacterization `json:"wire,omitempty"`
	Unsupported        string                        `json:"unsupported,omitempty"`
}

// providerCharacterizationModels maps every catalog entry to the model used in
// its snapshot. The models deliberately include provider prefixes where the
// production path strips them, so the golden file locks that behavior too.
var providerCharacterizationModels = map[string]string{
	"openai":                   "gpt-test",
	"anthropic":                "claude-test",
	"anthropic-messages":       "claude-test",
	"gemini":                   "gemini-test",
	"deepseek":                 "deepseek/deepseek-test",
	"openrouter":               "openrouter/auto",
	"qwen-portal":              "qwen/qwen-test",
	"qwen-intl":                "qwen/qwen-test",
	"qwen-us":                  "qwen/qwen-test",
	"moonshot":                 "moonshot/kimi-test",
	"volcengine":               "doubao-test",
	"zhipu":                    "zhipu/glm-test",
	"groq":                     "groq/llama-test",
	"mistral":                  "mistral/mistral-test",
	"nvidia":                   "nvidia/z-ai/glm-test",
	"cerebras":                 "cerebras/gpt-oss-test",
	"azure":                    "azure-deployment",
	"bedrock":                  "anthropic.claude-test",
	"github-copilot":           "copilot-test",
	"antigravity":              "gemini-test",
	"claude-cli":               "claude-test",
	"codex-cli":                "codex-test",
	"ollama":                   "ollama/llama-test",
	"vllm":                     "vllm/model-test",
	"lmstudio":                 "lmstudio/openai/gpt-test",
	"gpt4free":                 "gpt4free/model-test",
	"elevenlabs":               "scribe_v1",
	"venice":                   "venice/model-test",
	"nearai":                   "nearai/model-test",
	"shengsuanyun":             "shengsuanyun/model-test",
	"siliconflow":              "siliconflow/model-test",
	"vivgrid":                  "vivgrid/auto",
	"minimax":                  "minimax/model-test",
	"longcat":                  "longcat/model-test",
	"modelscope":               "modelscope/model-test",
	"mimo":                     "mimo/model-test",
	"avian":                    "avian/model-test",
	"zai":                      "zai/glm-test",
	"alibaba-coding":           "alibaba-coding/qwen-test",
	"alibaba-coding-anthropic": "claude-test",
	"opencode-go":              "glm-5.3-flash",
	"novita":                   "novita/model-test",
	"byteplus":                 "byteplus/model-test",
	"litellm":                  "litellm/model-test",
}

func TestProviderProfileCharacterization(t *testing.T) {
	options := ModelProviderOptions()
	if len(options) == 0 {
		t.Fatal("ModelProviderOptions returned no profiles")
	}

	got := make(map[string]providerCharacterization, len(options))
	for _, option := range options {
		model, ok := providerCharacterizationModels[option.ID]
		if !ok {
			t.Fatalf("profile %q has no characterization model; add it to providerCharacterizationModels", option.ID)
		}
		t.Run(option.ID, func(t *testing.T) {
			got[option.ID] = characterizeProviderProfile(t, option, model)
		})
	}

	for id := range providerCharacterizationModels {
		if _, ok := got[id]; !ok {
			t.Fatalf("characterization model %q does not match any catalog profile", id)
		}
	}

	compareProviderProfilesGolden(t, got)
}

func characterizeProviderProfile(
	t *testing.T, option ModelProviderOption, model string,
) providerCharacterization {
	t.Helper()

	snapshot := providerCharacterization{
		ID:                 option.ID,
		DefaultAPIBase:     DefaultAPIBaseForProtocol(option.ID),
		HTTPAPI:            IsHTTPAPIProtocol(option.ID),
		EmptyAPIKeyAllowed: IsEmptyAPIKeyAllowedForProtocol(option.ID),
	}

	switch option.ID {
	case "elevenlabs":
		snapshot.Transport = "asr-only"
		snapshot.Unsupported = "ElevenLabs is exposed in the model catalog for speech-to-text, not chat"
		return snapshot
	case "bedrock":
		snapshot.Transport = "bedrock-converse"
		snapshot.Unsupported = "AWS Bedrock uses the Converse API and is unavailable without the bedrock build tag"
		return snapshot
	case "github-copilot":
		snapshot.Transport = "github-copilot-rpc"
		snapshot.Unsupported = "GitHub Copilot requires a locally running Copilot gRPC server"
		return snapshot
	}

	recorder := &wireRequestRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := recorder.capture(r)
		writeCharacterizationResponse(w, r, body)
	}))
	t.Cleanup(server.Close)

	cfg := &config.ModelConfig{
		ModelName: option.ID,
		Provider:  option.ID,
		Model:     model,
		APIKeys:   config.SimpleSecureStrings("test-key"),
		UserAgent: "picoclaw-characterization",
	}
	if option.ID == "azure" {
		cfg.APIBase = server.URL
	} else if snapshot.HTTPAPI {
		cfg.APIBase = server.URL
	}

	provider, effectiveModel, err := CreateProviderFromConfig(cfg)
	if err != nil {
		if option.ID == "claude-cli" || option.ID == "codex-cli" || option.ID == "antigravity" {
			snapshot.Transport = characterizeTransportName(option.ID)
			snapshot.Unsupported = fmt.Sprintf("factory error in this environment: %v", err)
			return snapshot
		}
		t.Fatalf("CreateProviderFromConfig(%q) failed: %v", option.ID, err)
	}
	snapshot.Transport = characterizeTransport(provider, option.ID)

	if !snapshot.HTTPAPI {
		snapshot.Unsupported = "provider does not expose an HTTP chat wire (CLI, OAuth, or cloud SDK)"
		return snapshot
	}

	messages := []Message{
		{Role: "system", Content: "You are terse."},
		{Role: "user", Content: "Say hello."},
	}
	tools := []ToolDefinition{{
		Type: "function",
		Function: ToolFunctionDefinition{
			Name:        "get_weather",
			Description: "Get the current weather for a city.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"city": map[string]any{"type": "string"},
				},
				"required": []any{"city"},
			},
		},
	}}
	options := map[string]any{"max_tokens": 64}

	snapshot.Wire = &providerWireCharacterization{
		Chat:     captureChatCall(t, recorder, provider, messages, nil, effectiveModel, options),
		ToolCall: captureChatCall(t, recorder, provider, messages, tools, effectiveModel, options),
	}
	if stream, ok := provider.(StreamingProvider); ok {
		before := recorder.len()
		if _, err := stream.ChatStream(
			context.Background(), messages, nil, effectiveModel, options,
			func(string) {},
		); err != nil {
			t.Fatalf("ChatStream(%q) failed: %v", option.ID, err)
		}
		stream := recorder.captureSince(t, before)
		snapshot.Wire.Stream = &stream
	} else {
		snapshot.Wire.StreamUnsupported = "provider does not implement StreamingProvider"
	}

	return snapshot
}

func captureChatCall(
	t *testing.T,
	recorder *wireRequestRecorder,
	provider LLMProvider,
	messages []Message,
	tools []ToolDefinition,
	model string,
	options map[string]any,
) providerWireCapture {
	t.Helper()

	before := recorder.len()
	if _, err := provider.Chat(context.Background(), messages, tools, model, options); err != nil {
		t.Fatalf("Chat(%q) failed: %v", provider, err)
	}
	return recorder.captureSince(t, before)
}

func characterizeTransport(provider LLMProvider, profileID string) string {
	switch provider.(type) {
	case *openai_compat.Provider:
		return "openai-chat-completions"
	case *anthropicmessages.Provider:
		return "anthropic-messages"
	case *httpapi.GeminiProvider:
		return "gemini-generate-content"
	case *openairesponses.Provider:
		return "openai-responses"
	case *azure.Provider:
		return "azure-responses"
	case *bedrock.Provider:
		return "bedrock-converse"
	case *cliprovider.ClaudeCliProvider:
		return "claude-cli"
	case *cliprovider.CodexCliProvider:
		return "codex-cli"
	case *oauthprovider.AntigravityProvider:
		return "antigravity-oauth"
	case *oauthprovider.CodexProvider:
		return "codex-responses-oauth"
	default:
		return fmt.Sprintf("unknown:%T:%s", provider, profileID)
	}
}

func characterizeTransportName(profileID string) string {
	switch profileID {
	case "claude-cli":
		return "claude-cli"
	case "codex-cli":
		return "codex-cli"
	case "antigravity":
		return "antigravity-oauth"
	default:
		return "unknown:" + profileID
	}
}

type recordedWireRequest struct {
	path        string
	authHeaders map[string]string
	body        json.RawMessage
}

type wireRequestRecorder struct {
	mu       sync.Mutex
	requests []recordedWireRequest
}

func (r *wireRequestRecorder) capture(req *http.Request) json.RawMessage {
	body, _ := io.ReadAll(req.Body)

	var normalized any
	if err := json.Unmarshal(body, &normalized); err == nil {
		body, _ = json.Marshal(normalized)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, recordedWireRequest{
		path:        requestPath(req),
		authHeaders: capturedAuthHeaders(req.Header),
		body:        append(json.RawMessage(nil), body...),
	})
	return body
}

func (r *wireRequestRecorder) len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests)
}

func (r *wireRequestRecorder) captureSince(t *testing.T, before int) providerWireCapture {
	t.Helper()

	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.requests) != before+1 {
		t.Fatalf("expected exactly one provider request, got %d", len(r.requests)-before)
	}
	req := r.requests[before]
	return providerWireCapture{
		Path:        req.path,
		AuthHeaders: req.authHeaders,
		Body:        req.body,
	}
}

func requestPath(req *http.Request) string {
	if req.URL.RawQuery == "" {
		return req.URL.Path
	}
	return req.URL.Path + "?" + req.URL.RawQuery
}

func capturedAuthHeaders(header http.Header) map[string]string {
	out := make(map[string]string)
	for _, name := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key", "Api-Key"} {
		if value := header.Get(name); value != "" {
			out[name] = value
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

const (
	geminiCharacterizationJSON = `{"candidates":[{"content":{"parts":[{"text":"ok"}],"role":"model"},` +
		`"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,` +
		`"candidatesTokenCount":1,"totalTokenCount":2}}`
	geminiCharacterizationSSE     = "data: " + geminiCharacterizationJSON + "\n\n"
	anthropicCharacterizationJSON = `{"id":"msg_test","type":"message","role":"assistant",` +
		`"model":"test","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn",` +
		`"usage":{"input_tokens":1,"output_tokens":1}}`
	responsesCharacterizationJSON = `{"id":"resp_test","object":"response","status":"completed",` +
		`"model":"test","output":[{"type":"message","id":"msg_test","role":"assistant",` +
		`"status":"completed","content":[{"type":"output_text","text":"ok"}]}],` +
		`"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	chatCharacterizationJSON = `{"id":"chatcmpl_test","object":"chat.completion","model":"test",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},` +
		`"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,` +
		`"total_tokens":2}}`
	chatCharacterizationSSE = `data: {"id":"chatcmpl_test","object":"chat.completion.chunk",` +
		`"choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},` +
		`"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,` +
		`"total_tokens":2}}` + "\n\ndata: [DONE]\n\n"
)

func writeCharacterizationResponse(w http.ResponseWriter, req *http.Request, body []byte) {
	path := req.URL.Path
	switch {
	case strings.Contains(path, ":streamGenerateContent"):
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(geminiCharacterizationSSE))
	case strings.Contains(path, ":generateContent"):
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(geminiCharacterizationJSON))
	case strings.HasSuffix(path, "/messages"):
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(anthropicCharacterizationJSON))
	case strings.Contains(path, "/responses"):
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(responsesCharacterizationJSON))
	default:
		if streamRequested(body) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(chatCharacterizationSSE))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(chatCharacterizationJSON))
	}
}

func streamRequested(body []byte) bool {
	var payload struct {
		Stream bool `json:"stream"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return false
	}
	return payload.Stream
}

func compareProviderProfilesGolden(t *testing.T, got map[string]providerCharacterization) {
	t.Helper()

	golden, err := marshalProviderProfiles(got)
	if err != nil {
		t.Fatalf("marshaling provider profiles: %v", err)
	}

	path := filepath.Join(providerProfilesGoldenPath)
	if os.Getenv(providerProfilesUpdateEnv) == "1" {
		if mkdirErr := os.MkdirAll(filepath.Dir(path), 0o755); mkdirErr != nil {
			t.Fatalf("creating golden directory: %v", mkdirErr)
		}
		if writeErr := os.WriteFile(path, golden, 0o644); writeErr != nil {
			t.Fatalf("writing golden file: %v", writeErr)
		}
		return
	}

	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden file (run with %s=1 to create it): %v", providerProfilesUpdateEnv, err)
	}
	if string(want) != string(golden) {
		t.Fatalf(
			"provider profile characterization changed.\n\n"+
				"If this is intentional, regenerate with:\n"+
				"  %s=1 go test ./pkg/providers -run TestProviderProfileCharacterization\n\n"+
				"--- want ---\n%s\n--- got ---\n%s",
			providerProfilesUpdateEnv, want, golden,
		)
	}
}

func marshalProviderProfiles(profiles map[string]providerCharacterization) ([]byte, error) {
	ids := make([]string, 0, len(profiles))
	for id := range profiles {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	ordered := make(map[string]providerCharacterization, len(profiles))
	for _, id := range ids {
		ordered[id] = profiles[id]
	}

	data, err := json.MarshalIndent(ordered, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
