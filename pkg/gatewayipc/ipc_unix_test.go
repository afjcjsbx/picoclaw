//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package gatewayipc

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Cleanup(func() {
		path, err := socketEndpoint(home, false)
		if err == nil {
			os.Remove(path + ".lock")
		}
	})
	return home
}

func TestUnixStaleAndActiveSocket(t *testing.T) {
	home := testHome(t)
	path, err := socketEndpoint(home, true)
	if err != nil {
		t.Fatal(err)
	}
	active, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	active.SetUnlinkOnClose(false)
	t.Cleanup(func() { os.Remove(path) })

	listener, err := Listen(home)
	if listener != nil {
		listener.Close()
	}
	if !errors.Is(err, ErrInUse) {
		t.Fatalf("listen on active socket returned %v", err)
	}

	if err = active.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := Listen(home)
	if err != nil {
		t.Fatalf("recover stale socket: %v", err)
	}
	defer restarted.Close()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %v", info.Mode())
	}
}

func TestUnixPreservesOtherFilesAtEndpoint(t *testing.T) {
	home := testHome(t)
	path, err := socketEndpoint(home, true)
	if err != nil {
		t.Fatal(err)
	}
	if writeErr := os.WriteFile(path, []byte("keep this"), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	t.Cleanup(func() { os.Remove(path) })

	listener, err := Listen(home)
	if listener != nil {
		listener.Close()
	}
	if err == nil {
		t.Fatal("listener replaced a non-socket path")
	}
	content, err := os.ReadFile(path)
	if err != nil || string(content) != "keep this" {
		t.Fatalf("original file = %q, error %v", content, err)
	}
}

func TestUnixLongHomeAndSymlink(t *testing.T) {
	home := filepath.Join(testHome(t), strings.Repeat("LongHome", 20))
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	path, err := socketEndpoint(home, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(path + ".lock") })
	link := filepath.Join(t.TempDir(), "alias")
	if linkErr := os.Symlink(home, link); linkErr != nil {
		t.Fatal(linkErr)
	}
	want, err := Listen(home)
	if err != nil {
		t.Fatal(err)
	}
	defer want.Close()

	alias, err := Listen(link)
	if alias != nil {
		alias.Close()
	}
	if !errors.Is(err, ErrInUse) {
		t.Fatalf("listen using alias of the active home returned %v", err)
	}
}
