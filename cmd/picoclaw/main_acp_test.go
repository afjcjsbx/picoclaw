//go:build acp

package main

import (
	"bytes"
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestACPStdoutHygiene(t *testing.T) {
	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestACPStdoutHelper$")
	command.Env = append(os.Environ(),
		"PICOCLAW_ACP_HELPER=1",
		"PICOCLAW_HOME="+t.TempDir(),
	)
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	_ = command.Run()
	if stdout.Len() != 0 {
		t.Fatalf("ACP helper wrote non-protocol stdout: %q", stdout.String())
	}
}

func TestACPStdoutHelper(t *testing.T) {
	if os.Getenv("PICOCLAW_ACP_HELPER") != "1" {
		return
	}
	os.Args = []string{"picoclaw", "acp"}
	main()
}

func TestACPCommandUsesStdioProtocolOutput(t *testing.T) {
	assert.True(t, machineOutputRequested([]string{"acp"}))
}
