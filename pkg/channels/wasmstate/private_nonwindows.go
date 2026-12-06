//go:build !windows

package wasmstate

import (
	"errors"
	"os"
)

func makePrivateDirectory(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("delivery state directory must be a directory")
	}
	return checkPrivateFile(info)
}

func checkPrivateFile(info os.FileInfo) error {
	if info.Mode().Perm()&0o077 != 0 {
		return errors.New("delivery state must be accessible only to its owner")
	}
	return nil
}
