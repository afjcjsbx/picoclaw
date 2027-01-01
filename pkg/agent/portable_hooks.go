//go:build !no_mcp

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/isolation"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/plugins"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/security"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

const (
	portableHookDefaultTimeout = 5 * time.Second
	maxPortableHookStdout      = 4 << 20
	maxPortableHookStderr      = 64 << 10
	maxPortableStopContinues   = 8
)

type portablePluginHooks struct {
	agents []string
	hooks  []plugins.PortableHook
}

type portableHookRuntime struct {
	mu      sync.RWMutex
	plugins map[string]portablePluginHooks
	started map[string]struct{}
}

func newPortableHookRuntime() *portableHookRuntime {
	return &portableHookRuntime{
		plugins: map[string]portablePluginHooks{},
		started: map[string]struct{}{},
	}
}

func (r *portableHookRuntime) setPlugin(pluginID string, agents []string, hooks []plugins.PortableHook) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(hooks) == 0 {
		delete(r.plugins, pluginID)
		return
	}
	r.plugins[pluginID] = portablePluginHooks{
		agents: append([]string(nil), agents...),
		hooks:  append([]plugins.PortableHook(nil), hooks...),
	}
}

func (r *portableHookRuntime) clearPlugins() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.plugins = map[string]portablePluginHooks{}
	r.mu.Unlock()
}

func (r *portableHookRuntime) markSessionStarted(sessionID string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.started[sessionID]; exists {
		return false
	}
	r.started[sessionID] = struct{}{}
	return true
}

func portableAgentAllowed(agents []string, agentID string) bool {
	if agents == nil {
		return true
	}
	for _, allowed := range agents {
		if allowed == agentID {
			return true
		}
	}
	return false
}

