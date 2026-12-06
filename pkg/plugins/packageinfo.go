package plugins

import (
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/plugins/packageinfo"
)

func ValidName(name string) bool {
	return packageinfo.ValidName(name)
}

func ParseManifest(data []byte) (PluginManifest, []Diagnostic, error) {
	return packageinfo.ParseManifest(data)
}

func ResolvePath(root, path string) (string, error) {
	return packageinfo.ResolvePath(root, path)
}

func ReadPackageFile(root, path string) ([]byte, error) {
	return packageinfo.ReadPackageFile(root, path)
}

func PublishedSkills(cfg config.PluginsConfig, workspace string) ([]SkillPackage, []Diagnostic) {
	return packageinfo.PublishedSkills(cfg, workspace)
}
