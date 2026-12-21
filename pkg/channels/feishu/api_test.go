package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestLarkClientCreateMessageCachesToken(t *testing.T) {
	var tokenCalls, messageCalls atomic.Int32
	var lastAuth string
	var lastBody map[string]string

	mux := http.NewServeMux()
	mux.HandleFunc(tenantTokenPath, func(w http.ResponseWriter, _ *http.Request) {
		tokenCalls.Add(1)
		writeJSON(t, w, map[string]any{
			"code":                0,
			"tenant_access_token": "t-cached",
			"expire":              7200,
		})
	})
	mux.HandleFunc("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		messageCalls.Add(1)
		lastAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&lastBody); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		writeJSON(t, w, map[string]any{
			"code": 0,
			"msg":  "ok",
			"data": map[string]string{"message_id": "om_1"},
		})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := newLarkClient("app", "secret", false)
	client.baseURL = server.URL

	for i := 0; i < 2; i++ {
		messageID, err := client.createMessage(context.Background(), "oc_1", msgTypeText, `{"text":"hi"}`)
		if err != nil {
			t.Fatalf("createMessage() error = %v", err)
		}
		if messageID != "om_1" {
			t.Fatalf("createMessage() = %q, want om_1", messageID)
		}
	}

	if got := tokenCalls.Load(); got != 1 {
		t.Fatalf("tenant token calls = %d, want 1 (token must be cached)", got)
	}
	if got := messageCalls.Load(); got != 2 {
		t.Fatalf("message calls = %d, want 2", got)
	}
	if lastAuth != "Bearer t-cached" {
		t.Fatalf("authorization header = %q, want Bearer t-cached", lastAuth)
	}
	if lastBody["receive_id"] != "oc_1" || lastBody["msg_type"] != msgTypeText {
		t.Fatalf("unexpected request body: %#v", lastBody)
	}
}

func TestLarkClientRetriesOnInvalidToken(t *testing.T) {
	var tokenCalls, messageCalls atomic.Int32
	var authHeaders []string

	mux := http.NewServeMux()
	mux.HandleFunc(tenantTokenPath, func(w http.ResponseWriter, _ *http.Request) {
		call := tokenCalls.Add(1)
		writeJSON(t, w, map[string]any{
			"code":                0,
			"tenant_access_token": fmt.Sprintf("t-%d", call),
			"expire":              7200,
		})
	})
	mux.HandleFunc("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		call := messageCalls.Add(1)
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		if call == 1 {
			writeJSON(t, w, map[string]any{
				"code": tenantTokenInvalidCode,
				"msg":  "token invalid",
			})
			return
		}
		writeJSON(t, w, map[string]any{
			"code": 0,
			"data": map[string]string{"message_id": "om_retry"},
		})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := newLarkClient("app", "secret", false)
	client.baseURL = server.URL

	messageID, err := client.createMessage(context.Background(), "oc_1", msgTypeText, `{"text":"hi"}`)
	if err != nil {
		t.Fatalf("createMessage() error = %v", err)
	}
	if messageID != "om_retry" {
		t.Fatalf("createMessage() = %q, want om_retry", messageID)
	}
	if got := tokenCalls.Load(); got != 2 {
		t.Fatalf("tenant token calls = %d, want 2", got)
	}
	if got := messageCalls.Load(); got != 2 {
		t.Fatalf("message calls = %d, want 2", got)
	}
	if len(authHeaders) != 2 || authHeaders[1] != "Bearer t-2" {
		t.Fatalf("authorization headers = %v, want a refreshed token on retry", authHeaders)
	}
}

func TestLarkClientDownloadResource(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc(tenantTokenPath, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{"code": 0, "tenant_access_token": "t", "expire": 7200})
	})
	mux.HandleFunc("/open-apis/im/v1/messages/om_1/resources/file_1", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("type"); got != "file" {
			t.Errorf("resource type = %q, want file", got)
		}
		w.Header().Set("Content-Disposition", `attachment; filename="report.pdf"`)
		_, _ = w.Write([]byte("pdf-data"))
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := newLarkClient("app", "secret", false)
	client.baseURL = server.URL

	body, filename, err := client.getMessageResource(context.Background(), "om_1", "file_1", "file")
	if err != nil {
		t.Fatalf("getMessageResource() error = %v", err)
	}
	defer body.Close()

	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read resource: %v", err)
	}
	if string(data) != "pdf-data" {
		t.Fatalf("resource body = %q, want pdf-data", data)
	}
	if filename != "report.pdf" {
		t.Fatalf("resource filename = %q, want report.pdf", filename)
	}
}

