package isolation

import (
	"path/filepath"
	"runtime"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

// Boundary describes the filesystem and network boundary applied to isolated
// child processes. PathBoundary is false on backends that only apply
// process-level restrictions and do not provide a path-level filesystem view.
type Boundary struct {
	Backend string
	Root    string
	// RootVisible is true when the entire instance root directory is in the
	// filesystem view (i.e. a mount rule covers the root itself or one of its
	// ancestors). On Linux with the default narrow mount set only workspace,
	// runtime-user-env, and skills are mounted, so RootVisible is false unless
	// an operator expose_paths rule explicitly re-exposes the root.
	// On macOS Seatbelt the instance root is always writable and visible.
	RootVisible     bool
	RootWritable    bool
	Workspace       string
	Scratch         string
	ScratchWritable bool
	Writable        []string
	ReadOnly        []string
	Network         bool
	PathBoundary    bool
}

// DescribeBoundary returns the effective subprocess boundary for workspace and
// cfg. The boolean is false when isolation is disabled, unsupported, or the
// instance root cannot be resolved.
//
// The returned paths intentionally describe the stable configuration boundary,
// not every per-command mount. PicoClaw may additionally expose a command's
// executable, working directory, and absolute path arguments when it starts a
// child process.
func DescribeBoundary(workspace string, cfg config.IsolationConfig) (Boundary, bool) {
	backend := resolvedBackend(cfg)
	if !cfg.Enabled || !isBackendSupportedOn(runtime.GOOS, backend) {
		return Boundary{}, false
	}

	root, err := ResolveInstanceRoot()
	if err != nil {
		return Boundary{}, false
	}

	boundary := Boundary{
		Backend:   backendLabel(runtime.GOOS),
		Root:      filepath.Clean(root),
		Workspace: cleanBoundaryPath(workspace),
		Network:   true,
	}

	if backend == config.IsolationBackendDocker {
		boundary.Backend = "Docker"
		boundary.PathBoundary = true
		boundary.Scratch = filepath.Join(boundary.Root, "runtime-user-env", "tmp")
		boundary.Network = cfg.DockerNetworkEnabled()

		customTargets := customExposeTargets(cfg.ExposePaths)
		merged := MergeExposePaths(defaultInstanceExposePaths(boundary.Root), cfg.ExposePaths)
		for _, rule := range merged {
			target := filepath.Clean(rule.Target)
			if target == boundary.Root || target == boundary.Scratch {
				continue
			}
			if _, custom := customTargets[target]; !custom {
				continue
			}
			switch rule.Mode {
			case "rw":
				boundary.Writable = append(boundary.Writable, target)
			case "ro":
				boundary.ReadOnly = append(boundary.ReadOnly, target)
			}
		}
		rootMode := effectiveBoundaryMode(merged, boundary.Root)
		boundary.RootVisible = rootMode != ""
		boundary.RootWritable = rootMode == "rw"
		boundary.ScratchWritable = effectiveBoundaryMode(merged, boundary.Scratch) == "rw"
		return boundary, true
	}

	switch backend {
	case config.IsolationBackendBubblewrap:
		boundary.PathBoundary = true
		boundary.Scratch = filepath.Join(boundary.Root, "runtime-user-env", "tmp")
		// Network is true by default; block_network downgrades it so the system
		// prompt ("Network access is unavailable.") stays truthful.
		boundary.Network = !cfg.BlockNetwork

		customTargets := customExposeTargets(cfg.ExposePaths)
		merged := MergeExposePaths(DefaultExposePaths(boundary.Root), cfg.ExposePaths)

		for _, rule := range merged {
			target := filepath.Clean(rule.Target)
			if target == boundary.Root || target == boundary.Scratch {
				// Root and scratch have dedicated prompt lines; their
				// effective mode is derived from the merged mount order below.
				continue
			}
			if _, custom := customTargets[target]; !custom {
				// Built-in system mounts are summarized in the prompt; they
				// are not part of the writable set users configure.
				continue
			}
			switch rule.Mode {
			case "rw":
				boundary.Writable = append(boundary.Writable, target)
			case "ro":
				boundary.ReadOnly = append(boundary.ReadOnly, target)
			}
		}

		rootMode := effectiveBoundaryMode(merged, boundary.Root)
		// RootVisible is true only when a rule directly covers the root or one
		// of its ancestors; isolated child processes without such a rule cannot
		// see config.json and other root-level files.
		boundary.RootVisible = rootMode != ""
		boundary.RootWritable = rootMode == "rw"
		boundary.ScratchWritable = effectiveBoundaryMode(merged, boundary.Scratch) == "rw"
	case config.IsolationBackendSeatbelt:
		boundary.PathBoundary = true
		boundary.Scratch = filepath.Join(boundary.Root, "runtime-user-env", "tmp")
		// The Seatbelt profile always allows writes under the instance root.
		// Seatbelt rules are additive, so a later read-only allow cannot revoke
		// that write access; report the enforced mode, not the requested one.
		boundary.RootVisible = true
		boundary.RootWritable = true
		boundary.ScratchWritable = true

		customTargets := customExposeTargets(cfg.ExposePaths)
		for _, rule := range MergeExposePaths(DefaultExposePaths(boundary.Root), cfg.ExposePaths) {
			target := filepath.Clean(rule.Target)
			if target == boundary.Root || target == boundary.Scratch {
				continue
			}
			if _, custom := customTargets[target]; !custom {
				continue
			}
			switch rule.Mode {
			case "rw":
				boundary.Writable = append(boundary.Writable, target)
			case "ro":
				if boundaryPathWithin(boundary.Root, target) {
					boundary.Writable = append(boundary.Writable, target)
					continue
				}
				boundary.ReadOnly = append(boundary.ReadOnly, target)
			}
		}
	case config.IsolationBackendWindows:
		// The Windows backend applies restricted tokens, low integrity, and a
		// job object, but does not implement path-level filesystem remapping.
		boundary.PathBoundary = false
	default:
		return Boundary{}, false
	}

	return boundary, true
}

func backendLabel(goos string) string {
	switch goos {
	case "linux":
		return "Linux bubblewrap"
	case "darwin":
		return "macOS Seatbelt"
	case "windows":
		return "Windows restricted token and low integrity"
	default:
		return goos
	}
}

func cleanBoundaryPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return filepath.Clean(path)
}

func customExposeTargets(items []config.ExposePath) map[string]struct{} {
	targets := make(map[string]struct{}, len(items))
	for _, item := range items {
		targets[NormalizeExposePath(item).Target] = struct{}{}
	}
	return targets
}

// effectiveBoundaryMode returns the mode of the last merged rule whose target
// is path or one of its ancestors. Mount rules are applied in merge order, so a
// later parent mount overrides an earlier child mount and vice versa.
func effectiveBoundaryMode(rules []config.ExposePath, path string) string {
	mode := ""
	for _, rule := range rules {
		if boundaryPathWithin(rule.Target, path) {
			mode = rule.Mode
		}
	}
	return mode
}

// boundaryPathWithin reports whether child is parent or below parent.
func boundaryPathWithin(parent, child string) bool {
	parent = filepath.Clean(parent)
	child = filepath.Clean(child)
	if parent == child {
		return true
	}
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
