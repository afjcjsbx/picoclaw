package handoff

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func requireRealBrowser(t *testing.T) {
	t.Helper()
	if os.Getenv("PICOCLAW_REAL_BROWSER_TEST") != "1" {
		t.Skip("set PICOCLAW_REAL_BROWSER_TEST=1 to run real Chromium tests")
	}
	if _, err := findBrowserBinary(""); err != nil {
		t.Skipf("no browser available: %v", err)
	}
}

// evalString evaluates expr in the isolated browser's page.
func evalString(t *testing.T, s *browserSession, expr string) string {
	t.Helper()
	var res struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	if err := s.cdp.Call(context.Background(), "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
	}, &res); err != nil {
		t.Fatalf("Runtime.evaluate(%q): %v", expr, err)
	}
	return res.Result.Value
}

func waitForEval(t *testing.T, s *browserSession, expr, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	got := ""
	for time.Now().Before(deadline) {
		if got = evalString(t, s, expr); got == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s = %q, want %q", expr, got, want)
}

func TestStorageSeedAppliesOnlyToFirstDocument(t *testing.T) {
	requireRealBrowser(t)

	// Every page records the stored value it saw at load, then updates it, as an
	// app does when it refreshes an auth token.
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!doctype html><title>x</title><script>
document.title = location.pathname + ':' + localStorage.getItem('k');
localStorage.setItem('k', 'fresh');
</script>`)
	}))
	defer page.Close()

	browser, err := DefaultLauncher{}.Start(context.Background(), LaunchOptions{
		URL: page.URL + "/a",
		StorageScript: buildStorageScript(sourceStorageState{
			Origin: page.URL,
			LS:     map[string]string{"k": "old"},
		}),
	})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer browser.Close()
	session := browser.(*browserSession)

	waitForEval(t, session, "document.title", "/a:old")
	if err := session.cdp.Call(context.Background(), "Page.navigate", map[string]any{
		"url": page.URL + "/b",
	}, nil); err != nil {
		t.Fatal(err)
	}
	waitForEval(t, session, "document.title", "/b:fresh")
}
