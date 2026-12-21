package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// The CLI/headless agent must inject a media store just like the gateway.
// Before the fix load_image failed with "media store not configured" and the
// model never received the image inline.
func TestAgentCmdInjectsMediaStoreForLoadImage(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(home, "workspace")
	require.NoError(t, os.MkdirAll(workspace, 0o755))
	t.Setenv("PICOCLAW_HOME", home)

	imagePath := filepath.Join(workspace, "icon.png")
	require.NoError(t, os.WriteFile(imagePath, []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), 0o600))

	var (
		mu                       sync.Mutex
		requests                 int
		secondHasImage           bool
		secondHasMediaStoreError bool
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		mu.Lock()
		requests++
		requestNo := requests
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if requestNo == 1 {
			args, err := json.Marshal(map[string]string{"path": imagePath})
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "chatcmpl-1",
				"object":  "chat.completion",
				"created": 1,
				"model":   "test-model",
				"choices": []any{map[string]any{
					"index": 0,
					"message": map[string]any{
						"role":    "assistant",
						"content": nil,
						"tool_calls": []any{map[string]any{
							"id":   "call_load_image_1",
							"type": "function",
							"function": map[string]any{
								"name":      "load_image",
								"arguments": string(args),
							},
						}},
					},
					"finish_reason": "tool_calls",
				}},
				"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
			})
			return
		}

		raw, err := json.Marshal(body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		text := string(raw)
		mu.Lock()
		secondHasImage = strings.Contains(text, "image_url") && strings.Contains(text, "data:image/")
		secondHasMediaStoreError = strings.Contains(text, "media store not configured")
		mu.Unlock()

		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-2",
			"object":  "chat.completion",
			"created": 2,
			"model":   "test-model",
			"choices": []any{map[string]any{
				"index": 0,
				"message": map[string]any{
					"role":    "assistant",
					"content": "VISION_OK",
				},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
	}))
	defer server.Close()

	configJSON := fmt.Sprintf(`{
		"version": 3,
		"model_list": [{
			"model_name": "test-model",
			"provider": "openai",
			"model": "test-model",
			"api_base": %q,
			"api_keys": ["test-key"],
			"enabled": true
		}],
		"agents": {
			"defaults": {
				"model_name": "test-model",
				"workspace": %q,
				"restrict_to_workspace": true,
				"max_tokens": 1024,
				"context_window": 128000,
				"max_tool_iterations": 5
			}
		},
		"tools": {
			"load_image": {"enabled": true}
		}
	}`, server.URL+"/v1", workspace)
	require.NoError(t, os.WriteFile(filepath.Join(home, "config.json"), []byte(configJSON), 0o600))

	var out bytes.Buffer
	err := agentCmd(runOptions{
		message:      "describe the image",
		sessionKey:   "cli:test",
		outputFormat: outputFormatText,
		noSession:    true,
	}, strings.NewReader(""), &out)
	require.NoError(t, err)
	require.Contains(t, out.String(), "VISION_OK")

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 2, requests)
	require.False(t, secondHasMediaStoreError, "load_image must not fail with media store not configured")
	require.True(t, secondHasImage, "second LLM request should include the loaded image inline")
}
