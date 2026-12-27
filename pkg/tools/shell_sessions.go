package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
	"github.com/afjcjsbx/picoclaw/pkg/tools/shellguard"
)

// sessionResponse fills the fields every action reports for a session. Callers
// add the action-specific output, offsets and notes on top.
func sessionResponse(sessionID string, session *ProcessSession) toolshared.ExecResponse {
	artifactPath, artifactCapped := session.SpillInfo()
	resp := toolshared.ExecResponse{
		SessionID:      sessionID,
		Status:         session.GetStatus(),
		ExitCode:       sessionExitCode(session),
		TotalBytes:     session.TotalBytes(),
		DroppedBytes:   session.DroppedBytes(),
		ArtifactPath:   artifactPath,
		ArtifactCapped: artifactCapped,
	}
	if resp.Status == "interrupted" {
		resp.Note = interruptedSessionNote
	}
	return resp
}

// interruptedSessionNote explains a session restored after a PicoClaw
// restart. The process is not attached to the new gateway, so its exit status
// is unknown even though the session is terminal.
const interruptedSessionNote = "PicoClaw restarted while this session was running. " +
	"Its exit status is unknown and the process is not attached to this gateway; " +
	"the session output up to the restart is still available."

// interruptedSessionError is returned by actions that need a live process.
func interruptedSessionError(session *ProcessSession) string {
	return fmt.Sprintf(
		"session %s was interrupted by a PicoClaw restart; the process is not attached to this gateway "+
			"and cannot be controlled through this session. The recorded PID is %d.",
		session.ID, session.PID,
	)
}

// sessionEndedMessage explains why an action cannot run on a terminal session.
func sessionEndedMessage(session *ProcessSession) string {
	if session.IsInterrupted() {
		return interruptedSessionError(session)
	}
	return fmt.Sprintf("process already exited with code %d", session.GetExitCode())
}

// jsonResult serializes one tool response, keeping the error mapping in one
// place. forUser is empty for model-only responses.
func jsonResult(resp toolshared.ExecResponse, forUser string) *toolshared.ToolResult {
	data, err := json.Marshal(resp)
	if err != nil {
		return toolshared.ErrorResult(err.Error())
	}
	return &toolshared.ToolResult{ForLLM: string(data), ForUser: forUser, IsError: false}
}

func (t *ExecTool) executeList(ctx context.Context) *toolshared.ToolResult {
	sessions := t.sessionManager.ListForCaller(
		toolshared.ToolAgentID(ctx),
		toolshared.ToolChannel(ctx),
		toolshared.ToolChatID(ctx),
	)
	return jsonResult(
		toolshared.ExecResponse{Sessions: sessions},
		fmt.Sprintf("%d tracked sessions", len(sessions)),
	)
}

// sessionIDArg extracts the required sessionId argument.
func sessionIDArg(args map[string]any) (string, *toolshared.ToolResult) {
	sessionID, ok := args["sessionId"].(string)
	if !ok {
		return "", toolshared.ErrorResult("sessionId is required")
	}
	return sessionID, nil
}

// guardSessionInput applies the command guard to input written into a session.
// A background or PTY session may be an interactive shell, so write and
// send-keys must not bypass the deny patterns and risk checks enforced for
// action=run. Control-only input such as Enter has no command text and passes.
func (t *ExecTool) guardSessionInput(ctx context.Context, input string) *toolshared.ToolResult {
	command := strings.TrimSpace(input)
	if command == "" {
		return nil
	}
	cwd := t.workingDir
	if cwd == "" {
		if wd, err := os.Getwd(); err == nil {
			cwd = wd
		}
	}
	if guardErr := t.guardCommandWithAnalysis(command, cwd, shellguard.Analyze(command)); guardErr != nil {
		return t.blockedResult(ctx, command, guardErr.Error())
	}
	return nil
}

// lookupSession resolves a session while enforcing the caller's ownership.
// Internal channels can access every session; remote callers only sessions
// created by the same agent/channel/chat.
func (t *ExecTool) lookupSession(ctx context.Context, sessionID string) (*ProcessSession, *toolshared.ToolResult) {
	session, err := t.sessionManager.GetForCaller(
		sessionID,
		toolshared.ToolAgentID(ctx),
		toolshared.ToolChannel(ctx),
		toolshared.ToolChatID(ctx),
	)
	if err != nil {
		if errors.Is(err, ErrSessionNotFound) {
			return nil, sessionLostResult(sessionID)
		}
		return nil, toolshared.ErrorResult(err.Error())
	}
	return session, nil
}

