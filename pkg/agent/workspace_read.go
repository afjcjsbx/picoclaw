package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// errPathEscapesWorkspace marks a path whose symlink-resolved location falls
// outside the workspace.
var errPathEscapesWorkspace = errors.New("path resolves outside the workspace")

// resolveWorkspaceReadPath resolves path through symlinks and verifies that the
// result stays inside workspace. Workspace bootstrap and memory files are read
// directly for the system prompt, so they must not follow links that would
// expose files outside the workspace.
func resolveWorkspaceReadPath(workspace, path string) (string, error) {
	absWorkspace, err := filepath.Abs(workspace)
	if err != nil {
		return "", fmt.Errorf("resolve workspace: %w", err)
	}
	workspaceReal, err := filepath.EvalSymlinks(absWorkspace)
	if err != nil {
		return "", fmt.Errorf("resolve workspace symlinks: %w", err)
	}

	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve path: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(workspaceReal, resolved)
	if err != nil || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: %s", errPathEscapesWorkspace, path)
	}
	if rel != "." && !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%w: %s", errPathEscapesWorkspace, path)
	}
	return resolved, nil
}

// workspaceReadErrorReportable reports whether a failed workspace read should
// be logged. Missing files are expected for optional context files.
func workspaceReadErrorReportable(err error) bool {
	return err != nil && !errors.Is(err, os.ErrNotExist)
}
