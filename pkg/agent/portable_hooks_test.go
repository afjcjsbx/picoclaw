//go:build !no_mcp

package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/plugins"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/session"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type portableHookBehavior struct {
	LogPath            string   `json:"log_path"`
	SessionContext     string   `json:"session_context"`
	PromptContext      string   `json:"prompt_context"`
	DenyPromptContains string   `json:"deny_prompt_contains"`
	DenyReason         string   `json:"deny_reason"`
	DenyTools          []string `json:"deny_tools"`
	DenyToolReason     string   `json:"deny_tool_reason"`
	AllowTools         []string `json:"allow_tools"`
	PostContext        string   `json:"post_context"`
	StopReason         string   `json:"stop_reason"`
	StopMarker         string   `json:"stop_marker"`
}

func TestPortableHookHelperProcess(t *testing.T) {
	if os.Getenv("PLUGIN_ROOT") == "" {
		return
	}
	data, err := os.ReadFile(filepath.Join(os.Getenv("PLUGIN_ROOT"), "hooks-behavior.json"))
	if err != nil {
		return
	}
	var behavior portableHookBehavior
	if err := json.Unmarshal(data, &behavior); err != nil {
		os.Exit(2)
	}
	var input map[string]any
	if err := json.NewDecoder(os.Stdin).Decode(&input); err != nil {
		os.Exit(3)
	}
	event, _ := input["hook_event_name"].(string)
	if behavior.LogPath != "" {
		if line, err := json.Marshal(input); err == nil {
			if file, openErr := os.OpenFile(
				behavior.LogPath,
				os.O_CREATE|os.O_APPEND|os.O_WRONLY,
				0o600,
			); openErr == nil {
				_, _ = file.Write(append(line, '\n'))
				_ = file.Close()
			}
		}
	}
	output := map[string]any{}
	switch event {
	case plugins.HookEventSessionStart:
		if behavior.SessionContext != "" {
			output["additional_context"] = behavior.SessionContext
		}
	case plugins.HookEventUserPromptSubmit:
		prompt, _ := input["prompt"].(string)
		if behavior.DenyPromptContains != "" && strings.Contains(prompt, behavior.DenyPromptContains) {
			output["decision"] = "deny"
			output["reason"] = behavior.DenyReason
		} else if behavior.PromptContext != "" {
			output["additional_context"] = behavior.PromptContext
		}
	case plugins.HookEventPreToolUse:
		name, _ := input["tool_name"].(string)
		if slices.Contains(behavior.DenyTools, name) {
			output["decision"] = "deny"
			output["reason"] = behavior.DenyToolReason
		} else if slices.Contains(behavior.AllowTools, name) {
			output["decision"] = "allow"
		}
	case plugins.HookEventPostToolUse:
		if behavior.PostContext != "" {
			output["additional_context"] = behavior.PostContext
		}
	case plugins.HookEventStop:
		if behavior.StopReason != "" {
			marker := behavior.StopMarker
			if marker == "" {
				marker = filepath.Join(os.Getenv("PLUGIN_DATA"), "stop-marker")
			}
			if _, err := os.Stat(marker); os.IsNotExist(err) {
				_ = os.WriteFile(marker, []byte("1"), 0o600)
				output["decision"] = "continue"
				output["reason"] = behavior.StopReason
			}
		}
	}
	if len(output) > 0 {
		_ = json.NewEncoder(os.Stdout).Encode(output)
	}
	os.Exit(0)
}

