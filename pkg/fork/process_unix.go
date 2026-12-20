//go:build !windows

package fork

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"time"
)

const (
	descendantScanAttempts = 5
	descendantScanDelay    = 10 * time.Millisecond
)

func prepareCommand(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func terminateProcess(cmd *exec.Cmd, done <-chan struct{}, grace time.Duration) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	default:
	}

	pid := cmd.Process.Pid
	if pid <= 0 {
		return nil
	}

	// Ask the whole process tree to exit gracefully first so the gateway can
	// release listeners and remove its state.
	descendants := descendantPIDs(pid)
	for _, d := range descendants {
		_ = syscall.Kill(d, syscall.SIGTERM)
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	_ = syscall.Kill(pid, syscall.SIGTERM)

	if grace <= 0 {
		grace = time.Second
	}
	timer := time.NewTimer(grace)
	select {
	case <-done:
		timer.Stop()
		return nil
	case <-timer.C:
	}

	// Force kill descendants (including those that changed process group),
	// the group, and the child itself.
	for attempt := 0; attempt < descendantScanAttempts; attempt++ {
		more := descendantPIDs(pid)
		if len(more) == 0 {
			break
		}
		for _, d := range more {
			_ = syscall.Kill(d, syscall.SIGKILL)
		}
		time.Sleep(descendantScanDelay)
	}
	groupErr := syscall.Kill(-pid, syscall.SIGKILL)
	procErr := syscall.Kill(pid, syscall.SIGKILL)
	if groupErr != nil && procErr != nil &&
		!errors.Is(groupErr, syscall.ESRCH) && !errors.Is(procErr, syscall.ESRCH) {
		// The process may have exited between the signal and the check.
		select {
		case <-done:
			return nil
		default:
			return fmt.Errorf("failed to kill fork child %d: %w", pid, errors.Join(groupErr, procErr))
		}
	}

	killWait := time.NewTimer(2 * time.Second)
	defer killWait.Stop()
	select {
	case <-done:
		return nil
	case <-killWait.C:
		return fmt.Errorf("fork child %d did not exit after SIGKILL", pid)
	}
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	return errors.Is(err, syscall.EPERM)
}

// descendantsFromParentMap returns all descendants of root, deepest first.
func descendantsFromParentMap(root int, parent map[int]int) []int {
	if len(parent) == 0 {
		return nil
	}
	children := make(map[int][]int, len(parent))
	for pid, ppid := range parent {
		children[ppid] = append(children[ppid], pid)
	}
	seen := map[int]bool{root: true}
	current := []int{root}
	var levels [][]int
	for len(current) > 0 {
		var next []int
		for _, pid := range current {
			for _, child := range children[pid] {
				if seen[child] {
					continue
				}
				seen[child] = true
				next = append(next, child)
			}
		}
		if len(next) > 0 {
			levels = append(levels, next)
		}
		current = next
	}
	var descendants []int
	for i := len(levels) - 1; i >= 0; i-- {
		descendants = append(descendants, levels[i]...)
	}
	return descendants
}
