package cliui

import (
	"fmt"
	"os"
)

// PrintVersion prints version, optional build info, and Go toolchain line.
func PrintVersion(logo, versionLine string, build, goVer string) {
	w := os.Stdout
	fmt.Fprintf(w, "%s %s\n", logo, paint(w, sgrRed, versionLine))
	if build != "" {
		fmt.Fprintf(w, "  %s %s\n", label(w, "Build:"), build)
	}
	if goVer != "" {
		fmt.Fprintf(w, "  %s %s\n", label(w, "Go:"), goVer)
	}
}