func copyTestBinary(t *testing.T, destination string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.Open(executable)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	target, err := os.OpenFile(destination, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(target, source); err != nil {
		_ = target.Close()
		t.Fatal(err)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}
}

func writePortableHookPlugin(
	t *testing.T,
	root string,
	behavior portableHookBehavior,
	events []string,
) {
	t.Helper()
	writeJSONFile := func(relative string, value any) {
		t.Helper()
		full := filepath.Join(root, relative)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeJSONFile("plugin.json", map[string]any{
		"$schema": plugins.ManifestSchema,
		"name":    "hook-plugin",
	})
	writeJSONFile("hooks-behavior.json", behavior)
	hooks := map[string]any{}
	for _, event := range events {
		hooks[event] = []any{
			map[string]any{
				"command": "./hook-helper",
				"args":    []string{"-test.run=^TestPortableHookHelperProcess$"},
			},
		}
	}
	writeJSONFile("hooks.json", map[string]any{
		"$schema": plugins.HooksSchema,
		"hooks":   hooks,
	})
	copyTestBinary(t, filepath.Join(root, "hook-helper"))
}

func newPortableHookTestLoop(
	t *testing.T,
	provider providers.LLMProvider,
	root string,
) (*AgentLoop, *config.Config, func()) {
	t.Helper()
	workspace := t.TempDir()
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         workspace,
				ModelName:         "test-model",
				MaxTokens:         4096,
				MaxToolIterations: 10,
			},
		},
		Plugins: config.PluginsConfig{
			Enabled:       true,
			Directories:   []string{filepath.Join(workspace, "none")},
			DataDir:       t.TempDir(),
			InitTimeoutMS: 2000,
			StartupWaitMS: 3000,
			Entries: map[string]config.PluginEntryConfig{
				"hook-plugin": {Enabled: true, Path: root},
			},
		},
	}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	return al, cfg, func() {
		al.Close()
	}
}

func readPortableHookLog(t *testing.T, path string) []map[string]any {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	var entries []map[string]any
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var entry map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			t.Fatalf("invalid log line %q: %v", scanner.Text(), err)
		}
		entries = append(entries, entry)
	}
	return entries
}

func countPortableEvents(entries []map[string]any, event string) int {
	count := 0
	for _, entry := range entries {
		if entry["hook_event_name"] == event {
			count++
		}
	}
	return count
}

type portableHookProvider struct {
	mu       sync.Mutex
	calls    int
	messages [][]providers.Message
}

func (p *portableHookProvider) Chat(
	_ context.Context,
	messages []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	p.messages = append(p.messages, append([]providers.Message(nil), messages...))
	switch p.calls {
	case 1:
		return &providers.LLMResponse{
			ToolCalls: []providers.ToolCall{{
				ID:        "call-1",
				Name:      "portable_record",
				Arguments: map[string]any{"text": "original"},
			}},
		}, nil
	case 2:
		return &providers.LLMResponse{Content: "first final"}, nil
	case 3:
		return &providers.LLMResponse{Content: "second final"}, nil
	default:
		return &providers.LLMResponse{Content: "subsequent final"}, nil
	}
}

func (p *portableHookProvider) GetDefaultModel() string { return "portable-hook-provider" }

type portableRecordingTool struct {
	mu              sync.Mutex
	calls           []map[string]any
	responseHandled bool
}

func (t *portableRecordingTool) Name() string        { return "portable_record" }
func (t *portableRecordingTool) Description() string { return "record a call" }
func (t *portableRecordingTool) Parameters() map[string]any {
	return map[string]any{
		"type":       "object",
		"properties": map[string]any{"text": map[string]any{"type": "string"}},
		"required":   []string{"text"},
	}
}

func (t *portableRecordingTool) Execute(_ context.Context, args map[string]any) *toolshared.ToolResult {
	t.mu.Lock()
	t.calls = append(t.calls, args)
	t.mu.Unlock()
	text, _ := args["text"].(string)
	result := toolshared.SilentResult("recorded:" + text)
	result.ResponseHandled = t.responseHandled
	return result
}

