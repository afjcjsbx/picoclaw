//go:build !windows

package handoff

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// Once the browser has crashed and been reaped, its pid can be reused. Closing
// the session must not signal that pid's process group.
func TestCloseDoesNotKillRecycledProcessGroupAfterBrowserExited(t *testing.T) {
	// The victim stands for an unrelated process group that now owns the pid.
	victim := exec.Command("sleep", "30")
	setProcessGroup(victim)
	if err := victim.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- victim.Wait() }()
	t.Cleanup(func() {
		_ = syscall.Kill(-victim.Process.Pid, syscall.SIGKILL)
		select {
		case <-exited:
		case <-time.After(2 * time.Second):
		}
	})

	stale, err := os.FindProcess(victim.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	close(reaped)
	session := &browserSession{
		cmd:      &exec.Cmd{Process: stale},
		waitDone: reaped,
		closed:   make(chan struct{}),
	}
	session.Close()

	select {
	case err := <-exited:
		t.Fatalf("Close() killed an unrelated process group: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
}
