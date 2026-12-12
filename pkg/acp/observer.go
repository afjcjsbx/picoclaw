//go:build acp

package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/sipeed/picoclaw/pkg/agent"
	"github.com/sipeed/picoclaw/pkg/bus"
	runtimeevents "github.com/sipeed/picoclaw/pkg/events"
	fstools "github.com/sipeed/picoclaw/pkg/tools/fs"
	"github.com/sipeed/picoclaw/pkg/utils"
)

const (
	maxToolPayloadBytes = 64 << 10
	// maxDiffSnapshotBytes bounds the before/after file reads used to build an
	// ACP diff. Files above it fall back to a plain text tool result.
	maxDiffSnapshotBytes = 64 << 10
)

func (r *Runtime) OnText(ctx context.Context, sessionID, turnID, content string) error {
	state := r.sessionByID(sessionID)
	if state == nil {
		return nil
	}
	turn, emit := r.outputTurn(state, turnID)
	if !emit {
		return nil
	}
	messageID := uuid.NewString()
	if turn != nil {
		turn.mu.Lock()
		if turn.textMessageID == "" {
			turn.textMessageID = messageID
		}
		messageID = turn.textMessageID
		turn.text += content
		turn.mu.Unlock()
	}
	return r.emitMessageChunk(ctx, sessionID, "agent_message_chunk", messageID, content)
}

func (r *Runtime) OnThought(ctx context.Context, sessionID, turnID, content string) error {
	state := r.sessionByID(sessionID)
	if state == nil {
		return nil
	}
	turn, emit := r.outputTurn(state, turnID)
	if !emit {
		return nil
	}
	messageID := uuid.NewString()
	if turn != nil {
		turn.mu.Lock()
		if turn.thoughtID == "" {
			turn.thoughtID = messageID
		}
		messageID = turn.thoughtID
		turn.thought += content
		turn.mu.Unlock()
	}
	return r.emitMessageChunk(ctx, sessionID, "agent_thought_chunk", messageID, content)
}

func (r *Runtime) OnToolCalls(ctx context.Context, sessionID, turnID, rawCalls string) error {
	state := r.sessionByID(sessionID)
	if state == nil {
		return nil
	}
	turn, emit := r.outputTurn(state, turnID)
	if !emit {
		return nil
	}
	var calls []utils.VisibleToolCall
	if err := json.Unmarshal([]byte(rawCalls), &calls); err != nil {
		return fmt.Errorf("decode tool calls: %w", err)
	}
	for _, call := range calls {
		name := ""
		argsJSON := strings.TrimSpace(call.Input)
		if call.Function != nil {
			name = strings.TrimSpace(call.Function.Name)
			if argsJSON == "" {
				argsJSON = strings.TrimSpace(call.Function.Arguments)
			}
		}
		if name == "" {
			continue
		}
		toolCallID := strings.TrimSpace(call.ID)
		if toolCallID == "" {
			toolCallID = uuid.NewString()
		}
		turn.rememberToolCall(toolCallID, r.newToolCallInfo(name, argsJSON))
		update := ToolCallUpdate{
			ToolCallID: toolCallID,
			Title:      toolTitle(name, argsJSON),
			Name:       name,
			Kind:       toolKind(name),
			Status:     "pending",
			RawInput:   sanitizedToolValue(argsJSON),
		}
		if err := r.peer.Notify("session/update", SessionNotification{
			SessionID: sessionID,
			Update: map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    update.ToolCallID,
				"title":         update.Title,
				"name":          update.Name,
				"kind":          update.Kind,
				"status":        update.Status,
				"rawInput":      update.RawInput,
			},
		}); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) OnToolResult(ctx context.Context, sessionID, turnID, toolCallID, output string, isError bool) error {
	state := r.sessionByID(sessionID)
	if state == nil || strings.TrimSpace(toolCallID) == "" {
		return nil
	}
	turn, emit := r.outputTurn(state, turnID)
	if !emit {
		return nil
	}
	content := boundedRedactedText(output, maxToolPayloadBytes)
	status := "completed"
	if isError {
		status = "failed"
	}
	update := map[string]any{
		"sessionUpdate": "tool_call_update",
		"toolCallId":    toolCallID,
		"status":        status,
		"rawOutput":     content,
	}
	if diff := r.toolResultDiff(turn, toolCallID, output, isError); diff != nil {
		update["content"] = []ToolCallContent{*diff}
	} else {
		update["content"] = []ToolCallContent{TextToolContent(content)}
	}
	return r.peer.Notify("session/update", SessionNotification{
		SessionID: sessionID,
		Update:    update,
	})
}

