//go:build !windows

package pid

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func lockPIDHandle(file *os.File) error {
	// POSIX record locks are available on AIX and Solaris and work on
	// filesystems that support fcntl but not flock. The caller holds pidMu
	// because record locks serialize processes, not goroutines.
	lock := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart, Len: 1}
	return unix.FcntlFlock(file.Fd(), unix.F_SETLK, &lock)
}

// isProcessRunning checks whether a process with the given PID is alive
// on Unix-like systems using signal(0).
func isProcessRunning(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// Signal(0) does not kill the process but checks existence on Unix.
	err = p.Signal(syscall.Signal(0))
	if err != nil {
		var errno syscall.Errno
		// EPERM means the process exists but we are not allowed to signal it.
		if !errors.As(err, &errno) || errno != syscall.EPERM {
			return false
		}
	}
	// On Linux, /proc/<pid> also exposes non-leader threads of a process.
	// A stale PID file from a previous boot can match a thread ID of the
	// live gateway (Tgid != Pid), making it look like a second gateway is
	// already running and blocking every restart. Only accept PIDs that
	// are thread group leaders.
	if status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid)); err == nil {
		if tgid, ok := procStatusTgid(status); ok {
			return tgid == pid
		}
	}
	return true
}

// procStatusTgid extracts the Tgid field from /proc/<pid>/status content.
func procStatusTgid(status []byte) (int, bool) {
	for _, line := range strings.Split(string(status), "\n") {
		value, found := strings.CutPrefix(line, "Tgid:")
		if !found {
			continue
		}
		tgid, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return 0, false
		}
		return tgid, true
	}
	return 0, false
}

// picoclawProcess reports whether the name matches and can be verified.
func picoclawProcess(pid int) (matches, verified bool) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return false, false
	}
	return strings.Contains(strings.TrimSpace(string(data)), "picoclaw"), true
}

func processStart(pid int) string {
	// Linux stat field 22 counts ticks since boot. The process name in
	// parentheses can itself contain spaces and closing parentheses.
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	line := string(stat)
	end := strings.LastIndexByte(line, ')')
	if end < 0 {
		return ""
	}
	fields := strings.Fields(line[end+1:])
	const start = 22 - 3
	if len(fields) <= start {
		return ""
	}
	return strings.TrimSpace(string(boot)) + "/" + fields[start]
}
