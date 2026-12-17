//go:build linux || darwin

package fstools

import "syscall"

func mkfifoForTest(path string) error {
	return syscall.Mkfifo(path, 0o600)
}
