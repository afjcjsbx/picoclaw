package tools

import (
	"fmt"
	"math"
	"runtime"
	"strings"
	"time"
)

func (t *ExecTool) Name() string {
	return "exec"
}

// execDescription only depends on runtime.GOOS, so build it once instead of on every call.
var execDescription = buildExecDescription()

// execFileToolsHint is appended to the exec tool description when every native
// file tool it names is registered in the same registry. It stays conditional
// so shell-only sessions (and restricted profiles) are not told to use tools
// they do not have.
const execFileToolsHint = " Do not use exec to read, search or edit text files " +
	"(cat, head, tail, sed -n, grep, find, sed -i, echo >, heredocs): " +
	"use read_file, search_files, edit_file and write_file instead."

func (t *ExecTool) Description() string {
	return execDescription
}

func buildExecDescription() string {
	return execDescriptionFor(runtime.GOOS)
}

// execDescriptionFor renders the description for one OS. Windows gets its own
// wording because PowerShell has no && and no trailing-& backgrounding, so
// teaching those forms would send the model into rejected commands.
func execDescriptionFor(goos string) string {
	osName := goos
	shell := "sh"
	sessionGuidance := "Use `pty=true` for interactive programs. Trailing `&` implies background. " +
		"Never detach untracked processes via `nohup`, `setsid` or `disown`."
	chainGuidance := "chain dependent ones with `&&`."
	if goos == "windows" {
		shell = "PowerShell"
		sessionGuidance = "PTY mode is not supported on Windows. Do not start untracked background processes."
		chainGuidance = "PowerShell has no `&&`, so use `cmd1; if ($?) { cmd2 }`."
	} else if goos == "darwin" {
		osName = "macOS"
	}

	capSeconds := int64(maxForegroundTimeout / time.Second)
	return strings.Join([]string{
		fmt.Sprintf("Executes shell commands (PicoClaw safety guards). OS: %s; shell: %s.", osName, shell),
		"",
		"Each foreground call starts a fresh shell in the remembered cwd (use `cwd`, not `cd`). Prefer `list_dir`/`search_files`/`read_file`/`edit_file`/`write_file`/`delete_file` over shell equivalents. Env is sanitized to safe allowlisted vars; set extras inline (`FOO=bar cmd`).",
		"",
		"Result: `[exec]` metadata (exitCode, timedOut, truncated, durationMs, error), then stdout/stderr with ANSI stripped. Null exitCode = signal termination; 128+N may also signal (137=SIGKILL, 143=SIGTERM): treat as failure. Normal non-zero: grep 1=no match, diff 1=differences. Truncated output is saved to an artifact; read its path with `read_file`.",
		"",
		fmt.Sprintf(
			"`command` alone implies `action=run`. Timeout is in seconds; foreground max is %ds; `timeout=0` (no timeout) or above the cap starts a tracked background session; incompatible with `background=true`.",
			capSeconds,
		),
		"",
		fmt.Sprintf(
			"Use background only when needed: it returns `sessionId`, notifies output on exit (`notify=false` opts out); keep working or end the turn, don't poll. Actions: run (execute command), list (show sessions), poll (check status, returns immediately), wait (block until exit; only when the result is needed now), read (byte offset/limit), write (send input), kill (terminate), send-keys (send keys to PTY). %s Run independent commands separately; %s Avoid newline-separated commands.",
			sessionGuidance,
			chainGuidance,
		),
		"",
		"Wait without blocking: schedule a cron `at_seconds` job with `wake_session=true` and end the turn; never use `sleep` to wait.",
	}, "\n")
}

var execActions = []string{"run", "list", "poll", "wait", "read", "write", "kill", "send-keys"}

func (t *ExecTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        execActions,
				"description": "run, list, poll, wait, read, write, kill, send-keys (details in tool description). Defaults to run when command is set.",
			},
			"command": map[string]any{
				"type":        "string",
				"description": "Shell command to execute (required for run)",
			},
			"sessionId": map[string]any{
				"type":        "string",
				"description": "Session ID (required for poll/wait/read/write/kill/send-keys)",
			},
			"keys": map[string]any{
				"type":        "string",
				"description": "send-keys names: up, down, left, right, enter, tab, escape, backspace, ctrl-c, ctrl-d, home, end, pageup, pagedown, f1-f12",
			},
			"data": map[string]any{
				"type":        "string",
				"description": "stdin data (required for write)",
			},
			"background": map[string]any{
				"type":        "boolean",
				"description": "Run in background immediately",
			},
			"pty": map[string]any{
				"type":        "boolean",
				"description": "Run in a pseudo-terminal (PTY) when available",
			},
			"cwd": map[string]any{
				"type":        "string",
				"description": "Working directory; the last explicit value is remembered for later calls in the same conversation, omit to reuse. Default: agent workspace.",
			},
			"timeout": map[string]any{
				"type": "integer",
				"description": fmt.Sprintf(
					"Foreground timeout in seconds; overrides configured value; cap %ds. 0 (no timeout) or above cap starts tracked background (incompatible with background=true). For wait: max seconds to block (default/cap: configured timeout).",
					int64(maxForegroundTimeout/time.Second),
				),
			},
			"notify": map[string]any{
				"type":        "boolean",
				"description": "With background=true or a run promoted to background, a completion message with output resumes you on exit. Default on except with pty; false for never-ending jobs (e.g., servers). Do not poll or wait.",
			},
			"offset": map[string]any{
				"type":        "integer",
				"description": "read: absolute byte offset into retained log. Default: start of most recent limit bytes; 0 = oldest retained byte.",
			},
			"limit": map[string]any{
				"type":        "integer",
				"description": "read: max bytes to return. Default: configured foreground output cap.",
			},
		},
	}
}

// boolArg reads a boolean flag. The schema declares these fields as booleans,
// but the string branch keeps calls working for models that still emit the
// "true"/"false" form the schema used to advertise.
func boolArg(args map[string]any, key string) bool {
	switch v := args[key].(type) {
	case bool:
		return v
	case string:
		return v == "true"
	}
	return false
}

// numberArg reads an optional integer JSON number. JSON tool arguments decode
// every number as float64, so a fractional value is rejected. valid is false
// only when the key is present and is not an integer >= min.
func numberArg(args map[string]any, key string, minimum float64) (value float64, provided, valid bool) {
	raw, ok := args[key]
	if !ok {
		return 0, false, true
	}
	value, ok = raw.(float64)
	if !ok || value != math.Trunc(value) || value < minimum {
		return 0, true, false
	}
	return value, true, true
}

// foregroundPromotionNote explains why a requested foreground timeout was
// turned into a tracked background session.
func (t *ExecTool) foregroundPromotionNote(timeoutDisabled bool, timeout time.Duration) string {
	capSeconds := int64(t.foregroundCap / time.Second)
	reason := fmt.Sprintf(
		"Requested timeout of %ds exceeds the %ds foreground cap",
		int64(timeout/time.Second), capSeconds,
	)
	if timeoutDisabled {
		reason = fmt.Sprintf(
			"timeout=0 disables the timeout, which exceeds the %ds foreground cap",
			capSeconds,
		)
	}
	return reason + "; started as a tracked background session."
}
