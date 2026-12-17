//go:build !no_mcp

package api

import (
	"path/filepath"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/plugins"
)

type publishedPluginSkill struct {
	item skillSupportItem
	body string
}

// publishedPluginSkills discovers the skills published by enabled plugin
// packages. Plugin skills live in plugin packages outside the workspace skill
// roots, so the workspace skill loader never sees them; they are discovered
// statically from the enabled plugin entries instead of requiring a running
// gateway.
func publishedPluginSkills(cfg *config.Config) []publishedPluginSkill {
	packages, _ := plugins.PublishedSkills(cfg.Plugins, cfg.WorkspacePath())
	var result []publishedPluginSkill
	for _, pkg := range packages {
		for _, skill := range pkg.Skills {
			result = append(result, publishedPluginSkill{
				item: skillSupportItem{
					Name:        skill.Info.Name,
					Path:        pluginSkillRelativePath(pkg.Root, skill.Info.Path),
					Source:      skill.Info.Source,
					Description: skill.Info.Description,
					OriginKind:  "plugin",
					PluginID:    pkg.ID,
				},
				body: skill.Body,
			})
		}
	}
	return result
}

// pluginSkillItems lists the skills published by enabled plugin packages.
func pluginSkillItems(cfg *config.Config) []skillSupportItem {
	entries := publishedPluginSkills(cfg)
	if len(entries) == 0 {
		return nil
	}
	items := make([]skillSupportItem, 0, len(entries))
	for _, entry := range entries {
		items = append(items, entry.item)
	}
	return items
}

// pluginSkillRelativePath returns a package-relative, slash-separated skill
// path. Host paths are never exposed to the dashboard, matching how the agent
// skill catalog handles plugin skills.
func pluginSkillRelativePath(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(rel)
}

// pluginSkillBody returns the body of the plugin skill described by item.
func pluginSkillBody(cfg *config.Config, item skillSupportItem) (string, bool) {
	for _, entry := range publishedPluginSkills(cfg) {
		if entry.item.PluginID == item.PluginID && entry.item.Name == item.Name {
			return entry.body, true
		}
	}
	return "", false
}
