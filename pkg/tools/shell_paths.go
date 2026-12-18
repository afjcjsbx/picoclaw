package tools

import fstools "github.com/afjcjsbx/picoclaw/pkg/tools/fs"

// workspacePathAllowed reports whether p stays inside the workspace root or is
// covered by the operator allowlist. Symlinks are resolved against the nearest
// existing ancestor so a new file behind a symlinked directory is still
// checked. fallbackRoot is used only when the tool has no configured workspace,
// so the caller's working directory remains the boundary in that case.
func (t *ExecTool) workspacePathAllowed(p, fallbackRoot string) bool {
	if resolved, err := fstools.ResolvePathAgainstExistingAncestor(p); err == nil {
		p = resolved
	}
	if fstools.IsTrashPath(p) {
		return false
	}
	if safePaths[p] {
		return true
	}
	if fstools.IsAllowedPath(p, t.allowedPathPatterns) {
		return true
	}
	root := fallbackRoot
	if t.workingDir != "" {
		root = t.resolvedWorkspace()
	}
	return fstools.IsWithinWorkspace(p, root)
}
