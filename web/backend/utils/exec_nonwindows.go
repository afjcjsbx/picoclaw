//go:build !windows

package utils

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// LauncherExecCommand creates an exec.Cmd. On non-Windows platforms, this is
// a simple wrapper around exec.Command.
func LauncherExecCommand(name string, args ...string) *exec.Cmd {
	return exec.Command(name, args...)
}

// ApplyLauncherProcAttrs puts launcher-managed children in their own process
// group. Normal shutdown still signals the gateway process directly; the group
// is used only to force-kill the whole subtree when a restart times out.
func ApplyLauncherProcAttrs(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// KillLauncherProcessGroup force-kills the process group of a launcher-managed
// child, falling back to the process itself when it is not a group leader.
func KillLauncherProcessGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	groupErr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if groupErr == nil {
		return nil
	}

	killErr := cmd.Process.Kill()
	if killErr == nil || errors.Is(killErr, os.ErrProcessDone) {
		return nil
	}
	if errors.Is(groupErr, syscall.ESRCH) {
		// The process existed but was not a group leader; report the direct
		// kill error instead of a misleading group lookup failure.
		return killErr
	}
	return errors.Join(groupErr, killErr)
}
