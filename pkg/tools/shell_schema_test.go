package tools

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestForegroundCapWordingAgrees keeps the model-facing text that mentions the
// foreground cap in step: the tool description, the timeout parameter and the
// note returned when a run is promoted must all quote the same number.
func TestForegroundCapWordingAgrees(t *testing.T) {
	capSeconds := fmt.Sprintf("%ds", int64(maxForegroundTimeout/time.Second))

	tool := &ExecTool{foregroundCap: maxForegroundTimeout}
	timeoutDescription, _ := tool.Parameters()["properties"].(map[string]any)["timeout"].(map[string]any)["description"].(string)

	for name, text := range map[string]string{
		"description":        execDescriptionFor("linux"),
		"timeout parameter":  timeoutDescription,
		"promotion (above)":  tool.foregroundPromotionNote(false, maxForegroundTimeout+time.Second),
		"promotion (no cap)": tool.foregroundPromotionNote(true, 0),
	} {
		require.True(t, strings.Contains(text, capSeconds), "%s does not mention %s: %q", name, capSeconds, text)
	}
}

func TestExecPromptDocumentsCriticalSemantics(t *testing.T) {
	desc := execDescriptionFor("linux")
	for _, want := range []string{
		"poll (check status, returns immediately)",
		"kill (terminate)",
		"send-keys (send keys to PTY)",
		"`timeout=0` (no timeout)",
		"wake_session=true",
		"never use `sleep` to wait",
	} {
		require.Contains(t, desc, want)
	}

	props, ok := (&ExecTool{}).Parameters()["properties"].(map[string]any)
	require.True(t, ok)
	paramDesc := func(name string) string {
		prop, ok := props[name].(map[string]any)
		require.True(t, ok, "missing parameter %s", name)
		text, ok := prop["description"].(string)
		require.True(t, ok, "parameter %s description is not a string", name)
		return text
	}
	require.Contains(t, paramDesc("data"), "required for write")
	require.Contains(t, paramDesc("timeout"), "0 (no timeout)")
	require.Contains(t, paramDesc("notify"), "promoted to background")
}
