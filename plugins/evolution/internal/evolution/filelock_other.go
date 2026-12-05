//go:build !unix && !windows

package evolution

// acquireProcessFileLock is a no-op on platforms without a portable advisory
// file lock.
func acquireProcessFileLock(string) (func(), error) {
	return func() {}, nil
}
