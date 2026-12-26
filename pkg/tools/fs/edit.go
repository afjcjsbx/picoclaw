package fstools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strings"
)

// EditFileTool edits a file by replacing old_text with new_text, or by
// applying a V4A patch. The old_text must exist exactly in the file.
type EditFileTool struct {
	fs        fileSystem
	workspace string
}

// NewEditFileTool creates a new EditFileTool with optional directory restriction.
func NewEditFileTool(workspace string, restrict bool, allowPaths ...[]*regexp.Regexp) *EditFileTool {
	var patterns []*regexp.Regexp
	if len(allowPaths) > 0 {
		patterns = allowPaths[0]
	}
	return &EditFileTool{fs: buildFs(workspace, restrict, patterns), workspace: workspace}
}

func (t *EditFileTool) Name() string {
	return "edit_file"
}

func (t *EditFileTool) Description() string {
	return "Edit a file by replacing old_text with new_text, or applying a V4A patch via patch. Provide either patch or old_text/new_text, not both; old_text must exist exactly once. Prefer patch for multi-hunk edits.\n\n" +
		"Patch: optional '*** Begin Patch'/'*** End Patch' wrapper and '*** Update File: <path>' header; hunk lines start with ' ' (context), '-' (remove), or '+' (add). '@@' starts a hunk; '*** End of File' anchors the last hunk to EOF or appends a context-less hunk at EOF. Hunks in any order; each needs at least one context/removed line unless it ends with '*** End of File'; context must match exactly once. Single-space line = empty context; blank lines before a closing directive ignored.\n\n" +
		"Result includes a unified diff when small enough; if truncated/skipped, verify with read_file. " + jsonEscapingNote
}

func (t *EditFileTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "The file path to edit",
			},
			"old_text": map[string]any{
				"type":        "string",
				"description": "Exact text to find/replace (required without patch).",
			},
			"new_text": map[string]any{
				"type":        "string",
				"description": "Replacement text (required without patch).",
			},
			"patch": map[string]any{
				"type":        "string",
				"description": "V4A patch (syntax in description); use instead of old_text/new_text.",
			},
		},
		"required": []string{"path"},
	}
}

func (t *EditFileTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	path, ok := args["path"].(string)
	if !ok {
		return ErrorResult("path is required")
	}

	patchRaw, hasPatch := args["patch"]
	if hasPatch {
		patchText, isString := patchRaw.(string)
		if !isString {
			return ErrorResult("patch must be a string")
		}
		if strings.TrimSpace(patchText) == "" {
			return ErrorResult("patch is empty")
		}
		if _, hasOld := args["old_text"]; hasOld {
			return ErrorResult("provide either patch or old_text/new_text, not both")
		}
		if _, hasNew := args["new_text"]; hasNew {
			return ErrorResult("provide either patch or old_text/new_text, not both")
		}

		beforeContent, afterContent, err := editFileWithPatch(t.fs, path, patchText)
		if err != nil {
			return ErrorResult(fmt.Sprintf(
				"patch failed: %v. Read the file with read_file to verify its current contents before retrying.",
				err,
			))
		}
		res := DiffResult(ctx, path, beforeContent, afterContent)
		recordCurrentFile(ctx, t.fs, t.workspace, path)
		return res
	}

	oldText, ok := args["old_text"].(string)
	if !ok {
		return ErrorResult("old_text is required")
	}

	newText, ok := args["new_text"].(string)
	if !ok {
		return ErrorResult("new_text is required")
	}

	beforeContent, afterContent, err := editFile(t.fs, path, oldText, newText)
	if err != nil {
		return ErrorResult(fmt.Sprintf(
			"%v. Read the file with read_file to verify its current contents before retrying.",
			err,
		))
	}
	res := DiffResult(ctx, path, beforeContent, afterContent)
	recordCurrentFile(ctx, t.fs, t.workspace, path)
	return res
}

type AppendFileTool struct {
	fs        fileSystem
	workspace string
}

func NewAppendFileTool(workspace string, restrict bool, allowPaths ...[]*regexp.Regexp) *AppendFileTool {
	var patterns []*regexp.Regexp
	if len(allowPaths) > 0 {
		patterns = allowPaths[0]
	}
	return &AppendFileTool{fs: buildFs(workspace, restrict, patterns), workspace: workspace}
}

func (t *AppendFileTool) Name() string {
	return "append_file"
}

func (t *AppendFileTool) Description() string {
	return "Append content to the end of a file. " + jsonEscapingNote
}

func (t *AppendFileTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "The file path to append to",
			},
			"content": map[string]any{
				"type":        "string",
				"description": "The content to append",
			},
		},
		"required": []string{"path", "content"},
	}
}

func (t *AppendFileTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	path, ok := args["path"].(string)
	if !ok {
		return ErrorResult("path is required")
	}

	content, ok := args["content"].(string)
	if !ok {
		return ErrorResult("content is required")
	}

	if err := appendFile(t.fs, path, []byte(content)); err != nil {
		return ErrorResult(err.Error())
	}
	return SilentResult(fmt.Sprintf("Appended to %s", path))
}

// editFileWithPatch reads the file via sysFs, applies a V4A patch, and writes
// back only when the content changed.
func editFileWithPatch(sysFs fileSystem, path, patch string) ([]byte, []byte, error) {
	content, err := sysFs.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}

	newContent, err := applyV4APatch(content, patch, path)
	if err != nil {
		return nil, nil, err
	}
	if bytes.Equal(content, newContent) {
		return content, newContent, nil
	}

	if err := sysFs.WriteFile(path, newContent); err != nil {
		return nil, nil, err
	}
	return content, newContent, nil
}

// editFile reads the file via sysFs, performs the replacement, and writes back.
// It uses a fileSystem interface, allowing the same logic for both restricted and unrestricted modes.
func editFile(sysFs fileSystem, path, oldText, newText string) ([]byte, []byte, error) {
	content, err := sysFs.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}

	newContent, err := replaceEditContent(content, oldText, newText)
	if err != nil {
		return nil, nil, err
	}

	if err := sysFs.WriteFile(path, newContent); err != nil {
		return nil, nil, err
	}

	return content, newContent, nil
}

// appendFile appends content through the filesystem's append implementation
// when available, falling back to read+write for filesystems that cannot
// append in place. It takes []byte so callers that already hold the content
// can pass a slice without copying it.
func appendFile(sysFs fileSystem, path string, appendContent []byte) error {
	if appender, ok := sysFs.(fileAppender); ok {
		return appender.AppendFile(path, appendContent)
	}

	content, err := sysFs.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	return sysFs.WriteFile(path, append(content, appendContent...))
}

// replaceEditContent handles the core logic of finding and replacing a single occurrence of oldText.
func replaceEditContent(content []byte, oldText, newText string) ([]byte, error) {
	contentStr := string(content)

	if !strings.Contains(contentStr, oldText) {
		return nil, fmt.Errorf("old_text not found in file. Make sure it matches exactly")
	}

	count := strings.Count(contentStr, oldText)
	if count > 1 {
		return nil, fmt.Errorf("old_text appears %d times. Please provide more context to make it unique", count)
	}

	newContent := strings.Replace(contentStr, oldText, newText, 1)
	return []byte(newContent), nil
}
