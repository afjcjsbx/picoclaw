package cliui

import (
	"bytes"
	"io"
	"os"
	"regexp"
	"testing"

	"golang.org/x/term"
)

func init() {
	// Colors off by default so output is predictable plain text.
	Init(true)
}

// forceTerminal makes every *os.File look like a TTY and enables colors until
// the test ends.
func forceTerminal(t *testing.T) {
	t.Helper()
	isTerminal = func(int) bool { return true }
	Init(false)
	t.Cleanup(func() {
		isTerminal = term.IsTerminal
		Init(true)
	})
}

func TestPaint(t *testing.T) {
	f, err := os.Create(t.TempDir() + "/out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	if got := paint(f, sgrRed, "x"); got != "x" {
		t.Errorf("non-terminal file: got %q, want plain", got)
	}

	forceTerminal(t)
	if got, want := paint(f, sgrRed, "x"), "\x1b[1;31mx\x1b[0m"; got != want {
		t.Errorf("terminal file: got %q, want %q", got, want)
	}
	if got := paint(&bytes.Buffer{}, sgrRed, "x"); got != "x" {
		t.Errorf("non-file writer: got %q, want plain", got)
	}
	Init(true)
	if got := paint(f, sgrRed, "x"); got != "x" {
		t.Errorf("colors disabled: got %q, want plain", got)
	}
}

// TestColorsAreOnlyEscapes checks that coloring never changes the layout: the
// colored output with escapes stripped equals the plain output.
func TestColorsAreOnlyEscapes(t *testing.T) {
	server := MCPShowServer{Name: "s", Type: "stdio", Target: "cmd", Enabled: true}
	tools := []MCPShowTool{{Name: "t", Parameters: []MCPShowParam{{Name: "p", Type: "string", Required: true}}}}
	rows := []MCPListRow{{Name: "s", Type: "stdio", Target: "cmd", Status: "enabled"}}
	render := func(w io.Writer) {
		PrintMCPShow(w, server, tools, false)
		PrintMCPList(w, rows)
	}

	var plain bytes.Buffer
	render(&plain)

	forceTerminal(t)
	path := t.TempDir() + "/out"
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	render(f)
	f.Close()
	colored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Contains(colored, []byte("\x1b[")) {
		t.Fatal("expected escapes in terminal output")
	}
	stripped := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAll(colored, nil)
	if !bytes.Equal(stripped, plain.Bytes()) {
		t.Errorf("colored output differs from plain\ncolored: %q\nplain:   %q", stripped, plain.Bytes())
	}
}

func TestShowErrHint(t *testing.T) {
	cases := []struct {
		msg  string
		want bool
	}{
		// Cobra flag errors — should show hint
		{"unknown flag: --foo", true},
		{"unknown shorthand flag: 'f' in -f", true},
		{"flag needs an argument: --output", true},
		{"required flag(s) \"model\" not set", true},
		// Generic invalid-argument errors — should show hint
		{"invalid argument \"abc\" for --count", true},
		// usage: in message — should show hint
		{"bad input\nusage: picoclaw ...", true},
		// Should NOT false-positive on broad words
		{"connection flagged by remote", false},
		{"feature flag not set", false},
		{"invalid API key provided", false},
		{"authentication required", false},
		// Unrelated messages — no hint
		{"something went wrong", false},
		{"network timeout", false},
	}

	for _, tc := range cases {
		got := showErrHint(tc.msg)
		if got != tc.want {
			t.Errorf("showErrHint(%q) = %v, want %v", tc.msg, got, tc.want)
		}
	}
}
