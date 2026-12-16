//go:build linux

package isolation

import (
	"fmt"
	"strings"
)

const linuxNamespaceUnsupportedMarker = "Creating new namespace failed"

// isLinuxNamespaceUnsupported reports whether bwrap output indicates that the
// running kernel does not support the requested namespace.
func isLinuxNamespaceUnsupported(output []byte) bool {
	return strings.Contains(string(output), linuxNamespaceUnsupportedMarker)
}

// probeLinuxPIDNamespace checks whether bwrap can run a process in its own
// PID namespace with a fresh /proc mount on this host/container.
//
// A kernel without namespace support rejects --unshare-pid. In that case the
// fallback is to keep the mount namespace and filesystem view provided by
// bubblewrap, omit --unshare-pid, and verify that a fresh /proc mount still
// works in the host PID namespace. The returned bool reports whether PID
// namespace isolation is available; a nil error means bubblewrap can run with
// or without the namespace.
//
// The probe uses --unshare-pid --proc /proc together because they must work
// as a pair at runtime. Docker's default masked /proc blocks the fresh mount
// with EPERM unless the container is started with
// --security-opt systempaths=unconfined.
func probeLinuxPIDNamespace(bwrapPath string, run func(string, ...string) ([]byte, error)) (bool, error) {
	output, err := run(bwrapPath,
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--unshare-pid",
		"--proc", "/proc",
		"--", "true",
	)
	if err == nil {
		return true, nil
	}
	if !isLinuxNamespaceUnsupported(output) {
		return false, pidNamespaceProbeError(err, strings.TrimSpace(string(output)))
	}

	// Kernel lacks namespace support: verify that the fallback path can still
	// mount a fresh /proc without --unshare-pid before accepting it.
	fallbackOutput, fallbackErr := run(bwrapPath,
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--proc", "/proc",
		"--", "true",
	)
	if fallbackErr != nil {
		return false, pidNamespaceProbeError(fallbackErr, strings.TrimSpace(string(fallbackOutput)))
	}
	return false, nil
}

func pidNamespaceProbeError(err error, output string) error {
	// Docker masks /proc by default; bwrap cannot mount a fresh procfs inside
	// the PID namespace and exits with "Can't mount proc on /proc: Operation
	// not permitted". The kernel reports EPERM on the proc mount step.
	return fmt.Errorf(
		"bwrap PID namespace probe failed (%w: %s); "+
			"a fresh /proc inside the sandbox requires an unmasked /proc.\n"+
			"Docker fix:        add --security-opt systempaths=unconfined to docker run\n"+
			"Kubernetes fix:    set securityContext.procMount: Unmasked (requires user-namespace support)\n"+
			"Disable isolation: set \"isolation.enabled\": false in config.json "+
			"(disables all filesystem isolation; child processes can read/write more host files)",
		err,
		output,
	)
}
