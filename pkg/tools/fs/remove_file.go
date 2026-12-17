package fstools

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// Errors returned when a removal target is not a regular file.
var (
	errRemoveTargetIsDirectory = errors.New("target is a directory")
	errRemoveTargetIsSymlink   = errors.New("target is a symbolic link")
	errRemoveTargetNotRegular  = errors.New("target is not a regular file")
)

// regularFileRemover deletes a single regular file. Implementations verify the
// entry through the directory handle used for removal and never remove
// directories or follow the final symbolic link.
type regularFileRemover interface {
	RemoveRegularFile(path string) error
}

func checkRemovableRegularFile(info fs.FileInfo) error {
	if info.IsDir() {
		return errRemoveTargetIsDirectory
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return errRemoveTargetIsSymlink
	}
	if !info.Mode().IsRegular() {
		return errRemoveTargetNotRegular
	}
	return nil
}

// removeRegularFileAtRoot verifies that name inside the directory anchored by
// root is a regular file and then removes it through the same directory handle.
func removeRegularFileAtRoot(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if err := checkRemovableRegularFile(info); err != nil {
		return err
	}
	if err := removeRootEntry(root, name); err != nil {
		return err
	}
	if dirFile, err := root.Open("."); err == nil {
		_ = dirFile.Sync()
		_ = dirFile.Close()
	}
	return nil
}

func classifyRemoveFileError(err error, op string) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("file not found: %w", err)
	}
	if errors.Is(err, fs.ErrPermission) || strings.Contains(err.Error(), "escapes from parent") ||
		strings.Contains(err.Error(), "permission denied") {
		return fmt.Errorf("access denied: %w", err)
	}
	return fmt.Errorf("failed to %s: %w", op, err)
}
