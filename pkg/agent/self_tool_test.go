package agent

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type selfToolFixture struct {
	loop  *AgentLoop
	cfg   *config.Config
	agent *AgentInstance
	base  *recordingProvider
	alt   *recordingProvider
}

func newSelfToolTestLoop(t *testing.T, selfEnabled, selfWrite bool) *selfToolFixture {
	t.Helper()
	t.Setenv("PICOCLAW_HOME", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()
	cfg.Agents.Defaults.ModelName = "base-model"
	cfg.Agents.Defaults.MaxToolIterations = 4
	cfg.Tools.Self.Enabled = selfEnabled
	cfg.Tools.Self.Write = selfWrite

	baseProvider := &recordingProvider{}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), baseProvider)
	t.Cleanup(al.Close)

	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected a default agent")
	}
	agent.Provider = baseProvider
	agent.Candidates = nil
	agent.CandidateProviders = nil

	cfg.ModelList = config.SecureModelList{
		{
			ModelName: "base-model",
			Provider:  "openai",
			Model:     "openai/base-model",
		},
		{
			ModelName: "alt-model",
			Provider:  "openai",
			Model:     "openai/alt-model",
			APIKeys:   config.SimpleSecureStrings("sk-self-secret"),
		},
	}

	altProvider := &recordingProvider{}
	al.providerFactory = func(modelCfg *config.ModelConfig) (providers.LLMProvider, string, error) {
		return altProvider, modelCfg.Provider, nil
	}
	return &selfToolFixture{
		loop:  al,
		cfg:   cfg,
		agent: agent,
		base:  baseProvider,
		alt:   altProvider,
	}
}

func selfTestContext(agentID, sessionKey string) context.Context {
	return toolshared.WithToolSessionContext(context.Background(), agentID, sessionKey, nil)
}

func TestSelfToolDescriptionStaysCompact(t *testing.T) {
	writeDescription := newSelfTool(nil, true).Description()
	readOnlyDescription := newSelfTool(nil, false).Description()

	if len(writeDescription) > 150 {
		t.Fatalf("self tool description is %d chars, want <= 150: %q",
			len(writeDescription), writeDescription)
	}
	if len(readOnlyDescription) > 160 {
		t.Fatalf("read-only self tool description is %d chars, want <= 160: %q",
			len(readOnlyDescription), readOnlyDescription)
	}
	if !strings.Contains(readOnlyDescription, "Read-only") {
		t.Fatalf("read-only description is missing its mode: %q", readOnlyDescription)
	}
	if strings.Contains(strings.ToLower(writeDescription), "redacted") {
		t.Fatalf("description should not mention redaction: %q", writeDescription)
	}
}

func TestSelfToolRegistrationHonorsConfig(t *testing.T) {
	fixture := newSelfToolTestLoop(t, true, false)
	if _, ok := fixture.agent.Tools.Get("self"); !ok {
		t.Fatal("expected self tool to be registered")
	}

	disabled := newSelfToolTestLoop(t, false, false)
	if _, ok := disabled.agent.Tools.Get("self"); ok {
		t.Fatal("self tool should not be registered when disabled")
	}
	if disabled.cfg.Tools.IsToolEnabled("self") {
		t.Fatal("IsToolEnabled(self) = true, want false")
	}
}

