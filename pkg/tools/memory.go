package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/fileutil"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/security"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// Memory targets accepted by MemoryTool.
const (
	MemoryTargetMemory = "memory" // memory/MEMORY.md: durable facts the agent learned
	MemoryTargetUser   = "user"   // USER.md: who the user is and how they like to work
)

type memoryFile struct {
	path  string
	limit int
}

// MemoryTool edits the two bounded memory files. It never truncates or drops
// content by itself: a write that would exceed the limit fails and tells the
// agent how many characters to free, so the agent decides what to consolidate.
//
// Files change on disk at once, but the system prompt carries a snapshot taken
// at session start, so a write is visible to the model from the next session.
type MemoryTool struct {
	mu              sync.Mutex
	files           map[string]memoryFile
	promptInjection config.PromptInjectionConfig
}

func NewMemoryTool(workspace string, memoryLimit, userLimit int) *MemoryTool {
	memoryPath, userPath := memoryFilePaths(workspace)
	return &MemoryTool{files: map[string]memoryFile{
		MemoryTargetMemory: {memoryPath, memoryLimit},
		MemoryTargetUser:   {userPath, userLimit},
	}}
}

// SetPromptInjectionConfig configures wrapping of stored entries echoed back
// by a failed over-limit write.
func (t *MemoryTool) SetPromptInjectionConfig(cfg config.PromptInjectionConfig) {
	t.promptInjection = cfg
}

func (t *MemoryTool) wrapStoredResult(result *toolshared.ToolResult) *toolshared.ToolResult {
	if result == nil {
		return result
	}
	pi := t.promptInjection
	if !pi.Enabled || !pi.WrapRecall {
		return result
	}
	wrapped, hits := security.WrapConfiguredExternalContent(result.ForLLM, security.WrapPolicy{
		Enabled:          true,
		Source:           security.SourceMemory,
		Trust:            security.TrustUnknown,
		IncludeWarning:   true,
		MaxChars:         pi.MaxWrappedChars,
		DetectSuspicious: pi.LogSuspicious,
	})
	result.ForLLM = wrapped
	if len(hits) > 0 {
		logger.WarnCF("security", "suspicious pattern in memory tool content", map[string]any{
			"source": "memory", "patterns": hits,
		})
	}
	return result
}

func memoryFilePaths(workspace string) (memoryPath, userPath string) {
	return filepath.Join(workspace, "memory", "MEMORY.md"), filepath.Join(workspace, "USER.md")
}

// MemoryFilePaths returns the two files the memory tool manages, for write
// tools that must leave them to it.
func MemoryFilePaths(workspace string) []string {
	memoryPath, userPath := memoryFilePaths(workspace)
	return []string{memoryPath, userPath}
}

func (t *MemoryTool) Name() string { return "memory" }

func (t *MemoryTool) Description() string {
	return "Save durable facts in bounded persistent memory across sessions. " +
		"Targets: `memory` = environment, projects, decisions, lessons (MEMORY.md); " +
		"`user` = identity, preferences, communication style (USER.md). " +
		"Actions: `add` appends `content`; `replace` swaps unique `old_text` for `content` (shorten/fix); " +
		"`remove` deletes line(s) with unique `old_text`. " +
		"Keep facts compact (1-2 lines); never store task progress, logs, or investigation details here (use daily note memory/YYYYMM/YYYYMMDD.md). " +
		"Hard char limits, no silent drops: over-limit writes return success=false with chars to free and current entries; consolidate/shorten/remove, then retry. " +
		"Writes hit disk immediately but appear in your system prompt next session; never re-save a fact to \"check\" it."
}

func (t *MemoryTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": []string{"add", "replace", "remove"}},
			"target": map[string]any{
				"type": "string", "enum": []string{MemoryTargetMemory, MemoryTargetUser},
				"description": "memory = MEMORY.md, user = USER.md.",
			},
			"content": map[string]any{
				"type":        "string",
				"description": "Entry text. Required for add and replace.",
			},
			"old_text": map[string]any{
				"type":        "string",
				"description": "Text that appears exactly once in the file. Required for replace and remove.",
			},
		},
		"required": []string{"action", "target"},
	}
}