func TestLarkClientUploadImage(t *testing.T) {
	var gotType, gotFilename string

	mux := http.NewServeMux()
	mux.HandleFunc(tenantTokenPath, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{"code": 0, "tenant_access_token": "t", "expire": 7200})
	})
	mux.HandleFunc("/open-apis/im/v1/images", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("parse multipart: %v", err)
			return
		}
		gotType = r.FormValue("image_type")
		file, header, err := r.FormFile("image")
		if err != nil {
			t.Errorf("form file: %v", err)
			return
		}
		defer file.Close()
		gotFilename = header.Filename
		writeJSON(t, w, map[string]any{"code": 0, "data": map[string]string{"image_key": "img_1"}})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	path := filepath.Join(t.TempDir(), "photo.png")
	if err := os.WriteFile(path, []byte("png-data"), 0o600); err != nil {
		t.Fatalf("write temp image: %v", err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open temp image: %v", err)
	}
	defer file.Close()

	client := newLarkClient("app", "secret", false)
	client.baseURL = server.URL

	imageKey, err := client.uploadImage(context.Background(), file, filepath.Base(path))
	if err != nil {
		t.Fatalf("uploadImage() error = %v", err)
	}
	if imageKey != "img_1" {
		t.Fatalf("uploadImage() = %q, want img_1", imageKey)
	}
	if gotType != "message" {
		t.Fatalf("image_type = %q, want message", gotType)
	}
	if !strings.HasSuffix(gotFilename, "photo.png") {
		t.Fatalf("multipart filename = %q, want photo.png", gotFilename)
	}
}

func writeJSON(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Errorf("encode response: %v", err)
	}
}

func TestLarkClientEndpointPaths(t *testing.T) {
	var lastMethod, lastPath string

	mux := http.NewServeMux()
	mux.HandleFunc(tenantTokenPath, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{"code": 0, "tenant_access_token": "t", "expire": 7200})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		lastMethod, lastPath = r.Method, r.URL.Path

		switch r.URL.Path {
		case "/open-apis/im/v1/messages/om_1":
			if r.Method == http.MethodGet {
				writeJSON(t, w, map[string]any{
					"code": 0,
					"data": map[string]any{"items": []map[string]string{{"message_id": "om_1"}}},
				})
				return
			}
			writeJSON(t, w, map[string]any{"code": 0})
		case "/open-apis/im/v1/messages/om_1/reactions":
			writeJSON(t, w, map[string]any{"code": 0, "data": map[string]string{"reaction_id": "r_1"}})
		case "/open-apis/im/v1/messages/om_1/reactions/r_1":
			writeJSON(t, w, map[string]any{"code": 0})
		case "/open-apis/bot/v3/info":
			writeJSON(t, w, map[string]any{"code": 0, "bot": map[string]string{"open_id": "ou_1"}})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			writeJSON(t, w, map[string]any{"code": 404, "msg": "unexpected"})
		}
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := newLarkClient("app", "secret", false)
	client.baseURL = server.URL

	tests := []struct {
		name   string
		method string
		path   string
		call   func() error
	}{
		{
			name:   "patch message",
			method: http.MethodPatch,
			path:   "/open-apis/im/v1/messages/om_1",
			call:   func() error { return client.patchMessage(context.Background(), "om_1", "{}") },
		},
		{
			name:   "delete message",
			method: http.MethodDelete,
			path:   "/open-apis/im/v1/messages/om_1",
			call:   func() error { return client.deleteMessage(context.Background(), "om_1") },
		},
		{
			name:   "get message",
			method: http.MethodGet,
			path:   "/open-apis/im/v1/messages/om_1",
			call: func() error {
				_, err := client.getMessage(context.Background(), "om_1")
				return err
			},
		},
		{
			name:   "create reaction",
			method: http.MethodPost,
			path:   "/open-apis/im/v1/messages/om_1/reactions",
			call: func() error {
				_, err := client.createReaction(context.Background(), "om_1", "Pin")
				return err
			},
		},
		{
			name:   "delete reaction",
			method: http.MethodDelete,
			path:   "/open-apis/im/v1/messages/om_1/reactions/r_1",
			call:   func() error { return client.deleteReaction(context.Background(), "om_1", "r_1") },
		},
		{
			name:   "bot info",
			method: http.MethodGet,
			path:   "/open-apis/bot/v3/info",
			call: func() error {
				_, err := client.botOpenID(context.Background())
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lastMethod, lastPath = "", ""
			if err := tt.call(); err != nil {
				t.Fatalf("%s error = %v", tt.name, err)
			}
			if lastMethod != tt.method || lastPath != tt.path {
				t.Fatalf("request = %s %s, want %s %s", lastMethod, lastPath, tt.method, tt.path)
			}
		})
	}
}
