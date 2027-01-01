package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func TestGetSubagentsReturnsImplicitMainAgent(t *testing.T) {
	configPath, cleanup := setupOAuthTestEnv(t)
	defer cleanup()

	h := NewHandler(configPath)
	mux := http.NewServeMux()
	h.registerSubagentRoutes(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/agents/subagents", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}

	var resp subagentDashboardResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Configured {
		t.Fatal("expected implicit agent configuration")
	}
	if len(resp.Agents) != 1 || resp.Agents[0].ID != "main" || !resp.Agents[0].Implicit {
		t.Fatalf("agents = %#v, want implicit main", resp.Agents)
	}
}

func TestUpdateSubagentsPersistsSettingsAndPermissions(t *testing.T) {
	configPath, cleanup := setupOAuthTestEnv(t)
	defer cleanup()

	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Agents.List = []config.AgentConfig{
		{ID: "main", Default: true, Workspace: "/tmp/main-agent"},
		{ID: "research", Name: "Research", Workspace: "/tmp/research-agent", Skills: []string{"browser"}},
		{ID: "writer", Name: "Writer", Model: &config.AgentModelConfig{Primary: "fast"}},
	}
	if saveErr := config.SaveConfig(configPath, cfg); saveErr != nil {
		t.Fatal(saveErr)
	}

	h := NewHandler(configPath)
	mux := http.NewServeMux()
	h.registerSubagentRoutes(mux)

	body := `{
		"tools": {"subagent": false, "spawn": true, "spawn_status": true},
		"limits": {
			"max_depth": 4,
			"max_concurrent": 6,
			"concurrency_timeout_sec": 45,
			"default_timeout_minutes": 10,
			"default_token_budget": 12000
		},
		"agents": [
			{"id": "main", "allow_agents": ["research", "research", "main"]},
			{"id": "research", "allow_agents": ["*", "writer"]},
			{"id": "writer", "allow_agents": ["main"], "subagent_model": {"primary": "research-model", "fallbacks": ["fast", "research-model", "backup"]}}
		]
	}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/agents/subagents", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}

	updated, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !updated.Tools.Subagent.Enabled || !updated.Tools.Spawn.Enabled || !updated.Tools.SpawnStatus.Enabled {
		t.Fatalf("subagent tools = %#v, want all enabled", updated.Tools)
	}
	if updated.Agents.Defaults.SubTurn != (config.SubTurnConfig{
		MaxDepth:              4,
		MaxConcurrent:         6,
		ConcurrencyTimeoutSec: 45,
		DefaultTimeoutMinutes: 10,
		DefaultTokenBudget:    12000,
	}) {
		t.Fatalf("subturn = %#v", updated.Agents.Defaults.SubTurn)
	}

	main := updated.Agents.List[0]
	if main.Subagents == nil || len(main.Subagents.AllowAgents) != 1 || main.Subagents.AllowAgents[0] != "research" {
		t.Fatalf("main subagents = %#v", main.Subagents)
	}
	research := updated.Agents.List[1]
	if research.Subagents == nil ||
		len(research.Subagents.AllowAgents) != 1 ||
		research.Subagents.AllowAgents[0] != "*" {
		t.Fatalf("research subagents = %#v", research.Subagents)
	}
	if research.Name != "Research" || len(research.Skills) != 1 || research.Skills[0] != "browser" {
		t.Fatalf("unrelated research fields were not preserved: %#v", research)
	}
	writer := updated.Agents.List[2]
	if writer.Subagents == nil || writer.Subagents.Model == nil {
		t.Fatalf("writer subagents = %#v", writer.Subagents)
	}
	if writer.Subagents.Model.Primary != "research-model" ||
		len(writer.Subagents.Model.Fallbacks) != 2 ||
		writer.Subagents.Model.Fallbacks[0] != "fast" ||
		writer.Subagents.Model.Fallbacks[1] != "backup" {
		t.Fatalf("writer model override = %#v", writer.Subagents.Model)
	}
	if len(writer.Subagents.AllowAgents) != 1 || writer.Subagents.AllowAgents[0] != "main" {
		t.Fatalf("writer allow agents = %#v", writer.Subagents.AllowAgents)
	}
}

func TestGetActiveSubagentsWithoutGateway(t *testing.T) {
	configPath, cleanup := setupOAuthTestEnv(t)
	defer cleanup()

	h := NewHandler(configPath)
	mux := http.NewServeMux()
	h.registerSubagentRoutes(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/agents/subagents/active", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"runtime_available"`) {
		t.Fatalf("active endpoint returned the wrong payload: %s", rec.Body.String())
	}

	var resp subagentActiveResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.RuntimeAvailable {
		t.Fatal("RuntimeAvailable = true, want false without a gateway")
	}
	if resp.Active == nil || len(resp.Active) != 0 {
		t.Fatalf("active = %#v, want empty slice", resp.Active)
	}
	if resp.Recent == nil || len(resp.Recent) != 0 {
		t.Fatalf("recent = %#v, want empty slice", resp.Recent)
	}
}

