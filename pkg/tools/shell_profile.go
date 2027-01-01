package tools

import (
	"encoding/json"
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
// portable shell result profile. When the exit code is unavailable (background
// promotion, pre-execution refusal, signal) the profile is omitted.
func (t *ExecTool) PortableToolProfileResult(
	args map[string]any,
	result *toolshared.ToolResult,
) (toolshared.ToolProfileResult, bool) {
	input, ok := t.PortableToolProfile(args)
	if !ok || result == nil {
		return toolshared.ToolProfileResult{}, false
	}
	forLLM := result.ForLLM
	if !strings.HasPrefix(forLLM, execRunMetaPrefix) {
		return toolshared.ToolProfileResult{}, false
	}
	header, output, _ := strings.Cut(forLLM, "\n")
	var meta struct {
		ExitCode *int `json:"exitCode"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(header, execRunMetaPrefix)), &meta); err != nil ||
		meta.ExitCode == nil {
		return toolshared.ToolProfileResult{}, false
	}
	output = stripExecProfileGuidance(output)
	if output == execNoOutputText {
		output = ""
	}
	return toolshared.ToolProfileResult{
		Name:  input.Name,
		Input: input.Input,
		Result: map[string]any{
			"output":    output,
			"exit_code": *meta.ExitCode,
		},
	}, true
}

// stripExecProfileGuidance removes the client-facing notes exec appends after
// the captured command output so the portable result carries only the output.
func stripExecProfileGuidance(output string) string {
	for _, marker := range []string{
		"\n\n[Output truncated:",
		"\n\n" + timeoutBackgroundGuidance,
		"\n\n[Full output artifact capped at ",
	} {
		if index := strings.Index(output, marker); index >= 0 {
			output = output[:index]
		}
	}
	return output
}