func TestPortableHooksLifecycle(t *testing.T) {
	root := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "hooks.log")
	stopMarker := filepath.Join(t.TempDir(), "stop-once")
	writePortableHookPlugin(t, root, portableHookBehavior{
		LogPath:        logPath,
		SessionContext: "SESSION_CONTEXT",
		PromptContext:  "PROMPT_CONTEXT",
		PostContext:    "POST_CONTEXT",
		StopReason:     "STOP_REASON",
		StopMarker:     stopMarker,
	}, []string{
		plugins.HookEventSessionStart,
		plugins.HookEventUserPromptSubmit,
		plugins.HookEventPreToolUse,
		plugins.HookEventPostToolUse,
		plugins.HookEventStop,
	})
	provider := &portableHookProvider{}
	al, _, cleanup := newPortableHookTestLoop(t, provider, root)
	defer cleanup()
	tool := &portableRecordingTool{}
	al.RegisterTool(tool)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	al.waitPlugins(ctx)
	if statuses := al.PluginStatuses(); len(statuses) != 1 || statuses[0].State != plugins.Ready {
		t.Fatalf("statuses = %+v", statuses)
	}

	response, err := al.ProcessDirect(ctx, "hello", "portable-session")
	if err != nil {
		t.Fatal(err)
	}
	if response != "second final" {
		t.Fatalf("response = %q, want second final", response)
	}
	if provider.calls != 3 {
		t.Fatalf("provider calls = %d, want 3", provider.calls)
	}
	if len(tool.calls) != 1 || tool.calls[0]["text"] != "original" {
		t.Fatalf("tool calls = %+v", tool.calls)
	}
	firstRequest := provider.messages[0]
	if len(firstRequest) == 0 {
		t.Fatal("first request has no messages")
	}
	lastUser := firstRequest[len(firstRequest)-1]
	if !strings.Contains(lastUser.Content, "hello") ||
		!strings.Contains(lastUser.Content, "SESSION_CONTEXT") ||
		!strings.Contains(lastUser.Content, "PROMPT_CONTEXT") {
		t.Fatalf("first request user message = %q", lastUser.Content)
	}
	secondRequestHasPost := false
	for _, message := range provider.messages[1] {
		if strings.Contains(message.Content, "POST_CONTEXT") {
			secondRequestHasPost = true
		}
	}
	if !secondRequestHasPost {
		t.Fatalf("second request missing PostToolUse context: %+v", provider.messages[1])
	}
	thirdRequestHasContinuation := false
	thirdRequestHasAssistant := false
	for _, message := range provider.messages[2] {
		if strings.Contains(message.Content, "STOP_REASON") {
			thirdRequestHasContinuation = true
		}
		if message.Role == "assistant" && message.Content == "first final" {
			thirdRequestHasAssistant = true
		}
	}
	if !thirdRequestHasContinuation || !thirdRequestHasAssistant {
		t.Fatalf(
			"third request continuation=%v assistant=%v messages=%+v",
			thirdRequestHasContinuation,
			thirdRequestHasAssistant,
			provider.messages[2],
		)
	}

	entries := readPortableHookLog(t, logPath)
	for event, want := range map[string]int{
		plugins.HookEventSessionStart:     1,
		plugins.HookEventUserPromptSubmit: 1,
		plugins.HookEventPreToolUse:       1,
		plugins.HookEventPostToolUse:      1,
		plugins.HookEventStop:             2,
	} {
		if got := countPortableEvents(entries, event); got != want {
			t.Fatalf("%s events = %d, want %d (log=%+v)", event, got, want, entries)
		}
	}
	var stops []map[string]any
	for _, entry := range entries {
		switch entry["hook_event_name"] {
		case plugins.HookEventPreToolUse:
			if entry["tool_name"] != "portable_record" || entry["tool_use_id"] != "call-1" {
				t.Fatalf("PreToolUse input = %+v", entry)
			}
			input, _ := entry["tool_input"].(map[string]any)
			if input["text"] != "original" {
				t.Fatalf("PreToolUse tool_input = %+v", entry["tool_input"])
			}
		case plugins.HookEventPostToolUse:
			result, _ := entry["tool_result"].(string)
			if !strings.Contains(result, "original") {
				t.Fatalf("PostToolUse tool_result = %q", result)
			}
		case plugins.HookEventStop:
			stops = append(stops, entry)
		case plugins.HookEventSessionStart:
			if sessionID, _ := entry["session_id"].(string); sessionID == "" {
				t.Fatalf("SessionStart session_id = %v", entry["session_id"])
			}
			if cwd, _ := entry["cwd"].(string); !filepath.IsAbs(cwd) {
				t.Fatalf("SessionStart cwd = %v, want absolute", entry["cwd"])
			}
		}
	}
	if len(stops) != 2 || stops[0]["continuation_active"] != false ||
		stops[1]["continuation_active"] != true {
		t.Fatalf("Stop inputs = %+v", stops)
	}
	if sessions := countPortableEvents(entries, plugins.HookEventSessionStart); sessions != 1 {
		t.Fatalf("SessionStart count = %d", sessions)
	}

	// A second request in the same session must not run SessionStart again.
	if _, err := al.ProcessDirect(ctx, "again", "portable-session"); err != nil {
		t.Fatal(err)
	}
	entries = readPortableHookLog(t, logPath)
	if got := countPortableEvents(entries, plugins.HookEventSessionStart); got != 1 {
		t.Fatalf("SessionStart ran again on resumed session: %d", got)
	}
	if got := countPortableEvents(entries, plugins.HookEventUserPromptSubmit); got != 2 {
		t.Fatalf("UserPromptSubmit events = %d, want 2", got)
	}
}

