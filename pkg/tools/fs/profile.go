package fstools

import (
	"path/filepath"
	"strings"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func profilePath(sysFs fileSystem, args map[string]any) (string, bool) {
	path, ok := args["path"].(string)
	if !ok || strings.TrimSpace(path) == "" {
		return "", false
	}
	resolved := resolveToolPath(sysFs, path)
	if resolved == "" {
		return "", false
	}
	if !filepath.IsAbs(resolved) {
		abs, err := filepath.Abs(resolved)
		if err != nil {
			return "", false
		}
		resolved = abs
	}
	return resolved, true
}

func fileModifyProfile(sysFs fileSystem, kind string, args map[string]any) (toolshared.ToolProfile, bool) {
	path, ok := profilePath(sysFs, args)
	if !ok {
		return toolshared.ToolProfile{}, false
	}
	return toolshared.ToolProfile{
		Name: toolshared.ProfileFileModify,
		Input: map[string]any{
			"operations": []any{
				map[string]any{"kind": kind, "path": path},
			},
		},
	}, true
}

func fileModifyResult(
	sysFs fileSystem,
	kind string,
	args map[string]any,
	result *toolshared.ToolResult,
) (toolshared.ToolProfileResult, bool) {
	input, ok := fileModifyProfile(sysFs, kind, args)
	if !ok || result == nil {
		return toolshared.ToolProfileResult{}, false
	}
	projected := map[string]any{}
	if result.IsError {
		projected = map[string]any{"error": result.ContentForLLM()}
	}
	return toolshared.ToolProfileResult{Name: input.Name, Input: input.Input, Result: projected}, true
}

// PortableToolProfile projects a pending read_file call into the Agent Plugins
// 1.1.0 file.read tool profile.
func (t *ReadFileTool) PortableToolProfile(args map[string]any) (toolshared.ToolProfile, bool) {
	if t == nil || t.limits == nil {
		return toolshared.ToolProfile{}, false
	}
	path, ok := profilePath(t.limits.fs, args)
	if !ok {
		return toolshared.ToolProfile{}, false
	}
	return toolshared.ToolProfile{
		Name:  toolshared.ProfileFileRead,
		Input: map[string]any{"path": path},
	}, true
}

// PortableToolProfileResult projects a completed read_file call into the
// portable file.read result profile.
func (t *ReadFileTool) PortableToolProfileResult(
	args map[string]any,
	result *toolshared.ToolResult,
) (toolshared.ToolProfileResult, bool) {
	input, ok := t.PortableToolProfile(args)
	if !ok || result == nil {
		return toolshared.ToolProfileResult{}, false
	}
	projected := map[string]any{}
	if result.IsError {
		projected["error"] = result.ContentForLLM()
	} else {
		projected["content"] = []any{
			map[string]any{"type": "text", "text": result.ContentForLLM()},
		}
	}
	return toolshared.ToolProfileResult{Name: input.Name, Input: input.Input, Result: projected}, true
}

// PortableToolProfile projects write_file into the file.modify profile.
func (t *WriteFileTool) PortableToolProfile(args map[string]any) (toolshared.ToolProfile, bool) {
	if t == nil {
		return toolshared.ToolProfile{}, false
	}
	return fileModifyProfile(t.fs, "write", args)
}

func (t *WriteFileTool) PortableToolProfileResult(
	args map[string]any,
	result *toolshared.ToolResult,
) (toolshared.ToolProfileResult, bool) {
	if t == nil {
		return toolshared.ToolProfileResult{}, false
	}
	return fileModifyResult(t.fs, "write", args, result)
}

// PortableToolProfile projects edit_file into the file.modify profile.
func (t *EditFileTool) PortableToolProfile(args map[string]any) (toolshared.ToolProfile, bool) {
	if t == nil {
		return toolshared.ToolProfile{}, false
	}
	return fileModifyProfile(t.fs, "edit", args)
}

func (t *EditFileTool) PortableToolProfileResult(
	args map[string]any,
	result *toolshared.ToolResult,
) (toolshared.ToolProfileResult, bool) {
	if t == nil {
		return toolshared.ToolProfileResult{}, false
	}
	return fileModifyResult(t.fs, "edit", args, result)
}

// PortableToolProfile projects append_file into the file.modify profile as an
// edit relative to existing contents.
func (t *AppendFileTool) PortableToolProfile(args map[string]any) (toolshared.ToolProfile, bool) {
	if t == nil {
		return toolshared.ToolProfile{}, false
	}
	return fileModifyProfile(t.fs, "edit", args)
}

func (t *AppendFileTool) PortableToolProfileResult(
	args map[string]any,
	result *toolshared.ToolResult,
) (toolshared.ToolProfileResult, bool) {
	if t == nil {
		return toolshared.ToolProfileResult{}, false
	}
	return fileModifyResult(t.fs, "edit", args, result)
}

// PortableToolProfile projects delete_file into the file.modify profile.
func (t *DeleteFileTool) PortableToolProfile(args map[string]any) (toolshared.ToolProfile, bool) {
	if t == nil {
		return toolshared.ToolProfile{}, false
	}
	return fileModifyProfile(t.fs, "delete", args)
}

func (t *DeleteFileTool) PortableToolProfileResult(
	args map[string]any,
	result *toolshared.ToolResult,
) (toolshared.ToolProfileResult, bool) {
	if t == nil {
		return toolshared.ToolProfileResult{}, false
	}
	return fileModifyResult(t.fs, "delete", args, result)
}
