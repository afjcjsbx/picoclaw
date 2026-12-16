package fstools

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strings"
)

// DeleteFileTool permanently deletes one file inside the write sandbox. It
// refuses directories, symlinks, special files, and every path denied by the
// write policy (workspace restriction, protected credentials, system and
// session files, and memory files).
type DeleteFileTool struct {
	fs        fileSystem
	workspace string
}

func NewDeleteFileTool(workspace string, restrict bool, allowPaths ...[]*regexp.Regexp) *DeleteFileTool {
	var patterns []*regexp.Regexp
	if len(allowPaths) > 0 {
		patterns = allowPaths[0]
	}
	return &DeleteFileTool{
		fs: &protectedWriteFs{
			fileSystem: buildBaseFs(workspace, restrict, patterns),
			workspace:  workspace,
			restrict:   restrict,
		},
		workspace: workspace,
	}
}

func (t *DeleteFileTool) Name() string {
	return "delete_file"
}

func (t *DeleteFileTool) Description() string {
	return "Permanently delete a single regular file. " +
		"Only files inside the writable workspace scope can be deleted; directories, symbolic links, " +
		"special files, and protected paths (credentials, system files, workspace sessions) are refused. " +
		"Relative paths resolve from the workspace."
}

func (t *DeleteFileTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to the file to delete",
			},
		},
		"required": []string{"path"},
	}
}

func (t *DeleteFileTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	path, ok := args["path"].(string)
	if !ok || strings.TrimSpace(path) == "" {
		return ErrorResult("path is required")
	}

	// Run the write policy before Lstat so a refused path reports the policy
	// error rather than leaking whether the file exists.
	if checker, ok := t.fs.(writePolicyChecker); ok {
		if err := checker.checkWrite(path); err != nil {
			return ErrorResult(err.Error())
		}
	}

	info, err := t.fs.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrorResult(fmt.Sprintf("file not found: %s", path))
		}
		return ErrorResult(err.Error())
	}
	if info.IsDir() {
		return ErrorResult(fmt.Sprintf("path is a directory, delete_file only deletes individual files: %s", path))
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return ErrorResult(fmt.Sprintf("refusing to delete symbolic link: %s", path))
	}
	if !info.Mode().IsRegular() {
		return ErrorResult(fmt.Sprintf("refusing to delete non-regular file: %s", path))
	}

	if err := t.fs.Remove(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrorResult(fmt.Sprintf("file not found: %s", path))
		}
		return ErrorResult(err.Error())
	}

	return SilentResult(fmt.Sprintf("Deleted %s", resolveToolPath(t.fs, path)))
}