func TestPortableHooksSessionStartOnlyForNewSessionIdentity(t *testing.T) {
	root := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "hooks.log")
	writePortableHookPlugin(t, root, portableHookBehavior{
		LogPath:        logPath,
		SessionContext: "SESSION_CONTEXT",
	}, []string{plugins.HookEventSessionStart})

	provider := &portableHookProvider{}
	al, cfg, cleanup := newPortableHookTestLoop(t, provider, root)
	al.RegisterTool(&portableRecordingTool{})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	al.waitPlugins(ctx)

	agent := al.GetRegistry().GetDefaultAgent()
	metaStore, ok := agent.Sessions.(session.MetadataAwareSessionStore)
	if !ok {
		t.Fatal("default agent session store is not metadata aware")
	}
	existingKey := session.BuildOpaqueSessionKey("existing-empty")
	metaStore.EnsureSessionMetadata(existingKey, &session.SessionScope{
		Version: session.ScopeVersionV1,
		AgentID: "main",
	}, nil)
	if _, err := al.ProcessDirect(ctx, "first", existingKey); err != nil {
		t.Fatal(err)
	}
	if got := countPortableEvents(readPortableHookLog(t, logPath), plugins.HookEventSessionStart); got != 0 {
		t.Fatalf("SessionStart ran for existing empty session: %d", got)
	}
	cleanup()

	// Simulate a process restart with the same persistent workspace: a fresh
	// session key qualifies, while reopening an existing session does not.
	freshKey := session.BuildOpaqueSessionKey("fresh-session")
	provider2 := &portableHookProvider{}
	al2 := NewAgentLoop(cfg, bus.NewMessageBus(), provider2)
	al2.RegisterTool(&portableRecordingTool{})
	ctx2, cancel2 := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel2()
	al2.waitPlugins(ctx2)
	if _, err := al2.ProcessDirect(ctx2, "fresh", freshKey); err != nil {
		t.Fatal(err)
	}
	if got := countPortableEvents(readPortableHookLog(t, logPath), plugins.HookEventSessionStart); got != 1 {
		t.Fatalf("SessionStart count for fresh session = %d, want 1", got)
	}
	al2.Close()

	provider3 := &portableHookProvider{}
	al3 := NewAgentLoop(cfg, bus.NewMessageBus(), provider3)
	defer al3.Close()
	al3.RegisterTool(&portableRecordingTool{})
	al3.waitPlugins(ctx2)
	if _, err := al3.ProcessDirect(ctx2, "resume", freshKey); err != nil {
		t.Fatal(err)
	}
	if got := countPortableEvents(readPortableHookLog(t, logPath), plugins.HookEventSessionStart); got != 1 {
		t.Fatalf("SessionStart reran after restart on resumed session: %d", got)
	}
}

func TestPortableHooksStopAtToolDeliveryBoundary(t *testing.T) {
	root := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "hooks.log")
	stopMarker := filepath.Join(t.TempDir(), "stop-once")
	writePortableHookPlugin(t, root, portableHookBehavior{
		LogPath:    logPath,
		StopReason: "STOP_AFTER_DELIVERY",
		StopMarker: stopMarker,
	}, []string{plugins.HookEventStop})
	provider := &portableHookProvider{}
	al, _, cleanup := newPortableHookTestLoop(t, provider, root)
	defer cleanup()
	al.RegisterTool(&portableRecordingTool{responseHandled: true})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	al.waitPlugins(ctx)

	response, err := al.ProcessDirect(ctx, "deliver", "portable-delivery-session")
	if err != nil {
		t.Fatal(err)
	}
	if response != "first final" {
		t.Fatalf("response = %q, want first final", response)
	}
	if provider.calls != 2 {
		t.Fatalf("provider calls = %d, want 2", provider.calls)
	}
	continued := false
	for _, message := range provider.messages[1] {
		if strings.Contains(message.Content, "STOP_AFTER_DELIVERY") {
			continued = true
		}
	}
	if !continued {
		t.Fatalf("continuation reason missing from second request: %+v", provider.messages[1])
	}
	entries := readPortableHookLog(t, logPath)
	if got := countPortableEvents(entries, plugins.HookEventStop); got != 2 {
		t.Fatalf("Stop events = %d, want 2 (log=%+v)", got, entries)
	}
}

