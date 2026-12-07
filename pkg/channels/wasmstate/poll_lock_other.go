//go:build !unix && !windows

package wasmstate

import "os"

func lockPollFile(*os.File) error {
	return os.ErrInvalid
}
