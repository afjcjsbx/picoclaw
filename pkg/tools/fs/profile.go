package fstools

import (
	"encoding/base64"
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

// portableFileModify projects a file-modification tool into the Agent Plugins
// 1.1.0 file.modify profile. It is embedded by the write, edit, append and
// delete tools so each only supplies its operation kind.
type portableFileModify struct {
	fs   fileSystem
	kind string
}

func (p portableFileModify) PortableToolProfile(args map[string]any) (toolshared.ToolProfile, bool) {
	if p.fs == nil {
		return toolshared.ToolProfile{}, false
	}
	path, ok := profilePath(p.fs, args)
	if !ok {
		return toolshared.ToolProfile{}, false
	}
	return toolshared.ToolProfile{
		Name: toolshared.ProfileFileModify,
		Input: map[string]any{
			"operations": []any{
				map[string]any{"kind": p.kind, "path": path},
			},
		},
	}, true
}

func (p portableFileModify) PortableToolProfileResult(
	args map[string]any,
	result *toolshared.ToolResult,
) (toolshared.ToolProfileResult, bool) {
	input, ok := p.PortableToolProfile(args)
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
	var fileRead *toolshared.FileReadProfileResult
	if result.PortableProfile != nil {
		fileRead = result.PortableProfile.FileRead
	}
	if result.IsError {
		projected["error"] = result.ContentForLLM()
	} else if fileRead != nil && len(fileRead.BinaryData) > 0 {
		mediaType := fileRead.MediaType
		if mediaType == "" {
			mediaType = "application/octet-stream"
		}
		projected["content"] = []any{
			map[string]any{
				"type":       "binary",
				"media_type": mediaType,
				"data":       base64.StdEncoding.EncodeToString(fileRead.BinaryData),
			},
		}
	} else {
		projected["content"] = []any{
			map[string]any{"type": "text", "text": result.ContentForLLM()},
		}
	}
	return toolshared.ToolProfileResult{Name: input.Name, Input: input.Input, Result: projected}, true
}