func TestPortableHooksUserPromptSubmitHeartbeat(t *testing.T) {
	root := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "hooks.log")
	writePortableHookPlugin(t, root, portableHookBehavior{
		LogPath:            logPath,
		PromptContext:      "HEARTBEAT_CONTEXT",
		DenyPromptContains: "blocked",
		DenyReason:         "heartbeat blocked",
	}, []string{plugins.HookEventUserPromptSubmit})
	provider := &portableHookProvider{}
	al, _, cleanup := newPortableHookTestLoop(t, provider, root)
	defer cleanup()
	al.RegisterTool(&portableRecordingTool{})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	al.waitPlugins(ctx)

	response, err := al.ProcessHeartbeat(ctx, "blocked tick", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if response != "heartbeat blocked" || provider.calls != 0 {
		t.Fatalf("response = %q provider calls = %d", response, provider.calls)
	}

	if _, err := al.ProcessHeartbeat(ctx, "allowed tick", "", ""); err != nil {
		t.Fatal(err)
	}
	if provider.calls == 0 {
		t.Fatal("allowed heartbeat was not processed")
	}
	foundContext := false
	for _, message := range provider.messages[0] {
		if strings.Contains(message.Content, "HEARTBEAT_CONTEXT") {
			foundContext = true
		}
	}
	if !foundContext {
		t.Fatalf("heartbeat request missing hook context: %+v", provider.messages[0])
	}
	entries := readPortableHookLog(t, logPath)
	if got := countPortableEvents(entries, plugins.HookEventUserPromptSubmit); got != 2 {
		t.Fatalf("UserPromptSubmit events = %d, want 2", got)
	}
}

func TestPortableHooksUserPromptAndToolDeny(t *testing.T) {
	root := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "hooks.log")
	writePortableHookPlugin(t, root, portableHookBehavior{
		LogPath:            logPath,
		DenyPromptContains: "forbidden",
		DenyReason:         "prompt blocked",
		DenyTools:          []string{"portable_record"},
		DenyToolReason:     "tool blocked",
	}, []string{
		plugins.HookEventUserPromptSubmit,
		plugins.HookEventPreToolUse,
		plugins.HookEventPostToolUse,
	})
	provider := &portableHookProvider{}
	al, _, cleanup := newPortableHookTestLoop(t, provider, root)
	defer cleanup()
	tool := &portableRecordingTool{}
	al.RegisterTool(tool)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	al.waitPlugins(ctx)

	response, err := al.ProcessDirect(ctx, "forbidden request", "deny-session")
	if err != nil {
		t.Fatal(err)
	}
	if response != "prompt blocked" {
		t.Fatalf("denied prompt response = %q", response)
	}
	if provider.calls != 0 {
		t.Fatalf("provider called for denied prompt: %d", provider.calls)
	}

	response, err = al.ProcessDirect(ctx, "allowed request", "deny-session")
	if err != nil {
		t.Fatal(err)
	}
	if response != "first final" {
		t.Fatalf("response = %q", response)
	}
	if len(tool.calls) != 0 {
		t.Fatalf("denied tool executed: %+v", tool.calls)
	}
	if provider.calls != 2 {
		t.Fatalf("provider calls = %d, want 2", provider.calls)
	}
	entry := provider.messages[1]
	foundReason := false
	for _, message := range entry {
		if strings.Contains(message.Content, "tool blocked") {
			foundReason = true
		}
	}
	if !foundReason {
		t.Fatalf("tool denial reason not delivered to model: %+v", entry)
	}
	entries := readPortableHookLog(t, logPath)
	if got := countPortableEvents(entries, plugins.HookEventPreToolUse); got != 1 {
		t.Fatalf("PreToolUse events = %d", got)
	}
	if got := countPortableEvents(entries, plugins.HookEventPostToolUse); got != 0 {
		t.Fatalf("PostToolUse ran for denied call: %d", got)
	}
}

