//go:build unix

package fstools

import (
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

// removeRootEntry unlinks name from the directory anchored by root. Unlinkat
// with flags 0 refuses directories, and a symlink swapped in after the type
// check is unlinked itself rather than its target.
func removeRootEntry(root *os.Root, name string) error {
	dirFile, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dirFile.Close()
	if err := unix.Unlinkat(int(dirFile.Fd()), name, 0); err != nil {
		return &fs.PathError{Op: "unlinkat", Path: name, Err: err}
	}
	return nil
}
