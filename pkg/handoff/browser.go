package handoff

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	handoffViewportWidth  = 1280
	handoffViewportHeight = 720
	browserReadyTimeout   = 10 * time.Second
	browserPollInterval   = 50 * time.Millisecond
	browserStopTimeout    = 3 * time.Second
	maxTextInputRunes     = 4096
)

// MouseEvent is a normalized pointer event from the handoff view.
type MouseEvent struct {
	Kind       string // down, up, move
	X          float64
	Y          float64
	Button     string // left, right, middle
	Buttons    int
	ClickCount int
}

// Browser is one isolated browser controlled by PicoClaw.
type Browser interface {
	StartScreencast() error
	StopScreencast()
	Frames() <-chan []byte
	URLUpdates() <-chan string
	CurrentURL() string
	Mouse(ctx context.Context, ev MouseEvent) error
	Wheel(ctx context.Context, x, y, dx, dy float64) error
	Text(ctx context.Context, text string) error
	Key(ctx context.Context, key string) error
	Close()
}

// LaunchOptions describes the isolated browser to start.
type LaunchOptions struct {
	URL           string
	Cookies       []json.RawMessage
	StorageScript string
	BrowserPath   string
	BrowserArgs   []string
}

// Launcher starts an isolated browser. It is an interface so tests can supply
// a lightweight fake without spawning Chromium.
type Launcher interface {
	Start(ctx context.Context, opts LaunchOptions) (Browser, error)
}

// DefaultLauncher launches a local headless Chromium/Chrome binary.
type DefaultLauncher struct{}

func (DefaultLauncher) Start(ctx context.Context, opts LaunchOptions) (Browser, error) {
	return startChromium(ctx, opts)
}

var _ Launcher = DefaultLauncher{}

type browserSession struct {
	cdp       *cdpClient
	cmd       *exec.Cmd
	cancel    context.CancelFunc
	waitDone  chan struct{}
	waitErr   error
	tempDir   string
	frameCh   chan []byte
	urlCh     chan string
	closed    chan struct{}
	closeOnce sync.Once

	urlMu      sync.Mutex
	currentURL string
}

