package tools

import (
	"testing"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestExecPortableProfile(t *testing.T) {
	tool := &ExecTool{}
	profile, ok := tool.PortableToolProfile(map[string]any{"command": "npm test"})
	if !ok || profile.Name != toolshared.ProfileShell || profile.Input["command"] != "npm test" {
		t.Fatalf("profile = %+v ok=%v", profile, ok)
	}
	if _, found := tool.PortableToolProfile(map[string]any{"action": "list"}); found {
		t.Fatal("session action must not match shell profile")
	}
	result, ok := tool.PortableToolProfileResult(
		map[string]any{"command": "npm test"},
		&toolshared.ToolResult{
			ForLLM: "[exec] {\"exitCode\":3,\"timedOut\":false}\nboom\n\n[Output truncated: note]\n",
			PortableProfile: &toolshared.PortableProfile{
				Shell: &toolshared.ShellProfileResult{Output: "boom", ExitCode: 3},
			},
		},
	)
	if !ok || result.Result["output"] != "boom" || result.Result["exit_code"] != 3 {
		t.Fatalf("result = %+v ok=%v", result, ok)
	}
	if _, found := tool.PortableToolProfileResult(
		map[string]any{"command": "npm test"},
		&toolshared.ToolResult{ForLLM: "[exec] {\"exitCode\":null}\n"},
	); found {
		t.Fatal("missing exit code must omit shell profile")
	}
	if _, found := tool.PortableToolProfileResult(
		map[string]any{"action": "run", "background": true},
		&toolshared.ToolResult{ForLLM: "npm test"},
	); found {
		t.Fatal("background result must omit shell profile")
	}
}