// sessionLostResult reports a session ID that the current process cannot
// resolve. The state is explicitly unknown: a missing session is not proof
// that the process exited successfully, so the result tells the model not to
// infer completion or start a replacement command on its own. ForUser carries
// the same warning to the conversation even when the model ignores the tool
// error.
func sessionLostResult(sessionID string) *toolshared.ToolResult {
	resp := toolshared.ExecResponse{
		SessionID: sessionID,
		Status:    "unknown",
		Reason:    "session_lost",
		Note: "The session is no longer tracked in this PicoClaw process. " +
			"This is not evidence that the process finished successfully: its exit status is unknown. " +
			"Do not start a replacement command automatically. " +
			"Check whether the process is still running, inspect its output or artifacts, and report the uncertainty to the user.",
	}
	data, err := json.Marshal(resp)
	if err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("session not found: %s", sessionID))
	}
	result := toolshared.ErrorResult(fmt.Sprintf("session not found: %s\n%s", sessionID, data))
	result.ForUser = fmt.Sprintf(
		"Background exec session %s is no longer tracked after a PicoClaw restart or retention expiry. "+
			"Its outcome is unknown, so the command was not restarted automatically.",
		sessionID,
	)
	return result
}

// getSession resolves the sessionId argument to a live session. Actions that
// validate other arguments before the lookup call sessionIDArg and
// lookupSession separately to keep their error order.
func (t *ExecTool) getSession(
	ctx context.Context,
	args map[string]any,
) (string, *ProcessSession, *toolshared.ToolResult) {
	sessionID, errResult := sessionIDArg(args)
	if errResult != nil {
		return "", nil, errResult
	}
	session, errResult := t.lookupSession(ctx, sessionID)
	return sessionID, session, errResult
}

func (t *ExecTool) executePoll(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	sessionID, session, errResult := t.getSession(ctx, args)
	if errResult != nil {
		return errResult
	}

	resp := sessionResponse(sessionID, session)
	resp.Output = session.Tail(sessionOutputChars)
	if !session.IsDone() && session.noteCheck() >= idleCheckLimit {
		resp.Note = pollIdleNote
		if session.StartNotify() || session.NotifyEnabled() {
			resp.Note += " " + autoNotifyNote
		}
	}
	return jsonResult(resp, "")
}

const (
	// idleCheckLimit is how many consecutive poll/wait calls on a silent running
	// session it takes to tell the model to stop checking.
	idleCheckLimit = 2
	pollIdleNote   = "Still running with no new output since your last checks. poll returns " +
		"immediately, so repeating it will not help: use action=wait (with timeout) to block " +
		"until it exits, or do other work."
	waitIdleNote = "No new output after repeated waits. If that is not expected, read the " +
		"output or kill the session instead of waiting again."
	// defaultWaitMax caps one wait when no exec timeout is configured.
	defaultWaitMax = 60 * time.Second
	// sessionOutputChars bounds the output tail in completion notices and in
	// poll, wait and kill responses.
	sessionOutputChars = 1000

	steeredWaitNote = "Wait released early: a new user message is queued. " +
		"The process is still running; this is not an error."

	notifyEnabledNote = "You will be notified with the output when this session exits, and resumed then. " +
		"Do not poll or wait: keep working on something else, or end your turn if nothing else is pending."
	autoNotifyNote = "A completion notification is enabled; the result will arrive as a follow-up message."

	// timeoutBackgroundGuidance is appended to a timed-out foreground result.
	// A server, daemon, or watch process should be a tracked background session
	// instead of a foreground call that blocks until the timeout kills it.
	timeoutBackgroundGuidance = "If this is a server, daemon, or watch process, re-run it with background=true " +
		"and use the returned sessionId with wait, poll, read, or kill instead of blocking a foreground call."
)