func startChromium(ctx context.Context, opts LaunchOptions) (*browserSession, error) {
	browserPath, err := findBrowserBinary(opts.BrowserPath)
	if err != nil {
		return nil, err
	}
	tempDir, err := os.MkdirTemp("", "picoclaw-handoff-")
	if err != nil {
		return nil, fmt.Errorf("create isolated browser profile: %w", err)
	}
	cleanupDir := func() { _ = os.RemoveAll(tempDir) }
	for _, sub := range []string{"config", "cache", "run"} {
		if err = os.MkdirAll(filepath.Join(tempDir, sub), 0o700); err != nil {
			cleanupDir()
			return nil, fmt.Errorf("prepare isolated browser profile: %w", err)
		}
	}

	args := make([]string, 0, len(opts.BrowserArgs)+16)
	args = append(args, "--headless=new",
		"--remote-debugging-port=0",
		"--remote-debugging-address=127.0.0.1",
		"--user-data-dir="+tempDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-component-update",
		"--disable-sync",
		"--disable-extensions",
		"--disable-default-apps",
		"--disable-dev-shm-usage",
		"--hide-scrollbars",
		"--window-size=1280,720",
		"--force-device-scale-factor=1",
	)
	args = append(args, opts.BrowserArgs...)
	args = append(args, "about:blank")

	procCtx, procCancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(procCtx, browserPath, args...)
	cmd.Env = isolatedBrowserEnv(tempDir)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	cmd.Stdin = nil
	setProcessGroup(cmd)
	if err = cmd.Start(); err != nil {
		procCancel()
		cleanupDir()
		return nil, fmt.Errorf("start isolated browser: %w", err)
	}
	waitDone := make(chan struct{})
	session := &browserSession{
		cmd:      cmd,
		cancel:   procCancel,
		waitDone: waitDone,
		tempDir:  tempDir,
		frameCh:  make(chan []byte, 1),
		urlCh:    make(chan string, 1),
		closed:   make(chan struct{}),
	}
	go func() {
		session.waitErr = cmd.Wait()
		close(waitDone)
	}()
	abort := func() {
		session.Close()
	}

	port, err := waitDevToolsPort(ctx, tempDir, browserReadyTimeout, waitDone)
	if err != nil {
		abort()
		return nil, err
	}
	targetURL, wsURL, err := findPageTarget(ctx, port)
	if err != nil {
		abort()
		return nil, err
	}
	_ = targetURL
	cdp, err := dialCDP(ctx, wsURL)
	if err != nil {
		abort()
		return nil, err
	}
	session.cdp = cdp
	session.currentURL = opts.URL
	cdp.onEvent("Page.screencastFrame", session.handleScreencastFrame)
	cdp.onEvent("Page.frameNavigated", session.handleFrameNavigated)
	cdp.onEvent("Page.navigatedWithinDocument", session.handleNavigatedWithinDocument)

	if err := cdp.Call(ctx, "Page.enable", nil, nil); err != nil {
		abort()
		return nil, err
	}
	if err := cdp.Call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width":             handoffViewportWidth,
		"height":            handoffViewportHeight,
		"deviceScaleFactor": 1,
		"mobile":            false,
	}, nil); err != nil {
		abort()
		return nil, err
	}
	if len(opts.Cookies) > 0 {
		_ = cdp.Call(ctx, "Network.enable", nil, nil)
		if err := cdp.Call(ctx, "Network.setCookies", map[string]any{
			"cookies": opts.Cookies,
		}, nil); err != nil {
			abort()
			return nil, fmt.Errorf("copy page session cookies: %w", err)
		}
	}
	seedID := ""
	if strings.TrimSpace(opts.StorageScript) != "" {
		var added struct {
			Identifier string `json:"identifier"`
		}
		_ = cdp.Call(ctx, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
			"source": opts.StorageScript,
		}, &added)
		seedID = added.Identifier
	}
	frameNav := cdp.waitEvent("Page.frameNavigated")
	var navResult struct {
		ErrorText string `json:"errorText"`
	}
	if err := cdp.Call(ctx, "Page.navigate", map[string]any{"url": opts.URL}, &navResult); err != nil {
		cdp.cancelWait("Page.frameNavigated", frameNav)
		abort()
		return nil, err
	}
	if strings.TrimSpace(navResult.ErrorText) != "" {
		cdp.cancelWait("Page.frameNavigated", frameNav)
		abort()
		return nil, fmt.Errorf("navigation to handoff page failed: %s", navResult.ErrorText)
	}
	// Wait for the new document to commit before returning. Page.startScreencast
	// is rejected with "Not attached to an active page" until the navigation
	// has committed.
	navTimer := time.NewTimer(10 * time.Second)
	committed := false
	for !committed {
		select {
		case params, ok := <-frameNav:
			if !ok {
				cdp.cancelWait("Page.frameNavigated", frameNav)
				navTimer.Stop()
				abort()
				return nil, errors.New("isolated browser closed while navigating")
			}
			var ev enNavigatedEvent
			if json.Unmarshal(params, &ev) == nil && ev.Frame.ParentID == "" &&
				ev.Frame.URL != "" && ev.Frame.URL != "about:blank" {
				committed = true
				continue
			}
			// Ignore intermediate/blank frames and keep waiting.
			// Re-register is unnecessary: only one edge-triggered event list
			// exists, so install a fresh waiter for the next frame event.
			frameNav = cdp.waitEvent("Page.frameNavigated")
		case <-navTimer.C:
			cdp.cancelWait("Page.frameNavigated", frameNav)
			// A slow page may still commit shortly; the viewer will surface any
			// screencast failure, so don't fail the whole handoff here.
			committed = true
		case <-ctx.Done():
			cdp.cancelWait("Page.frameNavigated", frameNav)
			navTimer.Stop()
			abort()
			return nil, ctx.Err()
		}
	}
	navTimer.Stop()
	if seedID != "" {
		// Seed storage only into the first document. Left registered, the script
		// would run on every later navigation and overwrite keys the page has
		// updated since (auth, session or CSRF tokens after a login redirect).
		_ = cdp.Call(ctx, "Page.removeScriptToEvaluateOnNewDocument", map[string]any{
			"identifier": seedID,
		}, nil)
	}
	return session, nil
}

