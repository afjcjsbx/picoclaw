//go:build linux

package isolation

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

// argBroadMountWarn tracks paths for which we have already emitted a "refused
// broad mount" warning to avoid log spam on repeated calls with the same arg.
var argBroadMountWarn sync.Map

// linuxPseudoFilesystemPrefixes lists kernel-backed filesystems that the
// sandbox provides itself. A fresh /proc is mounted with --proc and /dev with
// --dev, so entries from these trees never need to be copied in from the host.
var linuxPseudoFilesystemPrefixes = []string{"/proc", "/sys", "/dev"}

// isLinuxPseudoFilesystemPath reports whether path lives in a pseudo-filesystem
// that is owned by the sandbox rather than the host. Auto-binding such a path is
// useless and can break sandbox setup: /proc/self/... resolves to a host PID
// that does not exist in the sandbox PID namespace, so bwrap fails while
// creating the mount point (e.g. "Can't mkdir parents for /proc/1234/status").
func isLinuxPseudoFilesystemPath(path string) bool {
	clean := filepath.Clean(path)
	for _, prefix := range linuxPseudoFilesystemPrefixes {
		if clean == prefix || strings.HasPrefix(clean, prefix+"/") {
			return true
		}
	}
	return false
}

// warnArgBroadMount logs a single warning per distinct path that was refused
// because it was too broad to auto-mount from a command-line argument.
func warnArgBroadMount(path string) {
	if _, already := argBroadMountWarn.LoadOrStore(path, struct{}{}); already {
		return
	}
	logger.WarnCF("isolation", "argument path not auto-exposed: too broad",
		map[string]any{
			"path":        path,
			"reason":      "auto-mounting this path would expose a broad host directory; use isolation.expose_paths to grant explicit access",
			"effect":      "the command will see ENOENT or EROFS for this path inside the sandbox",
			"expose_hint": "add the path to isolation.expose_paths in config.json",
		})
}

// appendLinuxArgumentMountsFor processes one resolved path token and updates
// the mount plan accordingly. It is a pure helper kept separate from the loop
// so it can be tested independently.
func appendLinuxArgumentMountsFor(plan []MountRule, path string) []MountRule {
	clean := filepath.Clean(path)

	// /proc, /sys and /dev are mounted by bwrap itself. Binding host entries
	// from these trees is unnecessary and, for resolved /proc/self/... paths,
	// makes bwrap fail because the host PID is absent from the sandbox.
	if isLinuxPseudoFilesystemPath(clean) {
		return plan
	}

	if isBroadMount(clean) {
		warnArgBroadMount(clean)
		return plan
	}

	_, statErr := os.Stat(clean)
	if statErr == nil {
		// Existing path. If it is a symlink, bwrap >= 0.12 refuses to bind-
		// mount onto the symlink destination ("Can't mount on symlink
		// destination"). Mount only the resolved real target. The symlink's
		// parent directory remains visible only through whatever rules are
		// already in the plan.
		if isSymlinkPath(clean) {
			resolved, err := filepath.EvalSymlinks(clean)
			if err != nil {
				return plan
			}
			resolvedClean := filepath.Clean(resolved)
			if isBroadMount(resolvedClean) || planCoversPath(plan, resolvedClean) {
				return plan
			}
			if !isSymlinkPath(resolvedClean) {
				plan = ensureMountRule(plan, resolvedClean, resolvedClean, "ro")
			}
			resolvedParent := filepath.Dir(resolvedClean)
			if !isBroadMount(resolvedParent) && !planCoversPath(plan, resolvedParent) {
				plan = ensureMountRule(plan, resolvedParent, resolvedParent, "ro")
			}
			return plan
		}
		// Plain existing path: expose read-only. A directory passed on the
		// command line must not become a writable hole in the sandbox;
		// writable locations come from expose_paths or the working directory.
		// Skip if the plan already has a covering rule (prevents stacking a
		// conflicting mode on top).
		if planCoversPath(plan, clean) {
			return plan
		}
		plan = ensureMountRule(plan, clean, clean, "ro")
		// Also mount the resolved real file when clean is not a symlink but
		// still has a symlink somewhere in its path components.
		if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != clean {
			resolvedClean := filepath.Clean(resolved)
			notBroad := !isBroadMount(resolvedClean)
			notCovered := !planCoversPath(plan, resolvedClean)
			if notBroad && notCovered && !isSymlinkPath(resolvedClean) {
				plan = ensureMountRule(plan, resolvedClean, resolvedClean, "ro")
			}
		}
		return plan
	}

	if !errors.Is(statErr, os.ErrNotExist) {
		return plan
	}

	// Non-existent path: expose the parent rw so the command can create the
	// output file at that location (e.g. a transcoder writing to a not-yet-
	// existing path under a temporary directory).
	parent := filepath.Dir(clean)
	if parent == clean {
		return plan
	}
	if isBroadMount(parent) {
		warnArgBroadMount(parent)
		return plan
	}
	if _, err := os.Stat(parent); err != nil {
		return plan
	}
	if !planCoversPath(plan, parent) {
		plan = ensureMountRule(plan, parent, parent, "rw")
	}
	return plan
}