// newToolCallInfo snapshots the target file of a write/edit tool before the
// tool runs, so the result can be sent as an ACP diff content block. It returns
// nil for tools that do not modify a file or when the path cannot be inspected
// safely.
func (r *Runtime) newToolCallInfo(name, argsJSON string) *acpToolCallInfo {
	if !isDiffableFileTool(name) {
		return nil
	}
	var args map[string]any
	if json.Unmarshal([]byte(argsJSON), &args) != nil {
		return nil
	}
	path, _ := args["path"].(string)
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	info := &acpToolCallInfo{name: name, path: filepath.ToSlash(path)}
	abs, ok := r.workspaceFilePath(path)
	if !ok {
		return info
	}
	before, ok := readTextFileSnapshot(abs)
	if !ok {
		return info
	}
	info.before = before
	info.diffable = true
	return info
}

// toolResultDiff turns a completed file write/edit into the ACP diff content
// block Paseo and other clients render as a file diff. It reads the file after
// the tool ran; the before snapshot was taken when the tool call was issued.
func (r *Runtime) toolResultDiff(
	turn *acpTurn,
	toolCallID, output string,
	isError bool,
) *ToolCallContent {
	if turn == nil {
		return nil
	}
	info := turn.takeToolCall(toolCallID)
	if info == nil || isError || !info.diffable {
		return nil
	}
	abs, ok := r.workspaceFilePath(info.path)
	if !ok {
		return nil
	}
	after, ok := readTextFileSnapshot(abs)
	if !ok {
		return nil
	}
	before := info.before
	if before == after && createdByWriteResult(info.name, output) {
		// The before snapshot can race with a fast write. For a successful
		// create the correct baseline is empty, even if both reads already see
		// the new content.
		before = ""
	}
	if before == after {
		return nil
	}
	return &ToolCallContent{
		Type:    "diff",
		Path:    info.path,
		OldText: fstools.RedactSecrets(before),
		NewText: fstools.RedactSecrets(after),
	}
}

