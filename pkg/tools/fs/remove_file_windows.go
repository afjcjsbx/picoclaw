//go:build windows

package fstools

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// removeRootEntry deletes name from the directory anchored by root with
// DeleteFile, which removes files and symbolic links but never directories and
// never follows the final symlink.
func removeRootEntry(root *os.Root, name string) error {
	path := root.Name()
	if path == "" || path == "." {
		path = name
	} else {
		path = filepath.Join(path, name)
	}
	if len(path) >= 248 && !strings.HasPrefix(path, `\\?\`) {
		if abs, err := filepath.Abs(path); err == nil {
			path = `\\?\` + abs
		}
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := windows.DeleteFile(p); err != nil {
		return &fs.PathError{Op: "deletefile", Path: name, Err: err}
	}
	return nil
}