func TestUpdateSubagentsRejectsUnknownTarget(t *testing.T) {
	configPath, cleanup := setupOAuthTestEnv(t)
	defer cleanup()

	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Agents.List = []config.AgentConfig{{ID: "main", Default: true}}
	if saveErr := config.SaveConfig(configPath, cfg); saveErr != nil {
		t.Fatal(saveErr)
	}

	h := NewHandler(configPath)
	mux := http.NewServeMux()
	h.registerSubagentRoutes(mux)

	body := `{
		"tools": {"subagent": true, "spawn": true, "spawn_status": false},
		"limits": {},
		"agents": [{"id": "main", "allow_agents": ["missing"]}]
	}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/agents/subagents", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusBadRequest, rec.Body.String())
	}

	updated, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Agents.List[0].Subagents != nil {
		t.Fatalf("invalid request should not persist subagents: %#v", updated.Agents.List[0].Subagents)
	}
}

func TestGetSubagentConversationRequiresChildID(t *testing.T) {
	configPath, cleanup := setupOAuthTestEnv(t)
	defer cleanup()

	h := NewHandler(configPath)
	mux := http.NewServeMux()
	h.registerSubagentRoutes(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/agents/subagents/conversation", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
}

func TestGetSubagentConversationFallsBackWhenGatewayIsUnavailable(t *testing.T) {
	configPath, cleanup := setupOAuthTestEnv(t)
	defer cleanup()

	h := NewHandler(configPath)
	mux := http.NewServeMux()
	h.registerSubagentRoutes(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(
		http.MethodGet,
		"/api/agents/subagents/conversation?child_id=subturn-1&chat_id=pico:session-1",
		nil,
	))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}

	var resp subagentConversationResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.RuntimeAvailable || resp.Found {
		t.Fatalf("response = %+v, want unavailable and not found", resp)
	}
	if resp.Messages == nil || len(resp.Messages) != 0 {
		t.Fatalf("messages = %#v, want empty slice", resp.Messages)
	}
}

func TestToSubagentConversationResponseConvertsTranscript(t *testing.T) {
	upstream := gatewaySubagentConversationResponse{
		RuntimeAvailable: true,
		Found:            true,
		Conversation: &gatewaySubagentConversationBody{
			Task: subagentActiveTask{
				TurnID:        "subturn-1",
				ChildID:       "subturn-1",
				Label:         "Review",
				Task:          "review the patch",
				AgentID:       "main",
				AgentName:     "Main",
				ChatID:        "pico:session-1",
				Status:        "completed",
				ThinkingLevel: "high",
			},
			Messages: []providers.Message{
				{Role: "user", Content: "review the patch"},
				{
					Role: "assistant",
					ToolCalls: []providers.ToolCall{{
						ID:   "call-1",
						Type: "function",
						Function: &providers.FunctionCall{
							Name:      "read_file",
							Arguments: `{"path":"main.go"}`,
						},
					}},
				},
				{Role: "tool", ToolCallID: "call-1", Content: "package main"},
				{Role: "assistant", Content: "Found one issue."},
			},
		},
	}

	resp := toSubagentConversationResponse(upstream, 80)
	if !resp.RuntimeAvailable || !resp.Found || resp.Task == nil {
		t.Fatalf("response = %+v", resp)
	}
	if resp.Task.ChildID != "subturn-1" || resp.Task.Label != "Review" ||
		resp.Task.Status != "completed" || resp.Task.ThinkingLevel != "high" {
		t.Fatalf("task = %+v", resp.Task)
	}
	if len(resp.Messages) != 3 {
		t.Fatalf("messages = %+v, want user, tool calls, final reply", resp.Messages)
	}
	if resp.Messages[0].Role != "user" || resp.Messages[0].Content != "review the patch" {
		t.Fatalf("user message = %+v", resp.Messages[0])
	}
	if resp.Messages[1].Kind != "tool_calls" || len(resp.Messages[1].ToolCalls) != 1 ||
		resp.Messages[1].ToolCalls[0].Output != "package main" {
		t.Fatalf("tool call message = %+v", resp.Messages[1])
	}
	if resp.Messages[2].Role != "assistant" || resp.Messages[2].Content != "Found one issue." {
		t.Fatalf("assistant message = %+v", resp.Messages[2])
	}
}

func TestGetActiveSubagentsFallsBackWhenGatewayIsUnavailable(t *testing.T) {
	configPath, cleanup := setupOAuthTestEnv(t)
	defer cleanup()

	h := NewHandler(configPath)
	mux := http.NewServeMux()
	h.registerSubagentRoutes(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/agents/subagents/active", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}

	var resp subagentActiveResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.RuntimeAvailable {
		t.Fatal("RuntimeAvailable = true, want false")
	}
	if resp.Active == nil || len(resp.Active) != 0 {
		t.Fatalf("active = %#v, want empty slice", resp.Active)
	}
	if resp.Recent == nil || len(resp.Recent) != 0 {
		t.Fatalf("recent = %#v, want empty slice", resp.Recent)
	}
}
