//go:build !no_mcp

package api

import (
	"path/filepath"
	"strings"

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/plugins"
)

// pluginSkillItems lists the skills published by enabled plugin packages.
func pluginSkillItems(cfg *config.Config) []skillSupportItem {
	var items []skillSupportItem
	// Plugin skills live in plugin packages outside the workspace skill roots,
	// so the workspace skill loader never sees them. Discover them statically
	// from the enabled plugin entries instead of requiring a running gateway.
	packages, _ := plugins.PublishedSkills(cfg.Plugins, cfg.WorkspacePath())
	for _, pkg := range packages {
		for _, skill := range pkg.Skills {
			items = append(items, skillSupportItem{
				Name:        skill.Info.Name,
				Path:        pluginSkillRelativePath(pkg.Root, skill.Info.Path),
				Source:      skill.Info.Source,
				Description: skill.Info.Description,
				OriginKind:  "plugin",
				PluginID:    pkg.ID,
			})
		}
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
	packages, _ := plugins.PublishedSkills(cfg.Plugins, cfg.WorkspacePath())
	for _, pkg := range packages {
		if pkg.ID != item.PluginID {
			continue
		}
		for _, skill := range pkg.Skills {
			if skill.Info.Name == item.Name {
				return skill.Body, true
			}
		}
	}
	return "", false
}