func TestSelfToolConfigRedactsSecretsAndReportsSession(t *testing.T) {
	fixture := newSelfToolTestLoop(t, true, true)
	fixture.cfg.Voice.ElevenLabsAPIKey = "voice-self-secret"
	fixture.cfg.Tools.MCP.Servers = map[string]config.MCPServerConfig{
		"demo": {
			Enabled: true,
			Command: "npx",
			Env:     map[string]string{"GITHUB_TOKEN": "ghp-self-secret"},
		},
	}

	tool := newSelfTool(fixture.loop, true)
	ctx := selfTestContext(fixture.agent.ID, "session-a")
	result := tool.Execute(ctx, map[string]any{"action": "get_config"})
	if result.IsError {
		t.Fatalf("self config error: %s", result.ForLLM)
	}
	for _, secret := range []string{"voice-self-secret", "ghp-self-secret", "sk-self-secret"} {
		if strings.Contains(result.ForLLM, secret) {
			t.Fatalf("self config leaked %q: %s", secret, result.ForLLM)
		}
	}

	var payload struct {
		Config  map[string]any `json:"config"`
		Session map[string]any `json:"session"`
		Write   bool           `json:"write"`
	}
	if err := json.Unmarshal([]byte(result.ForLLM), &payload); err != nil {
		t.Fatalf("self config JSON error: %v", err)
	}
	if !payload.Write {
		t.Fatal("self config write flag = false, want true")
	}
	if payload.Session["agent_id"] != fixture.agent.ID {
		t.Fatalf("session agent_id = %v, want %q", payload.Session["agent_id"], fixture.agent.ID)
	}
	if payload.Session["model"] != "base-model" {
		t.Fatalf("session model = %v, want base-model", payload.Session["model"])
	}
	if payload.Session["model_overridden"] != false {
		t.Fatalf("session model_overridden = %v, want false", payload.Session["model_overridden"])
	}
	if _, ok := payload.Config["voice"]; !ok {
		t.Fatal("self config is missing the voice section")
	}
}

func TestSelfToolReadOnlyRejectsModelChanges(t *testing.T) {
	fixture := newSelfToolTestLoop(t, true, false)
	tool := newSelfTool(fixture.loop, false)
	ctx := selfTestContext(fixture.agent.ID, "session-a")

	for _, action := range []string{"set_model", "reset_model"} {
		args := map[string]any{"action": action}
		if action == "set_model" {
			args["model"] = "alt-model"
		}
		result := tool.Execute(ctx, args)
		if !result.IsError || !strings.Contains(result.ForLLM, "read-only") {
			t.Fatalf("%s result = %+v, want read-only error", action, result)
		}
	}
}

func TestSelfToolSetModelRequiresSessionContext(t *testing.T) {
	fixture := newSelfToolTestLoop(t, true, true)
	tool := newSelfTool(fixture.loop, true)

	result := tool.Execute(context.Background(), map[string]any{
		"action": "set_model",
		"model":  "alt-model",
	})
	if !result.IsError || !strings.Contains(result.ForLLM, "active session") {
		t.Fatalf("result = %+v, want active session error", result)
	}
}

func TestSelfToolRejectsUnknownModelAndArguments(t *testing.T) {
	fixture := newSelfToolTestLoop(t, true, true)
	tool := newSelfTool(fixture.loop, true)
	ctx := selfTestContext(fixture.agent.ID, "session-a")

	result := tool.Execute(ctx, map[string]any{"action": "set_model", "model": "missing"})
	if !result.IsError || !strings.Contains(result.ForLLM, "not in model_list") {
		t.Fatalf("unknown model result = %+v, want model_list error", result)
	}

	result = tool.Execute(ctx, map[string]any{"action": "get_config", "model": "alt-model"})
	if !result.IsError || !strings.Contains(result.ForLLM, "unknown argument") {
		t.Fatalf("unknown argument result = %+v, want unknown argument error", result)
	}
}

