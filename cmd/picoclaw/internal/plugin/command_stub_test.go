//go:build no_mcp

package plugin

import (
	"errors"
	"strings"
	"testing"
)

func TestNewPluginCommandIsUnsupportedPlaceholder(t *testing.T) {
	cmd := NewPluginCommand()
	if !cmd.Hidden {
		t.Fatal("placeholder plugin command should be hidden")
	}
	err := cmd.RunE(cmd, nil)
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("RunE() error = %v, want ErrUnsupported", err)
	}
	if !strings.Contains(err.Error(), "no_mcp") {
		t.Fatalf("RunE() error = %q, want it to mention no_mcp", err)
	}
}
