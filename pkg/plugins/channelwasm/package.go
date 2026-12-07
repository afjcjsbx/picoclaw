package channelwasm

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/plugins/packageinfo"
)

const (
	ManifestExtension = "picoclaw.channel"
	maxWasmBytes      = 16 << 20
)

var ErrNotEnabled = errors.New("no enabled channel plugin")

// Declaration is the channel-specific extension of an Agent Plugins manifest.
type Declaration struct {
	ABI  int    `json:"abi"`
	Type string `json:"type"`
	Wasm string `json:"wasm"`
}

// Package is the validated input to Open. Only FindEnabled constructs it from
// an enabled installation. Its zero value cannot be loaded.
type Package struct {
	id, root    string
	declaration Declaration
}

func (p Package) ID() string   { return p.id }
func (p Package) Type() string { return p.declaration.Type }

// FindEnabled selects exactly one explicitly enabled installation declaring
// the given channel type. It performs no module execution.
func FindEnabled(cfg config.PluginsConfig, workspace, channelType string) (Package, error) {
	if !cfg.Enabled {
		return Package{}, ErrNotEnabled
	}
	if !packageinfo.ValidName(channelType) {
		return Package{}, errors.New("invalid plugin channel type")
	}
	installations, _ := packageinfo.Discover(cfg, workspace)
	var found Package
	for _, installation := range installations {
		if installation.Err != nil || !installation.Entry.Enabled {
			continue
		}
		data, err := packageinfo.ReadPackageFile(installation.Root, "plugin.json")
		if err != nil {
			continue
		}
		manifest, _, err := packageinfo.ParseManifest(data)
		if err != nil {
			continue
		}
		raw, present := manifest.Extensions[ManifestExtension]
		if !present {
			continue
		}
		var declared Declaration
		if !decodeObject(raw, &declared) || !packageinfo.ValidName(declared.Type) {
			return Package{}, fmt.Errorf("plugin %s has an invalid channel declaration", installation.ID)
		}
		if declared.Type != channelType {
			continue
		}
		if err := validateDeclaration(declared); err != nil {
			return Package{}, fmt.Errorf("plugin %s: %w", installation.ID, err)
		}
		if found.id != "" {
			return Package{}, fmt.Errorf("multiple enabled plugins declare channel type %s", channelType)
		}
		found = Package{id: installation.ID, root: installation.Root, declaration: declared}
	}
	if found.id == "" {
		return Package{}, ErrNotEnabled
	}
	return found, nil
}

func validateDeclaration(declaration Declaration) error {
	if declaration.ABI != ABI {
		return fmt.Errorf("unsupported channel plugin ABI %d", declaration.ABI)
	}
	if !fs.ValidPath(declaration.Wasm) || path.Ext(declaration.Wasm) != ".wasm" ||
		strings.ContainsAny(declaration.Wasm, "\\:\x00") {
		return errors.New("channel module must be a package-relative .wasm file")
	}
	return nil
}
