//go:build !no_mcp

package plugins

import (
	"os"
	"path/filepath"
	"strings"
)

// recognizedIconFormats are the image formats PicoClaw can present as a
// portable plugin icon. PNG is the format required by Agent Plugins 1.1.0;
// SVG, WebP and GIF are optional extra candidates.
var recognizedIconFormats = map[string]bool{
	"png":  true,
	"svg":  true,
	"webp": true,
	"gif":  true,
}

// iconFormatPreference orders usable candidates so clients that render one
// icon prefer the format with guaranteed support.
var iconFormatPreference = []string{"png", "svg", "webp", "gif"}

// DiscoverIcon returns the absolute path of the best usable portable plugin
// icon for the package at root, or "" when the package provides none.
//
// Per Agent Plugins 1.1.0 §4.3.1, candidates are regular files directly in the
// top-level assets/ directory whose lowercase filename is exactly "icon"
// followed by one recognized image extension. Unreadable or escaping paths
// are ignored without invalidating the plugin.
func DiscoverIcon(root string) string {
	canonical, err := canonicalRoot(root)
	if err != nil {
		return ""
	}
	assets, err := ResolvePath(canonical, "assets")
	if err != nil {
		return ""
	}
	info, err := os.Stat(assets)
	if err != nil || !info.IsDir() {
		return ""
	}
	entries, err := os.ReadDir(assets)
	if err != nil {
		return ""
	}
	found := map[string]string{}
	for _, entry := range entries {
		name := entry.Name()
		if name != strings.ToLower(name) || !strings.HasPrefix(name, "icon.") {
			continue
		}
		ext := strings.TrimPrefix(name, "icon.")
		if ext == "" || strings.Contains(ext, ".") || !recognizedIconFormats[ext] {
			continue
		}
		if !entry.Type().IsRegular() {
			// A symlink to a regular file inside the package root remains a
			// candidate after containment resolution below.
			if entry.Type()&os.ModeSymlink == 0 {
				continue
			}
		}
		resolved, err := ResolvePath(canonical, filepath.Join("assets", name))
		if err != nil {
			continue
		}
		stat, err := os.Stat(resolved)
		if err != nil || !stat.Mode().IsRegular() {
			continue
		}
		found[ext] = resolved
	}
	for _, ext := range iconFormatPreference {
		if path, ok := found[ext]; ok {
			return path
		}
	}
	return ""
}
