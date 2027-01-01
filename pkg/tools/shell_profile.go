package tools

import (
	"strings"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// PortableToolProfile projects a pending exec run into the Agent Plugins
// 1.1.0 shell tool profile. Session management actions do not run a shell
// command and therefore do not match the profile.
func (t *ExecTool) PortableToolProfile(args map[string]any) (toolshared.ToolProfile, bool) {
	if execAction(args) != "run" {
		return toolshared.ToolProfile{}, false
	}
	command, ok := args["command"].(string)
	if !ok || strings.TrimSpace(command) == "" {
		return toolshared.ToolProfile{}, false
	}
	return toolshared.ToolProfile{
		Name:  toolshared.ProfileShell,
		Input: map[string]any{"command": command},
	}, true
}

// PortableToolProfileResult projects a completed foreground shell run into the
// portable shell result profile using the structured result data captured by
// the executor. When the exit code is unavailable (background promotion,
// pre-execution refusal, signal) the profile is omitted.
func (t *ExecTool) PortableToolProfileResult(
	args map[string]any,
	result *toolshared.ToolResult,
) (toolshared.ToolProfileResult, bool) {
	input, ok := t.PortableToolProfile(args)
	if !ok || result == nil || result.PortableProfile == nil || result.PortableProfile.Shell == nil {
		return toolshared.ToolProfileResult{}, false
	}
	shell := result.PortableProfile.Shell
	return toolshared.ToolProfileResult{
		Name:  input.Name,
		Input: input.Input,
		Result: map[string]any{
			"output":    shell.Output,
			"exit_code": shell.ExitCode,
		},
	}, true
}
