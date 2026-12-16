//go:build no_mcp

package mcp

import (
	"errors"
	"strings"
	"testing"

	picomcp "github.com/afjcjsbx/picoclaw/pkg/mcp"
)

func TestNewMCPCommandIsUnsupportedPlaceholder(t *testing.T) {
	cmd := NewMCPCommand()
	if !cmd.Hidden {
		t.Fatal("placeholder mcp command should be hidden")
	}
	err := cmd.RunE(cmd, nil)
	if !errors.Is(err, picomcp.ErrUnsupported) {
		t.Fatalf("RunE() error = %v, want ErrUnsupported", err)
	}
	if !strings.Contains(err.Error(), "no_mcp") {
		t.Fatalf("RunE() error = %q, want it to mention no_mcp", err)
	}
}
