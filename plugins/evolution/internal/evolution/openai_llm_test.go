package evolution_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/plugins/evolution/internal/evolution"
)

func TestOpenAICompatibleLLM_Chat(t *testing.T) {
	var received openAIChatRequestForTest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("authorization = %q", got)
		}
		if got := r.Header.Get("X-Opencode-Session"); got != "custom-session" {
			t.Errorf("x-opencode-session = %q, want custom-session", got)
		}
		if got := r.Header.Get("User-Agent"); got != "picoclaw-evolution/0.1" {
			t.Errorf("user-agent = %q", got)
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("decode request: %v", err)
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":" hello "}}]}`))
	}))
	defer server.Close()

	client, err := evolution.NewOpenAICompatibleLLM(evolution.LLMConfig{
		BaseURL: server.URL + "/v1",
		APIKey:  "secret",
		Model:   "model-x",
		Headers: map[string]string{"x-opencode-session": "custom-session"},
	})
	if err != nil {
		t.Fatalf("NewOpenAICompatibleLLM: %v", err)
	}
	got, err := client.Chat(
		context.Background(),
		[]evolution.Message{{Role: "user", Content: "hi"}},
		"",
		0,
	)
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if got != "hello" {
		t.Fatalf("content = %q, want hello", got)
	}
	if received.Model != "model-x" || len(received.Messages) != 1 ||
		received.Messages[0].Content != "hi" {
		t.Fatalf("request = %+v", received)
	}
	if received.Temperature != 0 {
		t.Fatalf("temperature = %v, want 0", received.Temperature)
	}
}

func TestNewOpenAICompatibleLLM_RejectsInvalidHeaders(t *testing.T) {
	if _, err := evolution.NewOpenAICompatibleLLM(evolution.LLMConfig{
		BaseURL: "https://example.com/v1",
		Model:   "model-x",
		Headers: map[string]string{"bad header": "value"},
	}); err == nil {
		t.Fatal("expected invalid header name error")
	}
	if _, err := evolution.NewOpenAICompatibleLLM(evolution.LLMConfig{
		BaseURL:   "https://example.com/v1",
		Model:     "model-x",
		HeaderErr: "bad headers",
	}); err == nil {
		t.Fatal("expected header parse error")
	}
}

func TestOpenAICompatibleLLM_ReadsAPIKeyFile(t *testing.T) {
	pluginData := t.TempDir()
	if err := os.WriteFile(filepath.Join(pluginData, "llm.key"), []byte("file-secret\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Setenv("PLUGIN_DATA", pluginData)

	var authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer server.Close()

	client, err := evolution.NewOpenAICompatibleLLM(evolution.LLMConfig{
		BaseURL:    server.URL,
		Model:      "model-x",
		APIKeyFile: "llm.key",
	})
	if err != nil {
		t.Fatalf("NewOpenAICompatibleLLM: %v", err)
	}
	if _, err := client.Chat(
		context.Background(),
		[]evolution.Message{{Role: "user", Content: "hi"}},
		"",
		0,
	); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if authorization != "Bearer file-secret" {
		t.Fatalf("authorization = %q", authorization)
	}
}

func TestOpenAICompatibleLLM_RejectsUnsafeAPIKeyFile(t *testing.T) {
	pluginData := t.TempDir()
	t.Setenv("PLUGIN_DATA", pluginData)
	outside := filepath.Join(t.TempDir(), "outside.key")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	for _, config := range []evolution.LLMConfig{
		{BaseURL: "https://example.com", Model: "x", APIKeyFile: outside},
		{BaseURL: "https://example.com", Model: "x", APIKeyFile: "missing.key"},
	} {
		if _, err := evolution.NewOpenAICompatibleLLM(config); err == nil {
			t.Fatalf("expected API key file error for %+v", config)
		}
	}

	if err := os.WriteFile(filepath.Join(pluginData, "world.key"), []byte("secret"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := evolution.NewOpenAICompatibleLLM(evolution.LLMConfig{
		BaseURL: "https://example.com", Model: "x", APIKeyFile: "world.key",
	}); err == nil {
		t.Fatal("expected group/world-readable API key file to be rejected")
	}
}

func TestOpenAICompatibleLLM_ErrorStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"bad key"}}`))
	}))
	defer server.Close()

	client, err := evolution.NewOpenAICompatibleLLM(evolution.LLMConfig{
		BaseURL: server.URL,
		Model:   "model-x",
	})
	if err != nil {
		t.Fatalf("NewOpenAICompatibleLLM: %v", err)
	}
	_, err = client.Chat(
		context.Background(),
		[]evolution.Message{{Role: "user", Content: "hi"}},
		"",
		0,
	)
	if err == nil || !strings.Contains(err.Error(), "bad key") {
		t.Fatalf("error = %v, want bad key", err)
	}
}

func TestNewOpenAICompatibleLLM_Validation(t *testing.T) {
	if _, err := evolution.NewOpenAICompatibleLLM(evolution.LLMConfig{Model: "x"}); err == nil {
		t.Fatal("expected missing base URL error")
	}
	if _, err := evolution.NewOpenAICompatibleLLM(evolution.LLMConfig{BaseURL: "ftp://example.com"}); err == nil {
		t.Fatal("expected invalid scheme error")
	}
	if _, err := evolution.NewOpenAICompatibleLLM(evolution.LLMConfig{BaseURL: "https://example.com"}); err == nil {
		t.Fatal("expected missing model error")
	}
	if _, err := evolution.NewOpenAICompatibleLLM(evolution.LLMConfig{
		BaseURL: "https://example.com",
		Model:   "model-x",
		APIKey:  "bad\r\nheader",
	}); err == nil || !strings.Contains(err.Error(), "invalid header characters") {
		t.Fatalf("invalid API key error = %v", err)
	}
}

type openAIChatRequestForTest struct {
	Model       string              `json:"model"`
	Messages    []evolution.Message `json:"messages"`
	Temperature float64             `json:"temperature"`
}
