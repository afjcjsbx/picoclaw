package cliui

import (
	"fmt"
	"os"
)

// PrintOnboardComplete prints the post-onboard “ready” message and next steps.
func PrintOnboardComplete(logo string, encrypt bool, configPath string) {
	w := os.Stdout
	fmt.Fprintf(w, "\n%s %s\n", logo, paint(w, sgrRed, "picoclaw is ready!"))
	fmt.Fprintln(w, "\n"+label(w, "Next steps:"))
	if encrypt {
		fmt.Fprintln(w, "  1. Set your encryption passphrase before starting picoclaw:")
		fmt.Fprintln(w, "       export PICOCLAW_KEY_PASSPHRASE=<your-passphrase>   # Linux/macOS")
		fmt.Fprintln(w, "       set PICOCLAW_KEY_PASSPHRASE=<your-passphrase>      # Windows cmd")
		fmt.Fprintln(w, "")
		fmt.Fprintln(w, "  2. Add your API key to", configPath)
	} else {
		fmt.Fprintln(w, "  1. Add your API key to", configPath)
	}
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "     Recommended:")
	fmt.Fprintln(w, "     - OpenRouter: https://openrouter.ai/keys (access 100+ models)")
	fmt.Fprintln(w, "     - Ollama:     https://ollama.com (local, free)")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "     See README.md for 17+ supported providers.")
	fmt.Fprintln(w, "")
	if encrypt {
		fmt.Fprintln(w, "  3. Chat: picoclaw agent -m \"Hello!\"")
	} else {
		fmt.Fprintln(w, "  2. Chat: picoclaw agent -m \"Hello!\"")
	}
}