func isolatedBrowserEnv(tempDir string) []string {
	// Never inherit PicoClaw's API keys or secrets. Keep only the minimal
	// environment Chromium needs, with every writable home redirected to the
	// disposable profile.
	path := os.Getenv("PATH")
	browserHome := tempDir
	if runtime.GOOS == "darwin" {
		// macOS Chromium needs the real user home to bring up its headless
		// DevTools listener, even with a disposable --user-data-dir.
		if realHome := strings.TrimSpace(os.Getenv("HOME")); realHome != "" {
			browserHome = realHome
		}
	}
	env := []string{
		"HOME=" + browserHome,
		"TMPDIR=" + tempDir,
		"XDG_CONFIG_HOME=" + filepath.Join(tempDir, "config"),
		"XDG_CACHE_HOME=" + filepath.Join(tempDir, "cache"),
		"XDG_RUNTIME_DIR=" + filepath.Join(tempDir, "run"),
		"LANG=C.UTF-8",
	}
	if path != "" {
		env = append(env, "PATH="+path)
	}
	// macOS Chromium needs the CoreFoundation text encoding variable to bring
	// up its headless DevTools listener; it is locale metadata, not a secret.
	for _, key := range []string{"__CF_USER_TEXT_ENCODING", "USER", "LOGNAME"} {
		if value := os.Getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func findBrowserBinary(configured string) (string, error) {
	configured = strings.TrimSpace(configured)
	if configured != "" {
		if resolved, err := exec.LookPath(configured); err == nil {
			return resolved, nil
		}
		if info, err := os.Stat(configured); err == nil && !info.IsDir() {
			return configured, nil
		}
		return "", fmt.Errorf("browser_path %q is not executable", configured)
	}
	for _, name := range []string{
		"chromium", "chromium-browser", "google-chrome", "google-chrome-stable",
		"chrome", "microsoft-edge", "msedge",
	} {
		if resolved, err := exec.LookPath(name); err == nil {
			return resolved, nil
		}
	}
	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		candidates = []string{
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/opt/homebrew/bin/chromium",
			"/usr/local/bin/chromium",
		}
	case "windows":
		for _, base := range []string{
			os.Getenv("ProgramFiles"),
			os.Getenv("ProgramFiles(x86)"),
			os.Getenv("LOCALAPPDATA"),
		} {
			if base == "" {
				continue
			}
			candidates = append(candidates,
				filepath.Join(base, `Google\Chrome\Application\chrome.exe`),
				filepath.Join(base, `Chromium\Application\chrome.exe`),
				filepath.Join(base, `Microsoft\Edge\Application\msedge.exe`),
			)
		}
	default:
		candidates = []string{
			"/usr/bin/chromium",
			"/usr/bin/chromium-browser",
			"/usr/bin/google-chrome",
			"/snap/bin/chromium",
		}
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	return "", errors.New("no Chromium/Chrome binary found; set tools.browser_handoff.browser_path")
}

func waitDevToolsPort(
	ctx context.Context,
	tempDir string,
	timeout time.Duration,
	waitDone <-chan struct{},
) (int, error) {
	portFile := filepath.Join(tempDir, "DevToolsActivePort")
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(browserPollInterval)
	defer ticker.Stop()
	for {
		if data, err := os.ReadFile(portFile); err == nil {
			lines := strings.Split(string(data), "\n")
			if len(lines) > 0 {
				if port, err := strconv.Atoi(strings.TrimSpace(lines[0])); err == nil && port > 0 && port <= 65535 {
					return port, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-waitDone:
			return 0, errors.New("isolated browser exited before exposing CDP")
		case <-timer.C:
			return 0, errors.New("isolated browser did not start in time")
		case <-ticker.C:
		}
	}
}

func directHTTPClient(timeout time.Duration) *http.Client {
	transport := &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   timeout,
			KeepAlive: 30 * time.Second,
		}).DialContext,
	}
	return &http.Client{Timeout: timeout, Transport: transport}
}

type cdpTarget struct {
	ID                   string `json:"id"`
	Type                 string `json:"type"`
	URL                  string `json:"url"`
	Title                string `json:"title"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

func listCDPTargets(ctx context.Context, port int) ([]cdpTarget, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"http://127.0.0.1:"+strconv.Itoa(port)+"/json/list", nil)
	if err != nil {
		return nil, err
	}
	resp, err := directHTTPClient(5 * time.Second).Do(req)
	if err != nil {
		return nil, fmt.Errorf("query isolated browser targets: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("isolated browser targets: HTTP %d", resp.StatusCode)
	}
	var targets []cdpTarget
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&targets); err != nil {
		return nil, fmt.Errorf("decode isolated browser targets: %w", err)
	}
	return targets, nil
}

func findPageTarget(ctx context.Context, port int) (string, string, error) {
	targets, err := listCDPTargets(ctx, port)
	if err != nil {
		return "", "", err
	}
	for _, target := range targets {
		if target.Type != "page" || target.WebSocketDebuggerURL == "" {
			continue
		}
		if _, ok := loopbackWSURL(target.WebSocketDebuggerURL); !ok {
			return "", "", errors.New("isolated browser exposed a non-loopback CDP websocket")
		}
		return target.URL, target.WebSocketDebuggerURL, nil
	}
	return "", "", errors.New("isolated browser has no page target")
}

func loopbackWSURL(raw string) (string, bool) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed == nil || parsed.Host == "" {
		return "", false
	}
	if !strings.EqualFold(parsed.Scheme, "ws") && !strings.EqualFold(parsed.Scheme, "wss") {
		return "", false
	}
	if !isLoopbackHost(strings.ToLower(parsed.Hostname())) {
		return "", false
	}
	return parsed.String(), true
}

func isLoopbackHost(host string) bool {
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *browserSession) handleScreencastFrame(params json.RawMessage) {
	var frame struct {
		Data      string `json:"data"`
		SessionID int    `json:"sessionId"`
	}
	if err := json.Unmarshal(params, &frame); err != nil || frame.Data == "" {
		return
	}
	s.cdp.notify("Page.screencastFrameAck", map[string]any{"sessionId": frame.SessionID})
	decoded, err := base64.StdEncoding.DecodeString(frame.Data)
	if err != nil || len(decoded) == 0 {
		return
	}
	// Keep only the newest frame for a slow viewer.
	select {
	case s.frameCh <- decoded:
	default:
		select {
		case <-s.frameCh:
		default:
		}
		select {
		case s.frameCh <- decoded:
		default:
		}
	}
}

func (s *browserSession) updateURL(raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	s.urlMu.Lock()
	if s.currentURL == raw {
		s.urlMu.Unlock()
		return
	}
	s.currentURL = raw
	s.urlMu.Unlock()
	select {
	case s.urlCh <- raw:
	default:
		select {
		case <-s.urlCh:
		default:
		}
		select {
		case s.urlCh <- raw:
		default:
		}
	}
}

func (s *browserSession) handleFrameNavigated(params json.RawMessage) {
	var ev enNavigatedEvent
	if err := json.Unmarshal(params, &ev); err != nil {
		return
	}
	if ev.Frame.ParentID == "" && ev.Frame.URL != "" {
		s.updateURL(ev.Frame.URL)
	}
}

type enNavigatedEvent struct {
	Frame struct {
		URL      string `json:"url"`
		ParentID string `json:"parentId"`
	} `json:"frame"`
}

func (s *browserSession) handleNavigatedWithinDocument(params json.RawMessage) {
	var ev struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(params, &ev); err == nil && ev.URL != "" {
		s.updateURL(ev.URL)
	}
}

func (s *browserSession) StartScreencast() error {
	ctx := context.Background()
	return s.cdp.Call(ctx, "Page.startScreencast", map[string]any{
		"format":        "jpeg",
		"quality":       55,
		"maxWidth":      handoffViewportWidth,
		"maxHeight":     handoffViewportHeight,
		"everyNthFrame": 1,
	}, nil)
}

func (s *browserSession) StopScreencast() {
	if s.cdp != nil {
		_ = s.cdp.Call(context.Background(), "Page.stopScreencast", nil, nil)
	}
}

func (s *browserSession) Frames() <-chan []byte { return s.frameCh }

func (s *browserSession) URLUpdates() <-chan string { return s.urlCh }

func (s *browserSession) CurrentURL() string {
	s.urlMu.Lock()
	defer s.urlMu.Unlock()
	return s.currentURL
}

// ExportState reads origin-scoped cookies for targetURL and the current page's
// storage from the isolated browser so they can be copied back to the agent
// browser after user confirmation. The data stays between browsers and never
// enters the model context.
func (s *browserSession) ExportState(ctx context.Context, targetURL string) (*SourceState, error) {
	if s == nil || s.cdp == nil {
		return nil, errors.New("isolated browser is not running")
	}
	state := &SourceState{URL: s.CurrentURL()}
	targetURL = strings.TrimSpace(targetURL)
	if targetURL != "" {
		var cookiesResult struct {
			Cookies []json.RawMessage `json:"cookies"`
		}
		if err := s.cdp.Call(ctx, "Storage.getCookies", map[string]any{}, &cookiesResult); err != nil {
			_ = s.cdp.Call(ctx, "Network.enable", nil, nil)
			if err := s.cdp.Call(ctx, "Network.getCookies", map[string]any{
				"urls": []string{targetURL},
			}, &cookiesResult); err != nil {
				return nil, fmt.Errorf("read isolated browser cookies: %w", err)
			}
		}
		state.Cookies = filterCookiesForRelatedHost(cookiesResult.Cookies, targetURL)
	}
	var storageResult struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	if err := s.cdp.Call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    sourceStorageExpr,
		"returnByValue": true,
	}, &storageResult); err == nil && storageResult.Result.Value != "" {
		var st sourceStorageState
		if err := json.Unmarshal([]byte(storageResult.Result.Value), &st); err == nil && st.Origin != "" {
			state.StorageScript = buildStorageScript(st)
		}
	}
	return state, nil
}

func clampCoord(v, upper float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v < 0 {
		return 0
	}
	if v > upper {
		return upper
	}
	return v
}

func mouseButton(button string) string {
	switch strings.ToLower(strings.TrimSpace(button)) {
	case "right":
		return "right"
	case "middle":
		return "middle"
	default:
		return "left"
	}
}

func mouseMask(button string) int {
	switch mouseButton(button) {
	case "right":
		return 2
	case "middle":
		return 4
	default:
		return 1
	}
}

func (s *browserSession) Mouse(ctx context.Context, ev MouseEvent) error {
	if s.cdp == nil {
		return errors.New("isolated browser is not running")
	}
	x := clampCoord(ev.X, handoffViewportWidth)
	y := clampCoord(ev.Y, handoffViewportHeight)
	params := map[string]any{
		"x": x,
		"y": y,
	}
	switch strings.ToLower(strings.TrimSpace(ev.Kind)) {
	case "down":
		button := mouseButton(ev.Button)
		count := ev.ClickCount
		if count < 1 {
			count = 1
		}
		if count > 3 {
			count = 3
		}
		params["type"] = "mousePressed"
		params["button"] = button
		params["buttons"] = mouseMask(button)
		params["clickCount"] = count
	case "up":
		button := mouseButton(ev.Button)
		count := ev.ClickCount
		if count < 1 {
			count = 1
		}
		if count > 3 {
			count = 3
		}
		params["type"] = "mouseReleased"
		params["button"] = button
		params["buttons"] = 0
		params["clickCount"] = count
	default:
		buttons := ev.Buttons
		if buttons < 0 {
			buttons = 0
		}
		if buttons > 31 {
			buttons = 31
		}
		params["type"] = "mouseMoved"
		params["button"] = "none"
		params["buttons"] = buttons
	}
	return s.cdp.Call(ctx, "Input.dispatchMouseEvent", params, nil)
}

func (s *browserSession) Wheel(ctx context.Context, x, y, dx, dy float64) error {
	if s.cdp == nil {
		return errors.New("isolated browser is not running")
	}
	if math.IsNaN(dx) || math.IsInf(dx, 0) {
		dx = 0
	}
	if math.IsNaN(dy) || math.IsInf(dy, 0) {
		dy = 0
	}
	if dx > 4000 {
		dx = 4000
	} else if dx < -4000 {
		dx = -4000
	}
	if dy > 4000 {
		dy = 4000
	} else if dy < -4000 {
		dy = -4000
	}
	return s.cdp.Call(ctx, "Input.dispatchMouseEvent", map[string]any{
		"type":   "mouseWheel",
		"x":      clampCoord(x, handoffViewportWidth),
		"y":      clampCoord(y, handoffViewportHeight),
		"deltaX": dx,
		"deltaY": dy,
	}, nil)
}

func (s *browserSession) Text(ctx context.Context, text string) error {
	if s.cdp == nil {
		return errors.New("isolated browser is not running")
	}
	text = strings.ToValidUTF8(text, "")
	if text == "" {
		return nil
	}
	runes := []rune(text)
	if len(runes) > maxTextInputRunes {
		text = string(runes[:maxTextInputRunes])
	}
	return s.cdp.Call(ctx, "Input.insertText", map[string]any{"text": text}, nil)
}

var handoffKeyTable = map[string]struct {
	code string
	vk   int
	text string
}{
	"Enter":      {code: "Enter", vk: 13, text: "\r"},
	"Tab":        {code: "Tab", vk: 9},
	"Backspace":  {code: "Backspace", vk: 8},
	"Escape":     {code: "Escape", vk: 27},
	"Delete":     {code: "Delete", vk: 46},
	"ArrowLeft":  {code: "ArrowLeft", vk: 37},
	"ArrowUp":    {code: "ArrowUp", vk: 38},
	"ArrowRight": {code: "ArrowRight", vk: 39},
	"ArrowDown":  {code: "ArrowDown", vk: 40},
	"Home":       {code: "Home", vk: 36},
	"End":        {code: "End", vk: 35},
	"PageUp":     {code: "PageUp", vk: 33},
	"PageDown":   {code: "PageDown", vk: 34},
}

func (s *browserSession) Key(ctx context.Context, key string) error {
	if s.cdp == nil {
		return errors.New("isolated browser is not running")
	}
	spec, ok := handoffKeyTable[key]
	if !ok {
		return fmt.Errorf("unsupported key %q", key)
	}
	eventType := "rawKeyDown"
	params := map[string]any{
		"key":                   key,
		"code":                  spec.code,
		"windowsVirtualKeyCode": spec.vk,
		"nativeVirtualKeyCode":  spec.vk,
	}
	if spec.text != "" {
		eventType = "keyDown"
		params["text"] = spec.text
		params["unmodifiedText"] = spec.text
	}
	params["type"] = eventType
	if err := s.cdp.Call(ctx, "Input.dispatchKeyEvent", params, nil); err != nil {
		return err
	}
	return s.cdp.Call(ctx, "Input.dispatchKeyEvent", map[string]any{
		"type":                  "keyUp",
		"key":                   key,
		"code":                  spec.code,
		"windowsVirtualKeyCode": spec.vk,
		"nativeVirtualKeyCode":  spec.vk,
	}, nil)
}

func (s *browserSession) Close() {
	s.closeOnce.Do(func() {
		close(s.closed)
		if s.cdp != nil {
			s.cdp.Close()
		}
		if s.cancel != nil {
			s.cancel()
		}
		killProcessTree(s.cmd)
		if s.waitDone != nil {
			select {
			case <-s.waitDone:
			case <-time.After(browserStopTimeout):
			}
		}
		if s.tempDir != "" {
			_ = os.RemoveAll(s.tempDir)
		}
	})
}