// executeWait blocks until the session exits, the timeout elapses, or ctx is
// canceled. A wait that times out is not a failure: the response says so, since
// models otherwise misread it and re-issue the same call.
func (t *ExecTool) executeWait(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	sessionID, errResult := sessionIDArg(args)
	if errResult != nil {
		return errResult
	}

	maxWait := t.timeout
	if maxWait <= 0 {
		maxWait = defaultWaitMax
	}
	window, clampNote := maxWait, ""
	if value, provided, valid := numberArg(args, "timeout", 1); provided {
		if !valid {
			return toolshared.ErrorResult("timeout must be a positive integer number of seconds")
		}
		if requested := time.Duration(value) * time.Second; requested <= maxWait {
			window = requested
		} else {
			clampNote = fmt.Sprintf("Requested wait of %ds was clamped to the configured limit of %ds. ",
				int64(value), int64(maxWait/time.Second))
		}
	}

	session, errResult := t.lookupSession(ctx, sessionID)
	if errResult != nil {
		return errResult
	}

	session.beginWait()
	delivered := false
	defer func() { session.endWait(delivered) }()

	// Block on the session's done channel instead of polling IsDone: a wait
	// must not wake up every 100ms on a low-power host. Ctx cancellation, the
	// wait window or a queued user message releases a running command; the
	// command itself keeps running.
	deadline := time.NewTimer(window)
	defer deadline.Stop()
	steered := false
	select {
	case <-session.Done():
	case <-ctx.Done():
		return toolshared.ErrorResult(fmt.Sprintf("wait interrupted: %v", ctx.Err()))
	case <-toolshared.SteerSignal(ctx):
		steered = true
	case <-deadline.C:
	}

	resp := sessionResponse(sessionID, session)
	switch {
	case session.IsDone():
		resp.Output = session.Read()
		delivered = true
	case steered:
		resp.Output = session.Tail(sessionOutputChars)
		resp.Note = steeredWaitNote
	default:
		resp.Output = session.Tail(sessionOutputChars)
		resp.Note = clampNote + fmt.Sprintf(
			"Wait window of %ds elapsed. The process is still running; this is not an error.",
			int64(window/time.Second))
		if session.noteCheck() >= idleCheckLimit {
			resp.Note += " " + waitIdleNote
			if session.StartNotify() || session.NotifyEnabled() {
				resp.Note += " " + autoNotifyNote
			}
		}
	}
	return jsonResult(resp, "")
}

func (t *ExecTool) executeRead(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	sessionID, session, errResult := t.getSession(ctx, args)
	if errResult != nil {
		return errResult
	}

	offset := int64(0)
	offsetProvided := false
	if value, provided, valid := numberArg(args, "offset", 0); provided {
		if !valid {
			return toolshared.ErrorResult("offset must be a non-negative integer number of bytes")
		}
		offset = int64(value)
		offsetProvided = true
	}

	limit := int64(t.maxOutputChars)
	if limit <= 0 {
		limit = config.DefaultExecMaxOutputChars
	}
	if value, provided, valid := numberArg(args, "limit", 1); provided {
		if !valid {
			return toolshared.ErrorResult("limit must be a positive integer number of bytes")
		}
		limit = int64(value)
	}
	if !offsetProvided {
		if total := session.TotalBytes(); total > limit {
			offset = total - limit
		}
	}

	page := session.ReadRange(offset, limit)
	resp := sessionResponse(sessionID, session)
	resp.Output = page.Text
	resp.TotalBytes = page.TotalBytes
	resp.Offset = page.Offset
	resp.NextOffset = page.NextOffset
	resp.HasMore = page.HasMore
	resp.DroppedBytes = page.DroppedBytes
	resp.SkippedBytes = page.SkippedBytes
	if page.SkippedBytes > 0 {
		note := fmt.Sprintf(
			"Requested offset %d predates the retained output window; skipped %d bytes, starting at byte %d.",
			offset, page.SkippedBytes, page.Offset,
		)
		if resp.ArtifactPath != "" {
			note += " The full output is saved at " + resp.ArtifactPath + "."
		}
		resp.Note = withNote(resp.Note, note)
	}
	return jsonResult(resp, "")
}

