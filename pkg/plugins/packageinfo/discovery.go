package packageinfo

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/plugins/internal/pluginjson"
)

type Installation struct {
	ID, Root string
	Entry    config.PluginEntryConfig
	Err      error
}

// scanPackages maps each package under the configured roots to its canonical
// root. Packages are keyed by manifest name; a package with an invalid manifest
// is keyed by its directory name so an explicit entry can still report the error.
func ScanPackages(cfg config.PluginsConfig, workspace string) (map[string][]string, []Diagnostic) {
	candidates := map[string][]string{}
	seenRoots := map[string]bool{}
	var diagnostics []Diagnostic
	for _, directory := range cfg.Roots(workspace) {
		entries, err := os.ReadDir(directory)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			diagnostics = append(diagnostics, Diagnostic{Component: "discovery", Message: err.Error()})
			continue
		}
		for _, entry := range entries {
			root, err := CanonicalRoot(filepath.Join(directory, entry.Name()))
			if err != nil || seenRoots[root] {
				continue
			}
			seenRoots[root] = true
			data, err := ReadPackageFile(root, "plugin.json")
			if err != nil {
				continue
			}
			manifest, _, err := ParseManifest(data)
			if err != nil {
				// An enabled entry matching the directory still receives a useful
				// manifest failure instead of a misleading "not found" report.
				candidates[entry.Name()] = append(candidates[entry.Name()], root)
				continue
			}
			candidates[manifest.Name] = append(candidates[manifest.Name], root)
		}
	}
	return candidates, diagnostics
}

func Discover(cfg config.PluginsConfig, workspace string) ([]Installation, []Diagnostic) {
	candidates, diagnostics := ScanPackages(cfg, workspace)
	var result []Installation
	used := map[string]bool{}
	for _, id := range pluginjson.SortedKeys(cfg.Entries) {
		entry := cfg.Entries[id]
		if !entry.Enabled {
			continue
		}
		item := Installation{ID: id, Entry: entry}
		switch {
		case !ValidName(id):
			item.Err = fmt.Errorf("invalid installation id %q", id)
		case entry.Path != "":
			path := entry.Path
			if !filepath.IsAbs(path) {
				path = filepath.Join(workspace, path)
			}
			item.Root, item.Err = CanonicalRoot(path)
		case len(candidates[id]) == 1:
			item.Root = candidates[id][0]
		case len(candidates[id]) > 1:
			item.Err = fmt.Errorf("ambiguous plugin %q: configure an explicit path", id)
		default:
			item.Err = fmt.Errorf("plugin %q was not found", id)
		}
		if item.Err == nil {
			if used[item.Root] {
				item.Err = fmt.Errorf("plugin root is already enabled under another id")
			}
			used[item.Root] = true
		}
		result = append(result, item)
	}
	return result, diagnostics
}