func (r *portableHookRuntime) handlers(event, agentID string) []plugins.PortableHook {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := make([]string, 0, len(r.plugins))
	for id := range r.plugins {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var result []plugins.PortableHook
	for _, id := range ids {
		plugin := r.plugins[id]
		if !portableAgentAllowed(plugin.agents, agentID) {
			continue
		}
		for _, hook := range plugin.hooks {
			if hook.Event == event {
				result = append(result, hook)
			}
		}
	}
	return result
}

// portableRuntime returns the per-loop portable hook runtime, lazily creating
// it on first use. It returns nil only when there is no AgentLoop.
func (al *AgentLoop) portableRuntime() *portableHookRuntime {
	if al == nil {
		return nil
	}
	al.plugins.mu.Lock()
	defer al.plugins.mu.Unlock()
	return al.portableRuntimeLocked()
}

func portableHookTimeout(cfg *config.Config) time.Duration {
	if cfg != nil && cfg.Hooks.Defaults.InterceptorTimeoutMS > 0 {
		return time.Duration(cfg.Hooks.Defaults.InterceptorTimeoutMS) * time.Millisecond
	}
	return portableHookDefaultTimeout
}

type limitedHookBuffer struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func (w *limitedHookBuffer) Write(p []byte) (int, error) {
	if w.buf.Len() < w.limit {
		remaining := w.limit - w.buf.Len()
		if len(p) <= remaining {
			_, _ = w.buf.Write(p)
		} else {
			_, _ = w.buf.Write(p[:remaining])
			w.overflow = true
		}
	} else if len(p) > 0 {
		w.overflow = true
	}
	return len(p), nil
}

func (w *limitedHookBuffer) Bytes() []byte { return w.buf.Bytes() }

func invokePortableHandlers(
	ctx context.Context,
	cfg *config.Config,
	handlers []plugins.PortableHook,
	input map[string]any,
) []map[string]any {
	if len(handlers) == 0 {
		return nil
	}
	payload, err := json.Marshal(input)
	if err != nil {
		logger.WarnCF("plugins", "Failed to encode portable hook input", map[string]any{"error": err.Error()})
		return nil
	}
	var outputs []map[string]any
	for _, handler := range handlers {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		output, err := invokePortableHandler(ctx, cfg, handler, payload)
		if err != nil {
			logger.WarnCF("plugins", "Portable hook handler failed", map[string]any{
				"plugin": handler.PluginID,
				"event":  handler.Event,
				"index":  handler.Index,
				"error":  err.Error(),
			})
			continue
		}
		if output != nil {
			outputs = append(outputs, output)
		}
	}
	return outputs
}

func invokePortableHandler(
	parent context.Context,
	cfg *config.Config,
	handler plugins.PortableHook,
	input []byte,
) (map[string]any, error) {
	if parent == nil {
		parent = context.Background()
	}
	timeout := portableHookTimeout(cfg)
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	cmd := exec.Command(handler.Command, handler.Args...)
	cmd.Dir = handler.Dir
	cmd.Env = append([]string(nil), handler.Env...)
	cmd.Stdin = bytes.NewReader(append(append([]byte(nil), input...), '\n'))
	stdout := &limitedHookBuffer{limit: maxPortableHookStdout}
	stderr := &limitedHookBuffer{limit: maxPortableHookStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := isolation.Start(cmd); err != nil {
		return nil, fmt.Errorf("start handler: %w", err)
	}
	done := make(chan error, 1)
	go func() {
		waitErr := cmd.Wait()
		isolation.Release(cmd)
		done <- waitErr
	}()
	select {
	case waitErr := <-done:
		if waitErr != nil {
			detail := strings.TrimSpace(string(stderr.Bytes()))
			if detail != "" {
				return nil, fmt.Errorf("%w: %s", waitErr, detail)
			}
			return nil, waitErr
		}
	case <-ctx.Done():
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-done
		return nil, ctx.Err()
	}
	if stdout.overflow {
		return nil, fmt.Errorf("stdout exceeded %d bytes", maxPortableHookStdout)
	}
	trimmed := bytes.TrimSpace(stdout.Bytes())
	if len(trimmed) == 0 {
		return nil, nil
	}
	if !utf8.Valid(trimmed) {
		return nil, fmt.Errorf("output is not valid UTF-8")
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var raw any
	if err := decoder.Decode(&raw); err != nil {
		return nil, fmt.Errorf("invalid JSON output: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("output must contain exactly one JSON object")
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("output must be a JSON object")
	}
	if err := validatePortableHookOutput(handler.Event, obj); err != nil {
		return nil, err
	}
	return obj, nil
}

func validatePortableHookOutput(event string, obj map[string]any) error {
	switch event {
	case plugins.HookEventSessionStart, plugins.HookEventPostToolUse:
		if err := portableOnlyKeys(obj, "additional_context"); err != nil {
			return err
		}
		_, err := portableNonEmptyString(obj, "additional_context")
		return err
	case plugins.HookEventUserPromptSubmit:
		if _, ok := obj["additional_context"]; ok {
			if err := portableOnlyKeys(obj, "additional_context"); err != nil {
				return err
			}
			_, err := portableNonEmptyString(obj, "additional_context")
			return err
		}
		if err := portableOnlyKeys(obj, "decision", "reason"); err != nil {
			return err
		}
		if obj["decision"] != "deny" {
			return fmt.Errorf("user prompt output decision must be \"deny\"")
		}
		_, err := portableNonEmptyString(obj, "reason")
		return err
	case plugins.HookEventPreToolUse:
		decision, _ := obj["decision"].(string)
		switch decision {
		case "allow":
			return portableOnlyKeys(obj, "decision")
		case "deny":
			if err := portableOnlyKeys(obj, "decision", "reason"); err != nil {
				return err
			}
			_, err := portableNonEmptyString(obj, "reason")
			return err
		default:
			return fmt.Errorf("pre-tool output decision must be \"allow\" or \"deny\"")
		}
	case plugins.HookEventStop:
		if err := portableOnlyKeys(obj, "decision", "reason"); err != nil {
			return err
		}
		if obj["decision"] != "continue" {
			return fmt.Errorf("stop output decision must be \"continue\"")
		}
		_, err := portableNonEmptyString(obj, "reason")
		return err
	default:
		return fmt.Errorf("unsupported hook event %q", event)
	}
}

func portableOnlyKeys(obj map[string]any, allowed ...string) error {
	for key := range obj {
		found := false
		for _, candidate := range allowed {
			if key == candidate {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("unexpected output field %q", key)
		}
	}
	return nil
}

func portableNonEmptyString(obj map[string]any, key string) (string, error) {
	value, ok := obj[key].(string)
	if !ok || value == "" {
		return "", fmt.Errorf("%s must be a nonempty string", key)
	}
	return value, nil
}

func portableWorkingDirectory(ts *turnState) string {
	cwd := ""
	if ts != nil {
		cwd = ts.workspace
	}
	return normalizePortableCWD(cwd)
}

func portableRootTurn(ts *turnState) *turnState {
	root := ts
	for root != nil && root.parentTurnState != nil {
		root = root.parentTurnState
	}
	if root == nil {
		return ts
	}
	return root
}

func portableSessionID(ts *turnState) string {
	root := portableRootTurn(ts)
	if root == nil {
		return "session"
	}
	if strings.TrimSpace(root.sessionKey) != "" {
		return root.sessionKey
	}
	if strings.TrimSpace(root.turnID) != "" {
		return root.turnID
	}
	return "session"
}

func portableCommonInput(ts *turnState, event string) map[string]any {
	return map[string]any{
		"hook_event_name": event,
		"session_id":      portableSessionID(ts),
		"cwd":             portableWorkingDirectory(ts),
	}
}

func portableNonNilInput(args map[string]any) map[string]any {
	if args == nil {
		return map[string]any{}
	}
	return args
}

func portableToolForTurn(ts *turnState, name string) any {
	if ts == nil || ts.agent == nil || ts.agent.Tools == nil {
		return nil
	}
	tool, _ := ts.agent.Tools.Get(name)
	if tool == nil {
		return nil
	}
	return tool
}

func portableCallID(callID, toolName string) string {
	if callID != "" {
		return callID
	}
	if toolName != "" {
		return "call-" + toolName
	}
	return "call"
}

func (al *AgentLoop) portableUserPromptSubmit(
	ctx context.Context,
	agentID, sessionID, cwd, prompt string,
) (string, []string) {
	runtime := al.portableRuntime()
	if runtime == nil {
		return "", nil
	}
	handlers := runtime.handlers(plugins.HookEventUserPromptSubmit, agentID)
	if len(handlers) == 0 {
		return "", nil
	}
	if strings.TrimSpace(sessionID) == "" {
		sessionID = "session"
	}
	cwd = normalizePortableCWD(cwd)
	input := map[string]any{
		"hook_event_name": plugins.HookEventUserPromptSubmit,
		"session_id":      sessionID,
		"cwd":             cwd,
		"prompt":          prompt,
	}
	outputs := invokePortableHandlers(ctx, al.GetConfig(), handlers, input)
	var contexts, denials []string
	for _, output := range outputs {
		if value, ok := output["additional_context"].(string); ok {
			contexts = append(contexts, value)
		}
		if output["decision"] == "deny" {
			if value, ok := output["reason"].(string); ok {
				denials = append(denials, value)
			}
		}
	}
	if len(denials) > 0 {
		return strings.Join(denials, "\n"), nil
	}
	return "", contexts
}

func normalizePortableCWD(cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		cwd = "."
	}
	if !filepath.IsAbs(cwd) {
		if absolute, err := filepath.Abs(cwd); err == nil {
			return absolute
		}
	}
	return cwd
}

func (al *AgentLoop) preparePortableTurnContext(
	ctx context.Context,
	ts *turnState,
	exec *turnExecution,
) {
	if ts == nil || exec == nil {
		return
	}
	cfg := al.GetConfig()
	var contexts []string
	if len(ts.opts.HookContext) > 0 {
		contexts = append(contexts, ts.opts.HookContext...)
	}
	if ts.parentTurnState == nil && ts.opts.portableNewSession &&
		(!ts.opts.NoHistory || len(ts.opts.SeedHistory) > 0) {
		runtime := al.portableRuntime()
		if runtime != nil {
			sessionID := portableSessionID(ts)
			if runtime.markSessionStarted(sessionID) {
				handlers := runtime.handlers(plugins.HookEventSessionStart, ts.agentID)
				if len(handlers) > 0 {
					input := portableCommonInput(ts, plugins.HookEventSessionStart)
					for _, output := range invokePortableHandlers(ctx, cfg, handlers, input) {
						if value, ok := output["additional_context"].(string); ok {
							contexts = append(contexts, value)
						}
					}
				}
			}
		}
	}
	for _, content := range contexts {
		injectPortableContext(cfg, exec, content)
	}
}

func injectPortableContext(cfg *config.Config, exec *turnExecution, content string) {
	if exec == nil || strings.TrimSpace(content) == "" {
		return
	}
	wrapped := wrapHookContext(cfg, content, security.SourcePluginHook)
	last := lastUserMessageIndex(exec.messages)
	if last >= 0 {
		exec.messages[last].Content += "\n\n" + wrapped
		return
	}
	exec.messages = append(exec.messages, providers.Message{Role: "user", Content: wrapped})
}

func (al *AgentLoop) portablePreToolUse(
	ctx context.Context,
	ts *turnState,
	callID, toolName string,
	toolInput map[string]any,
) (string, string) {
	runtime := al.portableRuntime()
	if runtime == nil {
		return "", ""
	}
	agentID := ""
	if ts != nil {
		agentID = ts.agentID
	}
	handlers := runtime.handlers(plugins.HookEventPreToolUse, agentID)
	if len(handlers) == 0 {
		return "", ""
	}
	input := portableCommonInput(ts, plugins.HookEventPreToolUse)
	input["tool_use_id"] = portableCallID(callID, toolName)
	input["tool_name"] = toolName
	input["tool_input"] = portableNonNilInput(toolInput)
	if tool := portableToolForTurn(ts, toolName); tool != nil {
		if profile, ok := toolshared.ToolProfileInput(tool, toolInput); ok {
			input["tool_profile"] = profile
		}
	}
	outputs := invokePortableHandlers(ctx, al.GetConfig(), handlers, input)
	allow := false
	var reasons []string
	for _, output := range outputs {
		switch output["decision"] {
		case "allow":
			allow = true
		case "deny":
			if reason, ok := output["reason"].(string); ok {
				reasons = append(reasons, reason)
			}
		}
	}
	if len(reasons) > 0 {
		return "deny", strings.Join(reasons, "\n")
	}
	if allow {
		return "allow", ""
	}
	return "", ""
}

func (al *AgentLoop) portablePostToolUse(
	ctx context.Context,
	ts *turnState,
	callID, toolName string,
	toolInput map[string]any,
	result *toolshared.ToolResult,
) []string {
	runtime := al.portableRuntime()
	if runtime == nil {
		return nil
	}
	agentID := ""
	if ts != nil {
		agentID = ts.agentID
	}
	handlers := runtime.handlers(plugins.HookEventPostToolUse, agentID)
	if len(handlers) == 0 {
		return nil
	}
	input := portableCommonInput(ts, plugins.HookEventPostToolUse)
	input["tool_use_id"] = portableCallID(callID, toolName)
	input["tool_name"] = toolName
	input["tool_input"] = portableNonNilInput(toolInput)
	toolResult := ""
	if result != nil {
		toolResult = result.ContentForLLM()
	}
	input["tool_result"] = toolResult
	if tool := portableToolForTurn(ts, toolName); tool != nil {
		if profile, ok := toolshared.ToolProfileForResult(tool, toolInput, result); ok {
			input["tool_profile"] = profile
		}
	}
	var contexts []string
	for _, output := range invokePortableHandlers(ctx, al.GetConfig(), handlers, input) {
		if value, ok := output["additional_context"].(string); ok {
			contexts = append(contexts, value)
		}
	}
	return contexts
}

func (al *AgentLoop) applyPortableStop(
	ctx context.Context,
	turnCtx context.Context,
	ts *turnState,
	exec *turnExecution,
) bool {
	return al.applyPortableStopAfterResponse(ctx, turnCtx, ts, exec, false)
}

// applyPortableStopAfterResponse runs the portable Stop hook at a normal
// foreground response boundary. assistantPersisted skips persisting the
// response again when an earlier terminal tool-delivery path already stored it.
func (al *AgentLoop) applyPortableStopAfterResponse(
	ctx context.Context,
	turnCtx context.Context,
	ts *turnState,
	exec *turnExecution,
	assistantPersisted bool,
) bool {
	if ts == nil || exec == nil || ts.parentTurnState != nil || !exec.stopEligible ||
		exec.gracefulTerminal || exec.abortedByHook || exec.abortedByHardAbort {
		return false
	}
	exec.stopEligible = false
	if exec.continuationCount >= maxPortableStopContinues {
		return false
	}
	runtime := al.portableRuntime()
	if runtime == nil {
		return false
	}
	handlers := runtime.handlers(plugins.HookEventStop, ts.agentID)
	if len(handlers) == 0 {
		return false
	}
	input := portableCommonInput(ts, plugins.HookEventStop)
	input["continuation_active"] = exec.continuationActive
	var reasons []string
	for _, output := range invokePortableHandlers(ctx, al.GetConfig(), handlers, input) {
		if output["decision"] != "continue" {
			continue
		}
		if reason, ok := output["reason"].(string); ok {
			reasons = append(reasons, reason)
		}
	}
	if len(reasons) == 0 {
		return false
	}
	assistantMsg := providers.Message{
		Role:             "assistant",
		Content:          exec.finalContent,
		ModelName:        exec.llmModelName,
		ReasoningContent: responseReasoningContent(exec.response),
		Usage:            ts.GetTurnUsage(),
	}
	exec.messages = append(exec.messages, assistantMsg)
	if !ts.opts.NoHistory && !assistantPersisted {
		warnSessionStoreError(
			ts.sessionKey,
			"add full message",
			ts.agent.Sessions.AddFullMessage(turnCtx, ts.sessionKey, assistantMsg),
		)
		ts.recordPersistedMessage(assistantMsg)
		ts.ingestMessage(turnCtx, al, assistantMsg)
	}
	cfg := al.GetConfig()
	continuation := wrapHookContext(
		cfg,
		"Hook requested continuation:\n"+strings.Join(reasons, "\n"),
		security.SourcePluginHook,
	)
	exec.pendingMessages = append(exec.pendingMessages, providers.Message{
		Role:    "user",
		Content: continuation,
	})
	exec.continuationActive = true
	exec.continuationCount++
	exec.finalContent = ""
	return true
}