func (t *ExecTool) executeWrite(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	sessionID, errResult := sessionIDArg(args)
	if errResult != nil {
		return errResult
	}

	data, ok := args["data"].(string)
	if !ok {
		return toolshared.ErrorResult("data is required")
	}

	session, errResult := t.lookupSession(ctx, sessionID)
	if errResult != nil {
		return errResult
	}

	if session.IsDone() {
		return toolshared.ErrorResult(sessionEndedMessage(session))
	}

	if guardResult := t.guardSessionInput(ctx, data); guardResult != nil {
		return guardResult
	}

	if err := session.Write(data); err != nil {
		if errors.Is(err, ErrSessionDone) {
			return toolshared.ErrorResult(fmt.Sprintf("process already exited with code %d", session.GetExitCode()))
		}
		return toolshared.ErrorResult(fmt.Sprintf("failed to write to session: %v", err))
	}

	return jsonResult(toolshared.ExecResponse{
		SessionID: sessionID,
		Status:    session.GetStatus(),
	}, "")
}

func (t *ExecTool) executeKill(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	sessionID, session, errResult := t.getSession(ctx, args)
	if errResult != nil {
		return errResult
	}

	if session.IsDone() {
		return toolshared.ErrorResult(sessionEndedMessage(session))
	}

	if err := session.Kill(); err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("failed to kill session: %v", err))
	}

	resp := sessionResponse(sessionID, session)
	resp.Output = session.Tail(sessionOutputChars)
	return jsonResult(resp, fmt.Sprintf("Session %s killed; output retained for 30 minutes", sessionID))
}

// keyMap maps key names to their escape sequences.
var keyMap = map[string]string{
	"enter":     "\r",
	"return":    "\r",
	"tab":       "\t",
	"escape":    "\x1b",
	"esc":       "\x1b",
	"space":     " ",
	"backspace": "\x7f",
	"bspace":    "\x7f",
	"up":        "\x1b[A",
	"down":      "\x1b[B",
	"right":     "\x1b[C",
	"left":      "\x1b[D",
	"home":      "\x1b[1~",
	"end":       "\x1b[4~",
	"pageup":    "\x1b[5~",
	"pagedown":  "\x1b[6~",
	"pgup":      "\x1b[5~",
	"pgdn":      "\x1b[6~",
	"insert":    "\x1b[2~",
	"ic":        "\x1b[2~",
	"delete":    "\x1b[3~",
	"del":       "\x1b[3~",
	"dc":        "\x1b[3~",
	"btab":      "\x1b[Z",
	"f1":        "\x1bOP",
	"f2":        "\x1bOQ",
	"f3":        "\x1bOR",
	"f4":        "\x1bOS",
	"f5":        "\x1b[15~",
	"f6":        "\x1b[17~",
	"f7":        "\x1b[18~",
	"f8":        "\x1b[19~",
	"f9":        "\x1b[20~",
	"f10":       "\x1b[21~",
	"f11":       "\x1b[23~",
	"f12":       "\x1b[24~",
}

// ss3KeysMap maps key names to SS3 escape sequences
var ss3KeysMap = map[string]string{
	"up":    "\x1bOA",
	"down":  "\x1bOB",
	"right": "\x1bOC",
	"left":  "\x1bOD",
	"home":  "\x1bOH",
	"end":   "\x1bOF",
}

func detectPtyKeyMode(raw string) PtyKeyMode {
	const SMKX = "\x1b[?1h"
	const RMKX = "\x1b[?1l"

	lastSmkx := strings.LastIndex(raw, SMKX)
	lastRmkx := strings.LastIndex(raw, RMKX)

	if lastSmkx == -1 && lastRmkx == -1 {
		return PtyKeyModeNotFound
	}

	if lastSmkx > lastRmkx {
		return PtyKeyModeSS3
	}
	return PtyKeyModeCSI
}