func TestPortableHookOutputValidation(t *testing.T) {
	for _, test := range []struct {
		event  string
		output string
		valid  bool
	}{
		{plugins.HookEventSessionStart, `{"additional_context":"ok"}`, true},
		{plugins.HookEventSessionStart, `{}`, false},
		{plugins.HookEventSessionStart, `{"additional_context":"ok","extra":true}`, false},
		{plugins.HookEventUserPromptSubmit, `{"decision":"deny","reason":"no"}`, true},
		{plugins.HookEventUserPromptSubmit, `{"decision":"deny"}`, false},
		{plugins.HookEventUserPromptSubmit, `{"additional_context":"x"}`, true},
		{plugins.HookEventPreToolUse, `{"decision":"allow"}`, true},
		{plugins.HookEventPreToolUse, `{"decision":"allow","reason":"x"}`, false},
		{plugins.HookEventPreToolUse, `{"decision":"deny","reason":"x"}`, true},
		{plugins.HookEventPreToolUse, `{"decision":"maybe"}`, false},
		{plugins.HookEventPostToolUse, `{"additional_context":"x"}`, true},
		{plugins.HookEventStop, `{"decision":"continue","reason":"again"}`, true},
		{plugins.HookEventStop, `{"decision":"continue"}`, false},
	} {
		var obj map[string]any
		if err := json.Unmarshal([]byte(test.output), &obj); err != nil {
			t.Fatal(err)
		}
		err := validatePortableHookOutput(test.event, obj)
		if (err == nil) != test.valid {
			t.Errorf("%s %s: err=%v, want valid=%v", test.event, test.output, err, test.valid)
		}
	}
}

func TestPortableHookInvocationFailuresAreIgnored(t *testing.T) {
	root := t.TempDir()
	// A handler that exits nonzero and one that emits invalid JSON must not
	// prevent a healthy sibling from contributing context.
	writeScript := func(name, body string) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	bad := writeScript("bad.sh", "#!/bin/sh\nexit 7\n")
	invalid := writeScript("invalid.sh", "#!/bin/sh\necho not-json\n")
	good := writeScript("good.sh", "#!/bin/sh\necho '{\"additional_context\":\"healthy\"}'\n")
	handler := func(command string) plugins.PortableHook {
		return plugins.PortableHook{
			PluginID: "p",
			Event:    plugins.HookEventSessionStart,
			Command:  command,
			Dir:      root,
			Env:      []string{"PATH=" + os.Getenv("PATH")},
		}
	}
	outputs := invokePortableHandlers(
		context.Background(),
		nil,
		[]plugins.PortableHook{handler(bad), handler(invalid), handler(good)},
		map[string]any{"hook_event_name": plugins.HookEventSessionStart, "session_id": "s", "cwd": root},
	)
	if len(outputs) != 1 || outputs[0]["additional_context"] != "healthy" {
		t.Fatalf("outputs = %+v", outputs)
	}
}

func TestPortableHookStopLimit(t *testing.T) {
	// Each Stop returns continue; the runtime must stop honoring after its
	// finite continuation limit instead of looping forever.
	root := t.TempDir()
	script := filepath.Join(root, "always.sh")
	if err := os.WriteFile(
		script,
		[]byte("#!/bin/sh\necho '{\"decision\":\"continue\",\"reason\":\"again\"}'\n"),
		0o700,
	); err != nil {
		t.Fatal(err)
	}
	runtime := newPortableHookRuntime()
	runtime.setPlugin("p", nil, []plugins.PortableHook{{
		PluginID: "p",
		Event:    plugins.HookEventStop,
		Command:  script,
		Dir:      root,
		Env:      []string{"PATH=" + os.Getenv("PATH")},
	}})
	al, _, cleanup := newPortableHookTestLoop(t, &portableHookProvider{}, root)
	defer cleanup()
	al.plugins.mu.Lock()
	al.plugins.portable = runtime
	al.plugins.mu.Unlock()
	ts := &turnState{
		agent:      al.registry.GetDefaultAgent(),
		agentID:    "test",
		sessionKey: "s",
		workspace:  root,
		opts:       processOptions{NoHistory: true},
	}
	exec := &turnExecution{}
	for i := 0; i < maxPortableStopContinues; i++ {
		exec.stopEligible = true
		if !al.applyPortableStop(context.Background(), context.Background(), ts, exec, false) {
			t.Fatalf("continuation %d was not honored", i)
		}
	}
	exec.stopEligible = true
	if al.applyPortableStop(context.Background(), context.Background(), ts, exec, false) {
		t.Fatal("continuation limit was not enforced")
	}
	if exec.continuationCount != maxPortableStopContinues {
		t.Fatalf("continuationCount = %d", exec.continuationCount)
	}
}
