//go:build !unix && !windows

package fstools

import "os"

// removeRootEntry falls back to Root.Remove on platforms without unix
// unlinkat or Windows DeleteFile semantics.
func removeRootEntry(root *os.Root, name string) error {
	return root.Remove(name)
}
