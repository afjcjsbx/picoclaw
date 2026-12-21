package handoff

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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

func startRealBrowser(t *testing.T) *browserSession {
	t.Helper()
	return startRealBrowserPage(t, "<!doctype html><title>x</title>")
}

func startRealBrowserPage(t *testing.T, html string) *browserSession {
	t.Helper()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, html)
	}))
	t.Cleanup(page.Close)
	browser, err := DefaultLauncher{}.Start(context.Background(), LaunchOptions{URL: page.URL})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	t.Cleanup(browser.Close)
	return browser.(*browserSession)
}

func TestIsolatedBrowserHasNoNetworkDebugPort(t *testing.T) {
	requireRealBrowser(t)
	session := startRealBrowser(t)

	for _, arg := range session.cmd.Args {
		if strings.HasPrefix(arg, "--remote-debugging-port") {
			t.Fatalf("browser started with network debugging: %s", arg)
		}
	}
	if _, err := os.Stat(filepath.Join(session.tempDir, "DevToolsActivePort")); err == nil {
		t.Fatal("browser published a DevTools TCP port")
	}
}

func TestIsolatedBrowserExitsWhenControlPipeCloses(t *testing.T) {
	requireRealBrowser(t)
	session := startRealBrowser(t)

	// This is what the browser sees when the MCP server is killed: no cleanup
	// runs, the pipe just closes.
	session.cdp.Close()
	select {
	case <-session.waitDone:
	case <-time.After(10 * time.Second):
		t.Fatal("isolated browser kept running after its control pipe closed")
	}
}

// wsSpy records every WebSocket the page opens so a test can drop one the way a
// phone switching apps or an idle proxy would.
const wsSpy = `window.__socks = [];
(() => { const W = WebSocket;
  window.WebSocket = function (...a) { const s = new W(...a); window.__socks.push(s); return s; };
  Object.assign(window.WebSocket, { CONNECTING: 0, OPEN: 1, CLOSING: 2, CLOSED: 3 });
})();`

func TestHandoffPageReconnectsAndOnlyClaimsAcknowledgedDecisions(t *testing.T) {
	requireRealBrowser(t)
	h := startViewerHarness(t, 90)

	browser, err := DefaultLauncher{}.Start(context.Background(), LaunchOptions{
		URL: h.pageURL, StorageScript: wsSpy,
	})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	t.Cleanup(browser.Close)
	page := browser.(*browserSession)

	waitForEval(t, page, "String(window.__socks.length)+':'+window.__socks[0].readyState", "1:1")

	// The connection drops. Done pressed meanwhile must not claim success.
	// Read the status in the same task: the close event soon replaces it with the
	// reconnecting notice.
	status := evalString(t, page, `window.__socks[0].close();
document.getElementById('paid').click();
document.getElementById('status').textContent`)
	if !strings.Contains(status, "Not connected") {
		t.Fatalf("status after Done on a dead socket = %q, want a not-connected notice", status)
	}
	select {
	case ok := <-h.decisions:
		t.Fatalf("decision %v reached the server without a connection", ok)
	default:
	}

	// The page reconnects by itself.
	waitForEval(t, page, "String(window.__socks.length)+':'+window.__socks[1].readyState", "2:1")

	// Now Done goes through, and the page only claims it after the ack.
	evalString(t, page, "document.getElementById('paid').click(); ''")
	waitForEval(t, page, "document.getElementById('status').textContent",
		"Step marked as completed. Returning control…")
	select {
	case ok := <-h.decisions:
		if !ok {
			t.Fatal("decision = canceled, want confirmed")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("decision not delivered after reconnect")
	}
}

func TestSetCookiesKeepsValidCookiesAndCountsRejections(t *testing.T) {
	requireRealBrowser(t)
	session := startRealBrowser(t)

	// Network.setCookies fails the whole batch on one bad cookie ("Invalid
	// cookie fields"); a __Host- cookie without Secure is such a cookie.
	failed := setCookies(context.Background(), session.cdp, []json.RawMessage{
		json.RawMessage(`{"name":"good","value":"1","domain":"127.0.0.1","path":"/"}`),
		json.RawMessage(`{"name":"__Host-bad","value":"2","domain":"127.0.0.1","path":"/"}`),
	})
	if failed != 1 {
		t.Fatalf("failed = %d, want 1", failed)
	}
	var got struct {
		Cookies []struct {
			Name string `json:"name"`
		} `json:"cookies"`
	}
	if err := session.cdp.Call(context.Background(), "Network.getCookies", map[string]any{
		"urls": []string{"http://127.0.0.1/"},
	}, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Cookies) != 1 || got.Cookies[0].Name != "good" {
		t.Fatalf("stored cookies = %+v, want only good", got.Cookies)
	}
}

// A viewer can connect the moment the handoff starts; the first
// Page.startScreencast must not fail while the committed page is still
// attaching.
func TestStartScreencastRightAfterLaunch(t *testing.T) {
	requireRealBrowser(t)
	for i := 0; i < 8; i++ {
		session := startRealBrowser(t)
		if err := session.StartScreencast(); err != nil {
			t.Fatalf("launch %d: StartScreencast() error = %v", i, err)
		}
		session.StopScreencast()
		session.Close()
	}
}

// A 3-D Secure spinner repaints continuously. With no viewer the browser must
// stop encoding after a couple of frames, and with a fast viewer it must stay
// well under the display rate: every JPEG costs CPU on what may be a small host.
func TestScreencastIsThrottledByTheViewer(t *testing.T) {
	requireRealBrowser(t)
	session := startRealBrowserPage(t, `<!doctype html><title>spin</title>
<script>let n = 0;
(function tick() { document.documentElement.style.background = 'hsl(' + (n++ * 7 % 360) + ',80%,50%)'; requestAnimationFrame(tick); })();
</script>`)

	var browserFrames atomic.Int64
	session.cdp.onEvent("Page.screencastFrame", func(params json.RawMessage) {
		browserFrames.Add(1)
		session.handleScreencastFrame(params)
	})
	if err := session.StartScreencast(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.StopScreencast)

	time.Sleep(time.Second) // nobody is watching
	t.Logf("no viewer: browser produced %d frames in 1s", browserFrames.Load())
	if got := browserFrames.Load(); got > 3 {
		t.Fatalf("browser produced %d frames in 1s with no viewer, want at most the ones in flight", got)
	}

	// A viewer that drains as fast as it can still gets a steady stream, capped.
	received := 0
	start := time.Now()
	for time.Since(start) < 2*time.Second {
		select {
		case frame := <-session.Frames():
			if len(frame) < 2 || frame[0] != 0xff || frame[1] != 0xd8 {
				t.Fatalf("frame is not a JPEG: % x", frame[:min(len(frame), 4)])
			}
			received++
		case <-time.After(time.Second):
			t.Fatalf("stream stalled after %d frames", received)
		}
	}
	t.Logf("fast viewer: %d frames in 2s", received)
	if received < 20 || received > 80 {
		t.Fatalf("%d frames in 2s, want a steady stream capped well under 60fps (20..80)", received)
	}
}
