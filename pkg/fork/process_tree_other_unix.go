//go:build !linux && !darwin && !windows

package fork

// descendantPIDs is unavailable on this platform; the process-group kill is
// still used as the fallback.
func descendantPIDs(root int) []int {
	return nil
}
