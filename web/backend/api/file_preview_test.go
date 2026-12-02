package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/sipeed/picoclaw/pkg/config"
)

func TestHandleFilePreviewUsesAgentWorkspaceAndRejectsUnknownAgent(t *testing.T) {
	configPath, cleanup := setupOAuthTestEnv(t)
	defer cleanup()

	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	agentWorkspace := t.TempDir()
	cfg.Agents.Defaults.RestrictToWorkspace = true
	cfg.Agents.List = []config.AgentConfig{
		{ID: "main", Default: true},
		{ID: "support", Workspace: agentWorkspace},
	}
	if err := config.SaveConfig(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(agentWorkspace, "notes.txt")
	if err := os.WriteFile(filePath, []byte("agent notes"), 0o600); err != nil {
		t.Fatal(err)
	}

	h := NewHandler(configPath)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	previewRec := httptest.NewRecorder()
	previewURL := "/api/files/preview?path=" + url.QueryEscape(filePath) + "&agent_id=support"
	mux.ServeHTTP(previewRec, httptest.NewRequest(http.MethodGet, previewURL, nil))
	if previewRec.Code != http.StatusOK {
		t.Fatalf("preview status = %d, body=%s", previewRec.Code, previewRec.Body.String())
	}

	unknownRec := httptest.NewRecorder()
	unknownURL := "/api/files/preview?path=" + url.QueryEscape(filePath) + "&agent_id=missing"
	mux.ServeHTTP(unknownRec, httptest.NewRequest(http.MethodGet, unknownURL, nil))
	if unknownRec.Code != http.StatusBadRequest {
		t.Fatalf("unknown agent status = %d, want 400", unknownRec.Code)
	}
}
