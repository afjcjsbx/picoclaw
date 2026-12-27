//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package gatewayipc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Use a fixed short parent so even long home paths fit in sockaddr_un and the
// gateway and its clients agree on the endpoint across launch environments.
const socketParent = "/tmp"

func socketEndpoint(home string, create bool) (string, error) {
	path, err := filepath.EvalSymlinks(home)
	if err != nil {
		return "", fmt.Errorf("resolve gateway IPC home: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("stat gateway IPC home: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("gateway IPC home must be a directory")
	}

	parent, err := os.Stat(socketParent)
	if err != nil {
		return "", fmt.Errorf("stat gateway IPC socket parent: %w", err)
	}
	parentStat := parent.Sys().(*syscall.Stat_t)
	if !parent.IsDir() || parentStat.Uid != 0 ||
		(parent.Mode().Perm()&0o022 != 0 && parent.Mode()&os.ModeSticky == 0) {
		return "", errors.New("gateway IPC socket parent must be a trusted directory")
	}

	uid := os.Geteuid()
	owner := strconv.Itoa(uid)
	dir := filepath.Join(socketParent, "picoclaw-ipc-"+owner)
	if create {
		if err = os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("create gateway IPC socket directory: %w", err)
		}
	}
	info, err = os.Lstat(dir)
	if err != nil {
		return "", fmt.Errorf("stat gateway IPC socket directory: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 || int(info.Sys().(*syscall.Stat_t).Uid) != uid {
		return "", errors.New("gateway IPC socket directory must be private and owned by the current user")
	}
	return filepath.Join(dir, endpointKey(owner, path)+".sock"), nil
}

type lockedListener struct {
	*net.UnixListener
	lock      *os.File
	closeOnce sync.Once
	closeErr  error
}

func (l *lockedListener) Close() error {
	l.closeOnce.Do(func() {
		// UnixListener unlinks the socket before returning from Close.
		l.closeErr = errors.Join(l.UnixListener.Close(), l.lock.Close())
	})
	return l.closeErr
}

func listen(home string) (net.Listener, error) {
	path, err := socketEndpoint(home, true)
	if err != nil {
		return nil, err
	}
	lock, err := lockEndpoint(path + ".lock")
	if err != nil {
		return nil, err
	}
	if clearErr := clearStaleSocket(path); clearErr != nil {
		lock.Close()
		return nil, clearErr
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		lock.Close()
		if errors.Is(err, unix.EADDRINUSE) {
			return nil, fmt.Errorf("%w: %w", ErrInUse, err)
		}
		return nil, err
	}
	locked := &lockedListener{UnixListener: listener, lock: lock}
	if err := os.Chmod(path, 0o600); err != nil {
		locked.Close()
		return nil, fmt.Errorf("restrict gateway IPC socket permissions: %w", err)
	}
	return locked, nil
}

func lockEndpoint(path string) (*os.File, error) {
	// Keep the sidecar path stable across restarts. Unlinking a flock file would
	// let a contender take a lock on a different inode at the same path.
	fd, err := unix.Open(path, unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CREAT|unix.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open gateway IPC lock: %w", err)
	}
	lock := os.NewFile(uintptr(fd), path)
	info, err := lock.Stat()
	if err != nil {
		lock.Close()
		return nil, fmt.Errorf("stat gateway IPC lock: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 ||
		int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		lock.Close()
		return nil, errors.New("gateway IPC lock must be a private regular file owned by the current user")
	}
	for {
		err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		lock.Close()
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, fmt.Errorf("%w: %s", ErrInUse, path)
		}
		return nil, fmt.Errorf("lock gateway IPC endpoint: %w", err)
	}
	return lock, nil
}

func clearStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect gateway IPC socket: %w", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("gateway IPC socket path is occupied by a non-socket: %s", path)
	}

	// The lock excludes other PicoClaw listeners. Probe any socket created
	// without that lock, and remove it only when the kernel reports it is stale.
	conn, err := net.DialTimeout("unix", path, 250*time.Millisecond)
	if err == nil {
		conn.Close()
		return fmt.Errorf("%w: %s", ErrInUse, path)
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if !errors.Is(err, unix.ECONNREFUSED) {
		return fmt.Errorf("check existing gateway IPC socket: %w", err)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale gateway IPC socket: %w", err)
	}
	return nil
}

func dial(ctx context.Context, home string) (net.Conn, error) {
	path, err := socketEndpoint(home, false)
	if err != nil {
		return nil, err
	}
	return (&net.Dialer{}).DialContext(ctx, "unix", path)
}
