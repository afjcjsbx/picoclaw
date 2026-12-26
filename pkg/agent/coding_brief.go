package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

// codingWorkspacePromptContributor teaches coding sessions to use the native
// file tools instead of doing file work through the shell. It is emitted only
// for a code workspace and only when the session exposes the file and shell
// tools the brief names, so restricted turn profiles never learn ghost tools.
type codingWorkspacePromptContributor struct {
	workspace string
}

const codingBriefText = "## Coding workspace\n\n" +
	"You are working in a code repository. Use the native file tools for file work:\n" +
	"- Read files with `read_file` and search with `search_files` instead of shell `cat`, `head`, `tail`, `sed -n`, `grep` or `find`.\n" +
	"- Edit existing files with `edit_file` (or `write_file` for new files and complete rewrites); avoid shell `sed -i`, `awk`, `python` heredocs and `echo >`.\n" +
	"- Use `exec` for builds, tests, linters, git and system commands, not for reading or editing text files.\n" +
	"- Batch independent `read_file` and `search_files` calls in the same turn instead of combining them into one shell command.\n" +
	"- If an edit fails, re-read the file with `read_file` before retrying; do not repeat a stale edit."

// isCodeWorkspace reports whether workspace looks like a software project.
// The cheap markers (.git, manifests) are enough to identify coding sessions
// without recursively scanning the whole tree on every prompt build.
func isCodeWorkspace(workspace string) bool {
	workspace = strings.TrimSpace(workspace)
	if workspace == "" {
		return false
	}
	info, err := os.Stat(workspace)
	if err != nil || !info.IsDir() {
		return false
	}
	markers := []string{
		".git",
		"go.mod",
		"package.json",
		"pyproject.toml",
		"Cargo.toml",
		"pom.xml",
		"build.gradle",
		"build.gradle.kts",
		"Makefile",
	}
	for _, marker := range markers {
		if _, err := os.Stat(filepath.Join(workspace, marker)); err == nil {
			return true
		}
	}
	return false
}

func codingBriefToolNamesAvailable(req PromptBuildRequest) bool {
	for _, name := range []string{"read_file", "search_files", "edit_file", "write_file", "exec"} {
		if !promptAllowsTool(req, name) {
			return false
		}
	}
	return true
}

func (c codingWorkspacePromptContributor) ContributePrompt(
	_ context.Context,
	req PromptBuildRequest,
) ([]PromptPart, error) {
	if req.SuppressToolUseRule || req.SuppressDefaultSystemPrompt {
		return nil, nil
	}
	if !isCodeWorkspace(c.workspace) || !codingBriefToolNamesAvailable(req) {
		return nil, nil
	}
	return []PromptPart{
		{
			ID:      "instruction.coding_brief",
			Layer:   PromptLayerInstruction,
			Slot:    PromptSlotTooling,
			Source:  PromptSource{ID: PromptSourceCodingBrief},
			Content: codingBriefText,
			Cache:   PromptCacheNone,
		},
	}, nil
}
