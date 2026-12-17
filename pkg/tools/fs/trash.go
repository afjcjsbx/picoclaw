package fstools

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// trashDirName is the workspace directory where delete_file moves removed
// files. It is protected by the filesystem read and write policies, so the
// agent cannot read or modify trashed files.
const trashDirName = ".picoclaw-trash"

var (
	errTrashTargetIsDirectory = errors.New("target is a directory")
	errTrashTargetIsSymlink   = errors.New("target is a symbolic link")
	errTrashTargetNotRegular  = errors.New("target is not a regular file")
	trashSeq                  atomic.Uint64
)

// fileTrasher applies the write policy and moves a regular file to trash.
type fileTrasher interface {
	TrashRegularFile(path string) error
}

// trashMover is implemented by the filesystem backends. originalPath is stored
// in a sidecar .path file next to the trashed file for manual recovery.
type trashMover interface {
	MoveRegularFileToTrash(path, originalPath string) error
}

func newTrashEntryID() string {
	return fmt.Sprintf("%d-%d-%d", time.Now().UnixNano(), os.Getpid(), trashSeq.Add(1))
}

func checkTrashableRegularFile(info fs.FileInfo) error {
	if info.IsDir() {
		return errTrashTargetIsDirectory
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return errTrashTargetIsSymlink
	}
	if !info.Mode().IsRegular() {
		return errTrashTargetNotRegular
	}
	return nil
}

func classifyTrashError(err error, op string) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("file not found: %w", err)
	}
	if errors.Is(err, fs.ErrPermission) || strings.Contains(err.Error(), "escapes from parent") ||
		strings.Contains(err.Error(), "permission denied") {
		return fmt.Errorf("access denied: %w", err)
	}
	return fmt.Errorf("failed to %s: %w", op, err)
}

func syncDirectory(path string) {
	if dirFile, err := os.Open(path); err == nil {
		_ = dirFile.Sync()
		_ = dirFile.Close()
	}
}

func syncRootDirectory(root *os.Root, dir string) {
	if dir == "" {
		dir = "."
	}
	if dirFile, err := root.Open(normalizeRootRelPath(dir)); err == nil {
		_ = dirFile.Sync()
		_ = dirFile.Close()
	}
}

func trashMetadataPath(trashFile string) string {
	return trashFile + ".path"
}

func trashDirPath(workspace string) string {
	return filepath.Join(workspace, trashDirName)
}
