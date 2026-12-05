//go:build windows

package evolution

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// acquireProcessFileLock serializes state read-modify-write operations across
// processes (for example a manual --cold-path run while the gateway is live).
func acquireProcessFileLock(path string) (func(), error) {
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open state lock: %w", err)
	}
	var overlapped windows.Overlapped
	if err := windows.LockFileEx(
		windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK,
		0,
		1,
		0,
		&overlapped,
	); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock state file: %w", err)
	}
	return func() {
		_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &overlapped)
		_ = f.Close()
	}, nil
}