func (t *MemoryTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	if err := ctx.Err(); err != nil {
		return toolshared.ErrorResult(err.Error())
	}
	action, _ := args["action"].(string)
	target, _ := args["target"].(string)
	content, _ := args["content"].(string)
	oldText, _ := args["old_text"].(string)
	content = strings.TrimSpace(content)

	file, ok := t.files[target]
	if !ok {
		return toolshared.ErrorResult("target must be memory or user")
	}
	needContent := action == "add" || action == "replace"
	needOld := action == "replace" || action == "remove"
	switch {
	case action != "add" && action != "replace" && action != "remove":
		return toolshared.ErrorResult("action must be add, replace or remove")
	case needContent && content == "":
		return toolshared.ErrorResult(action + " requires non-empty content")
	case needOld && oldText == "":
		return toolshared.ErrorResult(action + " requires old_text")
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	data, err := os.ReadFile(file.path)
	if err != nil && !os.IsNotExist(err) {
		return toolshared.ErrorResult("read " + target + ": " + err.Error())
	}
	cur := strings.TrimRight(string(data), " \t\r\n")
	next := cur

	switch action {
	case "add":
		for _, line := range strings.Split(cur, "\n") {
			if strings.TrimSpace(line) == content {
				return memorySuccess(target, "Already saved.", cur, file.limit)
			}
		}
		next = strings.TrimLeft(cur+"\n"+content, "\n")
	case "replace", "remove":
		switch n := strings.Count(cur, oldText); {
		case n == 0:
			return toolshared.ErrorResult("old_text not found in " + target)
		case n > 1:
			return toolshared.ErrorResult(
				fmt.Sprintf("old_text matches %d places in %s; use a longer, unique snippet", n, target),
			)
		}
		i := strings.Index(cur, oldText)
		if action == "replace" {
			next = cur[:i] + content + cur[i+len(oldText):]
			break
		}
		// remove: drop whole lines so no half-entry is left behind.
		start := strings.LastIndex(cur[:i], "\n") + 1
		end := len(cur)
		if j := strings.Index(cur[i+len(oldText):], "\n"); j >= 0 {
			end = i + len(oldText) + j + 1
		}
		next = strings.TrimRight(cur[:start]+cur[end:], " \t\r\n")
	}

	// Growth past the limit is refused; a shrinking edit is always allowed so an
	// oversized legacy file can be cut down step by step.
	if used, curUsed := utf8.RuneCountInString(next), utf8.RuneCountInString(cur); used > file.limit && used > curUsed {
		return t.wrapStoredResult(memoryOverLimit(target, cur, used, file.limit))
	}
	if next != "" {
		next += "\n"
	}
	if err := fileutil.WriteFileAtomic(file.path, []byte(next), 0o600); err != nil {
		return toolshared.ErrorResult("write " + target + ": " + err.Error())
	}
	return memorySuccess(target, "Saved. It appears in your system prompt from the next session.", next, file.limit)
}

func memoryUsage(text string, limit int) string {
	return fmt.Sprintf("%d/%d chars", utf8.RuneCountInString(strings.TrimSpace(text)), limit)
}

func memoryEntries(text string) []string {
	var entries []string
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			entries = append(entries, line)
		}
	}
	return entries
}

func memorySuccess(target, msg, text string, limit int) *toolshared.ToolResult {
	out, _ := json.Marshal(map[string]any{
		"success": true, "target": target, "message": msg, "usage": memoryUsage(text, limit),
	})
	return toolshared.SilentResult(string(out))
}

func memoryOverLimit(target, cur string, used, limit int) *toolshared.ToolResult {
	free := used - limit
	out, _ := json.Marshal(map[string]any{
		"success": false,
		"target":  target,
		"error": fmt.Sprintf(
			"%s would be %d/%d chars: free at least %d chars by shortening (replace) or removing entries, then retry",
			target, used, limit, free,
		),
		"usage":           memoryUsage(cur, limit),
		"chars_to_free":   free,
		"current_entries": memoryEntries(cur),
	})
	return toolshared.ErrorResult(string(out))
}