// encodeKeyToken encodes a single key token into its escape sequence.
// Supports:
//   - Named keys: "enter", "tab", "up", "ctrl-c", "alt-x", etc.
//   - Ctrl modifier: "ctrl-c" or "c-c" (sends Ctrl+char)
//   - Alt modifier: "alt-x" or "m-x" (sends ESC+char)
func encodeKeyToken(token string, ptyKeyMode PtyKeyMode) (string, error) {
	token = strings.ToLower(strings.TrimSpace(token))
	if token == "" {
		return "", nil
	}

	// Handle ctrl-X format (c-x)
	if strings.HasPrefix(token, "c-") {
		char := token[2]
		if char >= 'a' && char <= 'z' {
			return string(rune(char) & 0x1f), nil // ctrl-a through ctrl-z
		}
		return "", fmt.Errorf("invalid ctrl key: %s", token)
	}

	// Handle ctrl-X format (ctrl-x)
	if strings.HasPrefix(token, "ctrl-") {
		char := token[5]
		if char >= 'a' && char <= 'z' {
			return string(rune(char) & 0x1f), nil
		}
		return "", fmt.Errorf("invalid ctrl key: %s", token)
	}

	// Handle alt-X format (m-x or alt-x)
	if strings.HasPrefix(token, "m-") || strings.HasPrefix(token, "alt-") {
		var char string
		if strings.HasPrefix(token, "m-") {
			char = token[2:]
		} else {
			char = token[4:]
		}
		if len(char) == 1 {
			return "\x1b" + char, nil
		}
		return "", fmt.Errorf("invalid alt key: %s", token)
	}

	// Handle shift modifier for special keys (shift-up, shift-down, etc.)
	if strings.HasPrefix(token, "s-") || strings.HasPrefix(token, "shift-") {
		var key string
		if strings.HasPrefix(token, "s-") {
			key = token[2:]
		} else {
			key = token[6:]
		}
		// Apply shift modifier: for single-char keys, return uppercase
		if seq, ok := keyMap[key]; ok {
			// For escape sequences, we can't easily add shift
			// For single-char keys (letters), return uppercase
			if len(seq) == 1 {
				return strings.ToUpper(seq), nil
			}
			return seq, nil
		}
		return "", fmt.Errorf("unknown key with shift: %s", key)
	}

	if ptyKeyMode == PtyKeyModeSS3 {
		if seq, ok := ss3KeysMap[token]; ok {
			return seq, nil
		}
	}

	if seq, ok := keyMap[token]; ok {
		return seq, nil
	}

	return "", fmt.Errorf("unknown key: %s (use write action for text input)", token)
}

// encodeKeySequence encodes a slice of key tokens into a single string.
func encodeKeySequence(tokens []string, ptyKeyMode PtyKeyMode) (string, error) {
	var result string
	for _, token := range tokens {
		seq, err := encodeKeyToken(token, ptyKeyMode)
		if err != nil {
			return "", err
		}
		result += seq
	}
	return result, nil
}

func (t *ExecTool) executeSendKeys(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	sessionID, errResult := sessionIDArg(args)
	if errResult != nil {
		return errResult
	}

	keysStr, ok := args["keys"].(string)
	if !ok {
		return toolshared.ErrorResult("keys must be a string")
	}

	if keysStr == "" {
		return toolshared.ErrorResult("keys cannot be empty")
	}

	// Parse comma-separated key names
	keyNames := strings.Split(keysStr, ",")
	var keys []string
	for _, k := range keyNames {
		k = strings.TrimSpace(k)
		if k != "" {
			keys = append(keys, k)
		}
	}

	if len(keys) == 0 {
		return toolshared.ErrorResult("keys cannot be empty")
	}

	session, errResult := t.lookupSession(ctx, sessionID)
	if errResult != nil {
		return errResult
	}

	ptyKeyMode := session.GetPtyKeyMode()

	data, err := encodeKeySequence(keys, ptyKeyMode)
	if err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("invalid key: %v", err))
	}

	if session.IsDone() {
		return toolshared.ErrorResult(sessionEndedMessage(session))
	}

	if guardResult := t.guardSessionInput(ctx, data); guardResult != nil {
		return guardResult
	}

	if err = session.Write(data); err != nil {
		if errors.Is(err, ErrSessionDone) {
			return toolshared.ErrorResult(fmt.Sprintf("process already exited with code %d", session.GetExitCode()))
		}
		return toolshared.ErrorResult(fmt.Sprintf("failed to send keys: %v", err))
	}

	resp := toolshared.ExecResponse{
		SessionID: sessionID,
		Status:    "running",
		Output:    fmt.Sprintf("Sent keys: %v", keys),
	}
	return jsonResult(resp, "")
}
