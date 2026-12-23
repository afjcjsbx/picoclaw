package isolation

import (
	"os"
	"path/filepath"
	"strings"
)

// Argument-path helpers shared by the Linux (bubblewrap) and Docker backends:
// both bind-mount absolute path arguments of the command they sandbox.

// isArgPathCandidate reports whether arg is a plain absolute path token
// that is safe to treat as a filesystem path. Command strings passed to
// sh -c (e.g. "cat /home/bob/secret; rm -rf /") are rejected because they
// contain shell metacharacters and would otherwise cause unintended mounts.
//
// A valid token must be absolute and may not contain whitespace, control
// characters, or any of the following shell metacharacters:
//
//	; & | < > ( ) $ ` ' " \ * ? [ ] { }
func isArgPathCandidate(arg string) (string, bool) {
	if !filepath.IsAbs(arg) {
		return "", false
	}
	for _, r := range arg {
		if isArgUnsafeRune(r) {
			return "", false
		}
	}
	return arg, true
}

// isArgUnsafeRune returns true for characters that indicate arg is a
// shell command string rather than a bare filesystem path.
func isArgUnsafeRune(r rune) bool {
	// Control characters (includes \n, \r, \t) and space.
	if r <= 0x20 || r == 0x7f {
		return true
	}
	switch r {
	case ';', '&', '|', '<', '>', '(', ')', '$', '`', '\'', '"', '\\',
		'*', '?', '[', ']', '{', '}':
		return true
	}
	return false
}

// isBroadMount reports whether path is too broad to auto-expose from a
// command-line argument. The following are always refused:
//
//   - "/" itself
//   - any path directly under "/" (/home, /etc, /tmp, /proc, /sys, /dev, …)
//   - the invoking user's home directory
//   - any ancestor of the home directory
//
// Callers that need these paths must list them in isolation.expose_paths.
func isBroadMount(path string) bool {
	clean := filepath.Clean(path)
	if clean == "/" {
		return true
	}
	// Directly under "/": depth-1 paths like /home, /tmp, /etc, /proc.
	if filepath.Dir(clean) == "/" {
		return true
	}
	// Home directory and every ancestor of home (e.g. /home when home=/home/bob).
	home, err := os.UserHomeDir()
	if err == nil {
		home = filepath.Clean(home)
		// clean equals the home dir, or home is rooted under clean (clean is
		// an ancestor of home).
		if clean == home || boundaryPathWithin(clean, home) {
			return true
		}
	}
	return false
}

// planCoversPath reports whether any rule in plan has a target that is
// path or an ancestor of path. When true, adding a new rule for path would
// stack a potentially conflicting mode on top of an existing one.
func planCoversPath(plan []MountRule, path string) bool {
	clean := filepath.Clean(path)
	for _, rule := range plan {
		if boundaryPathWithin(filepath.Clean(rule.Target), clean) {
			return true
		}
	}
	return false
}

// argumentPath extracts the absolute path from a plain path token or from the
// value of a --flag=value argument.
func argumentPath(arg string) (string, bool) {
	// Plain absolute path token: must contain no shell metacharacters so that
	// command strings like "cat /home/bob/x; rm -rf /" are never treated as
	// paths. See isArgPathCandidate.
	if path, ok := isArgPathCandidate(arg); ok {
		return path, true
	}
	// --flag=value form: extract the value and apply the same candidate check.
	idx := strings.IndexRune(arg, '=')
	if idx <= 0 || idx == len(arg)-1 {
		return "", false
	}
	return isArgPathCandidate(arg[idx+1:])
}

func isRelativeCommandPath(path string) bool {
	return !filepath.IsAbs(path) && strings.ContainsRune(path, filepath.Separator)
}