// createdByWriteResult reports whether output is a successful write_file result
// whose action was "created". It lets the diff use an empty baseline when the
// before snapshot raced with the write.
func createdByWriteResult(name, output string) bool {
	if strings.ToLower(strings.TrimSpace(name)) != "write_file" {
		return false
	}
	var result struct {
		Action string `json:"action"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(output)), &result) != nil {
		return false
	}
	return strings.EqualFold(result.Action, "created")
}

func isDiffableFileTool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "write_file", "edit_file", "append_file":
		return true
	default:
		return false
	}
}

// workspaceFilePath resolves a tool path and rejects anything outside the ACP
// workspace, including paths reached through a symlink. A missing final path is
// allowed when its parent resolves inside the workspace, which covers new files.
func (r *Runtime) workspaceFilePath(path string) (string, bool) {
	if r == nil || strings.TrimSpace(path) == "" {
		return "", false
	}
	workspace, err := filepath.EvalSymlinks(r.workspace)
	if err != nil {
		return "", false
	}
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(workspace, abs)
	}
	abs = filepath.Clean(abs)

	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		if !os.IsNotExist(err) {
			return "", false
		}
		parent, parentErr := filepath.EvalSymlinks(filepath.Dir(abs))
		if parentErr != nil {
			return "", false
		}
		resolved = filepath.Join(parent, filepath.Base(abs))
	}

	rel, err := filepath.Rel(workspace, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return resolved, true
}

// readTextFileSnapshot reads a bounded text file for a diff. A missing file is
// a valid empty snapshot; directories, oversized files, binaries, and read
// failures are not.
func readTextFileSnapshot(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", true
		}
		return "", false
	}
	if !info.Mode().IsRegular() || info.Size() > maxDiffSnapshotBytes {
		return "", false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return "", false
	}
	return string(data), true
}

func (r *Runtime) OnFinal(ctx context.Context, sessionID, turnID, content string, msg bus.OutboundMessage) error {
	state := r.sessionByID(sessionID)
	if state == nil {
		return nil
	}
	turn, emit := r.outputTurn(state, turnID)
	if !emit {
		return nil
	}

	if turn != nil {
		turn.mu.Lock()
		emittedText := turn.text
		messageID := turn.textMessageID
		turn.mu.Unlock()
		// The streamer emits its final delta before OnFinal, so the accumulated
		// text already ends with the final content in streaming mode. Clients
		// append chunks, so re-emitting the whole answer would duplicate it.
		if content != "" && !strings.HasSuffix(emittedText, content) {
			if messageID == "" {
				messageID = uuid.NewString()
			}
			if err := r.emitMessageChunk(ctx, sessionID, "agent_message_chunk", messageID, content); err != nil {
				return err
			}
		}
		if err := r.emitUsage(ctx, state, msg); err != nil {
			return err
		}
		turn.finish(turn.completionStopReason(), nil)
		return nil
	}

	if content != "" {
		if err := r.emitMessageChunk(ctx, sessionID, "agent_message_chunk", uuid.NewString(), content); err != nil {
			return err
		}
	}
	return r.emitUsage(ctx, state, msg)
}

func (r *Runtime) emitMessageChunk(ctx context.Context, sessionID, kind, messageID, content string) error {
	if content == "" {
		return nil
	}
	return r.peer.Notify("session/update", SessionNotification{
		SessionID: sessionID,
		Update: map[string]any{
			"sessionUpdate": kind,
			"messageId":     messageID,
			"content":       TextContent(content),
		},
	})
}

func (r *Runtime) emitUsage(ctx context.Context, state *acpSession, msg bus.OutboundMessage) error {
	if msg.ContextUsage == nil || msg.ContextUsage.TotalTokens <= 0 {
		return nil
	}
	used := int64(msg.ContextUsage.UsedTokens)
	if used == 0 && msg.Usage != nil {
		used = int64(msg.Usage.ContextTokens)
	}
	cost := 0.0
	if msg.Usage != nil {
		cost = msg.Usage.CostUSD
	}
	state.mu.Lock()
	state.cumulativeCost += cost
	cumulative := state.cumulativeCost
	state.mu.Unlock()
	update := UsageUpdate{Used: used, Size: int64(msg.ContextUsage.TotalTokens)}
	if cumulative > 0 {
		update.Cost = &Cost{Amount: cumulative, Currency: "USD"}
	}
	return r.peer.Notify("session/update", SessionNotification{
		SessionID: state.id,
		Update: map[string]any{
			"sessionUpdate": "usage_update",
			"used":          update.Used,
			"size":          update.Size,
			"cost":          update.Cost,
		},
	})
}

func (r *Runtime) handleTurnEnd(_ context.Context, event runtimeevents.Event) error {
	state := r.sessionByKey(event.Scope.SessionKey)
	if state == nil {
		return nil
	}
	turn := state.activeTurn()
	if turn == nil {
		return nil
	}
	if event.Kind == runtimeevents.KindAgentLLMResponse {
		var finishReason string
		switch payload := event.Payload.(type) {
		case agent.LLMResponsePayload:
			finishReason = payload.FinishReason
		case *agent.LLMResponsePayload:
			if payload != nil {
				finishReason = payload.FinishReason
			}
		}
		turn.mu.Lock()
		turn.finishReason = finishReason
		turn.mu.Unlock()
		return nil
	}
	var status agent.TurnEndStatus
	switch payload := event.Payload.(type) {
	case agent.TurnEndPayload:
		status = payload.Status
	case *agent.TurnEndPayload:
		if payload != nil {
			status = payload.Status
		}
	}
	switch status {
	case agent.TurnEndStatusAborted:
		turn.canceled.Store(true)
		turn.finish(StopReasonCancelled, nil)
	case agent.TurnEndStatusError:
		turn.finish("", fmt.Errorf("agent turn failed"))
	}
	return nil
}

func (r *Runtime) outputTurn(state *acpSession, turnID string) (*acpTurn, bool) {
	active := state.activeTurn()
	if active != nil && (turnID == "" || active.id == turnID) {
		return active, true
	}
	if turnID != "" && state.isCancelledTurn(turnID) {
		return nil, false
	}
	return nil, true
}

func toolTitle(name, argsJSON string) string {
	var args map[string]any
	if json.Unmarshal([]byte(argsJSON), &args) == nil {
		for _, key := range []string{"command", "path", "file_path", "query", "url"} {
			if value, ok := args[key].(string); ok && strings.TrimSpace(value) != "" {
				return name + ": " + boundedRedactedText(value, 240)
			}
		}
	}
	return name
}

func toolKind(name string) string {
	switch strings.ToLower(name) {
	case "exec", "shell":
		return "execute"
	case "read_file", "list_files", "read_file_lines":
		return "read"
	case "search_files", "glob", "grep":
		return "search"
	case "write_file", "edit_file", "apply_patch":
		return "edit"
	case "delete_file":
		return "delete"
	case "move_file", "rename_file":
		return "move"
	case "web_search", "web_fetch", "browser":
		return "fetch"
	case "todo":
		return "think"
	default:
		return "other"
	}
}

func sanitizedToolValue(raw string) any {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		value = raw
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	redacted := fstools.RedactSecrets(string(payload))
	if len(redacted) <= maxToolPayloadBytes {
		var result any
		if json.Unmarshal([]byte(redacted), &result) == nil {
			return result
		}
		return redacted
	}
	return redacted[:maxToolPayloadBytes]
}

func boundedRedactedText(text string, limit int) string {
	redacted := fstools.RedactSecrets(text)
	if len(redacted) <= limit {
		return redacted
	}
	return redacted[:limit] + "\n[truncated]"
}
