package internal

import (
	"errors"
	"testing"
)

func TestNewUnsupportedPlaceholderCommand(t *testing.T) {
	wantErr := errors.New("feature excluded")
	cmd := NewUnsupportedPlaceholderCommand("feature", wantErr)

	if cmd.Use != "feature" {
		t.Fatalf("Use = %q, want %q", cmd.Use, "feature")
	}
	if !cmd.Hidden {
		t.Fatal("placeholder command should be hidden")
	}
	if !cmd.DisableFlagParsing {
		t.Fatal("placeholder command should disable flag parsing")
	}
	if err := cmd.RunE(cmd, []string{"--unknown"}); !errors.Is(err, wantErr) {
		t.Fatalf("RunE() error = %v, want %v", err, wantErr)
	}
}
