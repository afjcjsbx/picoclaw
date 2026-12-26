package agent

import (
	"context"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

// modelEditFormatPromptContributor adds a short per-model editing nudge so the
// model uses the edit_file invocation shape it handles most reliably and avoids
// shell sed/awk/heredocs for edits. Unknown models receive no extra guidance.
type modelEditFormatPromptContributor struct{}

const (
	editFormatReplaceText = "## File editing\n\n" +
		"Edit existing files with `edit_file` using `old_text`/`new_text` (match a unique snippet and swap it) " +
		"or `patch` for multi-hunk edits. Do not use shell `sed`, `awk`, `python` heredocs or `echo >` to edit files; " +
		"use `exec` for builds, tests, linters and git."
	editFormatV4AText = "## File editing\n\n" +
		"Author new files with `write_file`; for edits to existing code use `edit_file` with its V4A `patch` argument " +
		"(including single-file edits). Do not use shell `sed`, `awk`, `python` heredocs or `echo >` to edit files; " +
		"use `exec` for builds, tests, linters and git."
)

// editFormatFamily maps a model id to the editing shape its family expects.
// Matching is substring-based like Hermes' _EDIT_FORMAT_GUIDANCE because model
// ids appear with provider/org prefixes (for example opencode-go/glm-5.3-flash).
func editFormatFamily(model string) string {
	lower := strings.ToLower(strings.TrimSpace(model))
	if lower == "" {
		return ""
	}
	for _, needle := range []string{"gpt", "codex"} {
		if strings.Contains(lower, needle) {
			return "v4a"
		}
	}
	for _, needle := range []string{
		"claude", "sonnet", "opus", "haiku",
		"gemini", "gemma", "deepseek", "qwen", "kimi", "glm", "grok",
		"hermes", "llama", "mistral", "devstral", "minimax",
	} {
		if strings.Contains(lower, needle) {
			return "replace"
		}
	}
	return ""
}

func editFormatGuidanceForModel(model string) string {
	switch editFormatFamily(model) {
	case "v4a":
		return editFormatV4AText
	case "replace":
		return editFormatReplaceText
	default:
		return ""
	}
}

func (c modelEditFormatPromptContributor) ContributePrompt(
	_ context.Context,
	req PromptBuildRequest,
) ([]PromptPart, error) {
	if req.SuppressToolUseRule || req.SuppressDefaultSystemPrompt {
		return nil, nil
	}
	content := editFormatGuidanceForModel(req.Model)
	if content == "" {
		return nil, nil
	}
	for _, name := range []string{"edit_file", "write_file", "exec"} {
		if !promptAllowsTool(req, name) {
			return nil, nil
		}
	}
	return []PromptPart{
		{
			ID:      "instruction.edit_format",
			Layer:   PromptLayerInstruction,
			Slot:    PromptSlotTooling,
			Source:  PromptSource{ID: PromptSourceModelEditGuidance},
			Content: content,
			Cache:   PromptCacheNone,
		},
	}, nil
}

// promptModelNameForTurn returns the concrete model id for per-model prompt
// steering, resolving the model_list entry when the agent uses an alias.
func promptModelNameForTurn(agent *AgentInstance, cfg *config.Config) string {
	if agent == nil {
		return ""
	}
	name := strings.TrimSpace(agent.Model)
	if cfg != nil {
		if modelCfg, err := cfg.GetModelConfig(name); err == nil && modelCfg != nil {
			if strings.TrimSpace(modelCfg.Model) != "" {
				name = modelCfg.Model
			}
		}
	}
	return name
}