func TestSelfToolSessionModelAppliesToNextTurnAndResets(t *testing.T) {
	fixture := newSelfToolTestLoop(t, true, true)
	tool := newSelfTool(fixture.loop, true)
	ctx := selfTestContext(fixture.agent.ID, "session-a")

	result := tool.Execute(ctx, map[string]any{"action": "set_model", "model": "alt-model"})
	if result.IsError {
		t.Fatalf("set_model error: %s", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "next turn") {
		t.Fatalf("set_model result = %q, want next turn notice", result.ForLLM)
	}

	if _, err := fixture.loop.runAgentLoop(context.Background(), fixture.agent, processOptions{
		Dispatch: DispatchRequest{SessionKey: "session-a", UserMessage: "hello"},
	}); err != nil {
		t.Fatalf("runAgentLoop with session model error: %v", err)
	}
	if fixture.alt.lastModel != "openai/alt-model" {
		t.Fatalf("session turn used model %q, want openai/alt-model", fixture.alt.lastModel)
	}
	if fixture.base.lastModel != "" {
		t.Fatalf("session turn unexpectedly used the base provider (model %q)", fixture.base.lastModel)
	}

	if _, err := fixture.loop.runAgentLoop(context.Background(), fixture.agent, processOptions{
		Dispatch: DispatchRequest{SessionKey: "session-b", UserMessage: "other session"},
	}); err != nil {
		t.Fatalf("runAgentLoop for another session error: %v", err)
	}
	if fixture.base.lastModel != "base-model" {
		t.Fatalf("other session used model %q, want base-model", fixture.base.lastModel)
	}

	if result := tool.Execute(ctx, map[string]any{"action": "reset_model"}); result.IsError {
		t.Fatalf("reset_model error: %s", result.ForLLM)
	}
	if _, err := fixture.loop.runAgentLoop(context.Background(), fixture.agent, processOptions{
		Dispatch: DispatchRequest{SessionKey: "session-a", UserMessage: "again"},
	}); err != nil {
		t.Fatalf("runAgentLoop after reset error: %v", err)
	}
	if fixture.base.lastModel != "base-model" {
		t.Fatalf("reset turn used model %q, want base-model", fixture.base.lastModel)
	}
}

func TestSelfToolSessionModelConfigReportsOverride(t *testing.T) {
	fixture := newSelfToolTestLoop(t, true, true)
	tool := newSelfTool(fixture.loop, true)
	ctx := selfTestContext(fixture.agent.ID, "session-a")

	if result := tool.Execute(ctx, map[string]any{"action": "set_model", "model": "alt-model"}); result.IsError {
		t.Fatalf("set_model error: %s", result.ForLLM)
	}
	result := tool.Execute(ctx, map[string]any{"action": "get_config"})
	if result.IsError {
		t.Fatalf("config error: %s", result.ForLLM)
	}

	var payload struct {
		Session map[string]any `json:"session"`
	}
	if err := json.Unmarshal([]byte(result.ForLLM), &payload); err != nil {
		t.Fatalf("config JSON error: %v", err)
	}
	if payload.Session["model"] != "alt-model" {
		t.Fatalf("session model = %v, want alt-model", payload.Session["model"])
	}
	if payload.Session["model_overridden"] != true {
		t.Fatalf("session model_overridden = %v, want true", payload.Session["model_overridden"])
	}
}

func TestClearHistoryDropsSessionModel(t *testing.T) {
	fixture := newSelfToolTestLoop(t, true, true)
	key := sessionModelKey{agentID: fixture.agent.ID, sessionKey: "session-clear"}
	if err := fixture.loop.setSessionModel(fixture.agent.ID, "session-clear", "alt-model", fixture.agent); err != nil {
		t.Fatalf("setSessionModel() error: %v", err)
	}
	if fixture.loop.sessionModel(key) == nil {
		t.Fatal("expected a session model before /clear")
	}

	opts := processOptions{Dispatch: DispatchRequest{SessionKey: key.sessionKey, UserMessage: "/clear"}}
	if _, handled := fixture.loop.handleCommand(context.Background(), bus.InboundMessage{
		Channel:  "cli",
		ChatID:   "chat-1",
		SenderID: "user-1",
		Content:  "/clear",
	}, fixture.agent, &opts); !handled {
		t.Fatal("/clear was not handled")
	}
	if fixture.loop.sessionModel(key) != nil {
		t.Fatal("expected /clear to drop the session model")
	}
}

func TestModelCommandClearsSessionOverride(t *testing.T) {
	fixture := newSelfToolTestLoop(t, true, true)
	key := sessionModelKey{agentID: fixture.agent.ID, sessionKey: "session-model"}
	if err := fixture.loop.setSessionModel(fixture.agent.ID, key.sessionKey, "alt-model", fixture.agent); err != nil {
		t.Fatalf("setSessionModel() error: %v", err)
	}

	opts := processOptions{Dispatch: DispatchRequest{SessionKey: key.sessionKey}}
	rt := fixture.loop.buildCommandsRuntime(context.Background(), fixture.agent, &opts, "cli")
	if name, _ := rt.GetModelInfo(); name != "alt-model" {
		t.Fatalf("GetModelInfo() = %q, want alt-model", name)
	}
	if _, err := rt.SwitchModel("base-model"); err != nil {
		t.Fatalf("SwitchModel() error: %v", err)
	}
	if fixture.loop.sessionModel(key) != nil {
		t.Fatal("/model did not clear the session model override")
	}
	if name, _ := rt.GetModelInfo(); name != "base-model" {
		t.Fatalf("GetModelInfo() after /model = %q, want base-model", name)
	}
}

func TestSessionModelOverrideUpdatesBudgets(t *testing.T) {
	fixture := newSelfToolTestLoop(t, false, false)
	temperature := 0.2
	fixture.cfg.ModelList[1].MaxTokens = 2048
	fixture.cfg.ModelList[1].ContextWindow = 32000
	fixture.cfg.ModelList[1].Temperature = &temperature

	if err := fixture.loop.setSessionModel(
		fixture.agent.ID, "session-budget", "alt-model", fixture.agent,
	); err != nil {
		t.Fatalf("setSessionModel() error: %v", err)
	}
	key := sessionModelKey{agentID: fixture.agent.ID, sessionKey: "session-budget"}
	override := fixture.loop.acquireSessionModelOverride(key)
	if override == nil {
		t.Fatal("expected an acquired session model override")
	}
	defer fixture.loop.releaseSessionModelOverride(override)

	clone := override.apply(fixture.agent)
	if clone.Model != "alt-model" {
		t.Fatalf("clone.Model = %q, want alt-model", clone.Model)
	}
	if clone.MaxTokens != 2048 {
		t.Fatalf("clone.MaxTokens = %d, want 2048", clone.MaxTokens)
	}
	if clone.ContextWindow != 32000 {
		t.Fatalf("clone.ContextWindow = %d, want 32000", clone.ContextWindow)
	}
	if clone.Temperature != temperature {
		t.Fatalf("clone.Temperature = %v, want %v", clone.Temperature, temperature)
	}
	if clone.Router != nil {
		t.Fatal("session override should disable light-model routing")
	}
}

type selfStatefulProvider struct {
	closed atomic.Int32
}

func (p *selfStatefulProvider) Chat(
	context.Context,
	[]providers.Message,
	[]providers.ToolDefinition,
	string,
	map[string]any,
) (*providers.LLMResponse, error) {
	return &providers.LLMResponse{Content: "ok"}, nil
}

func (p *selfStatefulProvider) GetDefaultModel() string { return "alt-model" }

func (p *selfStatefulProvider) Close() { p.closed.Add(1) }

func TestSessionModelOverrideReferenceCounting(t *testing.T) {
	fixture := newSelfToolTestLoop(t, false, false)
	stateful := &selfStatefulProvider{}
	fixture.loop.providerFactory = func(
		modelCfg *config.ModelConfig,
	) (providers.LLMProvider, string, error) {
		return stateful, modelCfg.Provider, nil
	}

	if err := fixture.loop.setSessionModel(
		fixture.agent.ID, "session-ref", "alt-model", fixture.agent,
	); err != nil {
		t.Fatalf("setSessionModel() error: %v", err)
	}
	key := sessionModelKey{agentID: fixture.agent.ID, sessionKey: "session-ref"}
	override := fixture.loop.acquireSessionModelOverride(key)
	if override == nil {
		t.Fatal("expected an acquired session model override")
	}

	fixture.loop.clearSessionModelOverride(key)
	if got := stateful.closed.Load(); got != 0 {
		t.Fatalf("provider closed while a turn held it: %d", got)
	}
	fixture.loop.releaseSessionModelOverride(override)
	if got := stateful.closed.Load(); got != 1 {
		t.Fatalf("provider close count = %d, want 1", got)
	}
	if fixture.loop.sessionModel(key) != nil {
		t.Fatal("override still present after clear")
	}
}
