//go:build !linux && !darwin

package fstools

import "errors"

func mkfifoForTest(string) error {
	return errors.New("mkfifo unsupported on this platform")
}
