package asr

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestWhisperTranscriberParsesUsageAndGenerationID(t *testing.T) {
	tmpDir := t.TempDir()
	audioPath := filepath.Join(tmpDir, "clip.ogg")
	if err := os.WriteFile(audioPath, []byte("fake-audio-data"), 0o644); err != nil {
		t.Fatalf("failed to write fake audio file: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/transcriptions" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil {
			t.Fatalf("ParseMediaType() error = %v", err)
		}
		if mediaType != "multipart/form-data" {
			t.Fatalf("content-type = %q, want multipart/form-data", mediaType)
		}
		reader := multipart.NewReader(r.Body, params["boundary"])
		fields := map[string]string{}
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("NextPart() error = %v", err)
			}
			if part.FormName() == "file" {
				continue
			}
			body, readErr := io.ReadAll(part)
			if readErr != nil {
				t.Fatalf("ReadAll(part) error = %v", readErr)
			}
			fields[part.FormName()] = string(body)
		}
		if fields["model"] != "openai/whisper-large-v3-turbo" {
			t.Errorf("model field = %q, want %q", fields["model"], "openai/whisper-large-v3-turbo")
		}
		if fields["response_format"] != "json" {
			t.Errorf("response_format field = %q, want json", fields["response_format"])
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Generation-Id", "gen-stt-123")
		_, _ = w.Write([]byte(`{
			"text": "ciao mondo",
			"language": "it",
			"usage": {
				"seconds": 9.2,
				"total_tokens": 113,
				"input_tokens": 83,
				"output_tokens": 30,
				"cost": 0.000508
			}
		}`))
	}))
	defer srv.Close()

	tr := NewWhisperTranscriber(&config.ModelConfig{
		ModelName: "openrouter-stt",
		Provider:  "openrouter",
		Model:     "openai/whisper-large-v3-turbo",
		APIBase:   srv.URL + "/v1",
		APIKeys:   config.SimpleSecureStrings("sk-test"),
	})
	if tr == nil {
		t.Fatal("NewWhisperTranscriber() = nil")
	}

	resp, err := tr.Transcribe(context.Background(), audioPath)
	if err != nil {
		t.Fatalf("Transcribe() error: %v", err)
	}
	if resp.Text != "ciao mondo" {
		t.Errorf("Text = %q, want %q", resp.Text, "ciao mondo")
	}
	if resp.Language != "it" {
		t.Errorf("Language = %q, want it", resp.Language)
	}
	if resp.GenerationID != "gen-stt-123" {
		t.Errorf("GenerationID = %q, want gen-stt-123", resp.GenerationID)
	}
	if resp.Model != "openrouter-stt" {
		t.Errorf("Model = %q, want openrouter-stt", resp.Model)
	}
	if resp.Usage == nil {
		t.Fatal("Usage = nil, want parsed usage")
	}
	if resp.Usage.Seconds != 9.2 || resp.Usage.TotalTokens != 113 ||
		resp.Usage.InputTokens != 83 || resp.Usage.OutputTokens != 30 ||
		resp.Usage.CostUSD != 0.000508 {
		t.Fatalf("Usage = %+v", resp.Usage)
	}
	info := resp.Usage.UsageInfo()
	if info.PromptTokens != 83 || info.CompletionTokens != 30 || info.TotalTokens != 113 ||
		info.CostUSD != 0.000508 || info.AudioSeconds != 9.2 || info.Requests != 1 {
		t.Fatalf("UsageInfo() = %+v", info)
	}
}

func TestWhisperTranscriberWithoutUsage(t *testing.T) {
	tmpDir := t.TempDir()
	audioPath := filepath.Join(tmpDir, "clip.ogg")
	if err := os.WriteFile(audioPath, []byte("fake-audio-data"), 0o644); err != nil {
		t.Fatalf("failed to write fake audio file: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"text": "plain transcript"})
	}))
	defer srv.Close()

	tr := newWhisperTranscriber("sk-test", srv.URL, "openai/whisper-1", "openai")
	resp, err := tr.Transcribe(context.Background(), audioPath)
	if err != nil {
		t.Fatalf("Transcribe() error: %v", err)
	}
	if resp.Text != "plain transcript" {
		t.Errorf("Text = %q, want plain transcript", resp.Text)
	}
	if resp.Usage != nil {
		t.Errorf("Usage = %+v, want nil when provider reports none", resp.Usage)
	}
	if resp.GenerationID != "" {
		t.Errorf("GenerationID = %q, want empty", resp.GenerationID)
	}
	if resp.Model != "openai/whisper-1" {
		t.Errorf("Model = %q, want the configured model id as fallback", resp.Model)
	}
}
