//go:build !windows

package utils

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestKillLauncherProcessGroupKillsChildren(t *testing.T) {
	childPidFile := filepath.Join(t.TempDir(), "child.pid")
	script := fmt.Sprintf("trap '' TERM; sleep 30 & echo $! > %s; wait", childPidFile)
	cmd := exec.Command("sh", "-c", script)
	ApplyLauncherProcAttrs(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})

	childPID := waitForPIDFile(t, childPidFile)

	if err := KillLauncherProcessGroup(cmd); err != nil {
		t.Fatalf("KillLauncherProcessGroup() error = %v", err)
	}
	if err := cmd.Wait(); err != nil {
		// A killed process is expected to report an exit error.
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("Wait() error = %v", err)
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		err := syscall.Kill(childPID, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("child process %d survived process-group kill (err=%v)", childPID, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForPIDFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		raw, err := os.ReadFile(path)
		if err == nil {
			pid, parseErr := strconv.Atoi(strings.TrimSpace(string(raw)))
			if parseErr == nil && pid > 0 {
				return pid
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("child pid file %s was not written: %v", path, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
