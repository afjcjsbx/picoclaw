package fstools

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strings"
)

// DeleteFileTool moves one file inside the write sandbox to the protected
// workspace trash (.picoclaw-trash) for manual recovery. It refuses
// directories, symlinks, special files, and every path denied by the write
// policy (workspace restriction, protected credentials, system and session
// files, and memory files).
type DeleteFileTool struct {
	portableFileModify
	workspace string
}

func NewDeleteFileTool(workspace string, restrict bool, allowPaths ...[]*regexp.Regexp) *DeleteFileTool {
	var patterns []*regexp.Regexp
	if len(allowPaths) > 0 {
		patterns = allowPaths[0]
	}
	return &DeleteFileTool{
		portableFileModify: portableFileModify{
			fs: &protectedWriteFs{
				fileSystem: buildBaseFs(workspace, restrict, patterns),
				workspace:  workspace,
				restrict:   restrict,
			},
			kind: "delete",
		},
		workspace: workspace,
	}
}

func (t *DeleteFileTool) Name() string {
	return "delete_file"
}

func (t *DeleteFileTool) Description() string {
	return "Move one regular file in the writable workspace scope to the workspace trash. " +
		"Refuses dirs, symlinks, special files, and protected paths (credentials, system, sessions)."
}

func (t *DeleteFileTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "File to delete (relative paths use workspace)",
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

	trasher, ok := t.fs.(fileTrasher)
	if !ok {
		return ErrorResult("delete_file is not supported by this filesystem")
	}
	if err := trasher.TrashRegularFile(path); err != nil {
		switch {
		case errors.Is(err, errTrashTargetIsDirectory):
			return ErrorResult(fmt.Sprintf("path is a directory, delete_file only deletes individual files: %s", path))
		case errors.Is(err, errTrashTargetIsSymlink):
			return ErrorResult(fmt.Sprintf("refusing to delete symbolic link: %s", path))
		case errors.Is(err, errTrashTargetNotRegular):
			return ErrorResult(fmt.Sprintf("refusing to delete non-regular file: %s", path))
		case errors.Is(err, fs.ErrNotExist):
			return ErrorResult(fmt.Sprintf("file not found: %s", path))
		default:
			return ErrorResult(err.Error())
		}
	}

	return SilentResult(fmt.Sprintf("Moved %s to trash", resolveToolPath(t.fs, path)))
}
