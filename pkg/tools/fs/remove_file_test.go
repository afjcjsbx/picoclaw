//go:build unix || windows

package fstools

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveRootEntryNeverRemovesDirectory(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	if err := removeRootEntry(root, "empty"); err == nil {
		t.Fatal("removeRootEntry removed a directory")
	}
	if info, err := os.Stat(empty); err != nil || !info.IsDir() {
		t.Fatalf("directory was affected: info=%v err=%v", info, err)
	}
}

func TestRemoveRootEntryUnlinksSymlinkWithoutTouchingTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	if err := removeRootEntry(root, "link.txt"); err != nil {
		t.Fatalf("removeRootEntry failed: %v", err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("symlink still exists: %v", err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "keep" {
		t.Fatalf("symlink target was affected: %q, %v", data, err)
	}
}
