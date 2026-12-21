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
	"strings"
	"sync"
	"time"
)

const (
	handoffViewportWidth  = 1280
	handoffViewportHeight = 720
	browserReadyTimeout   = 10 * time.Second
	browserStopTimeout    = 3 * time.Second
	maxTextInputRunes     = 4096
	minFrameGap           = 33 * time.Millisecond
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

// Display is the live view of an isolated browser.
type Display interface {
	StartScreencast() error
	StopScreencast()
	Frames() <-chan []byte
	URLUpdates() <-chan string
	CurrentURL() string
}

// Input forwards the user's pointer and keyboard input to an isolated browser.
type Input interface {
	Mouse(ctx context.Context, ev MouseEvent) error
	Wheel(ctx context.Context, x, y, dx, dy float64) error
	Text(ctx context.Context, text string) error
	Key(ctx context.Context, key string) error
}

// Browser is one isolated browser controlled by PicoClaw.
type Browser interface {
	Display
	Input
	// ExportState reads the origin-scoped cookies for targetURL and the current
	// page's storage, so they can be copied back to the agent browser after the
	// user confirms.
	ExportState(ctx context.Context, targetURL string) (*SourceState, error)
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

var (
	_ Launcher = DefaultLauncher{}
	_ Browser  = (*browserSession)(nil)
)

// debugChannel is how this process speaks CDP to the isolated browser: a
// private pipe on Unix, loopback TCP on Windows.
type debugChannel interface {
	flags() []string
	// extraFiles are inherited by the browser process (cmd.ExtraFiles).
	extraFiles() []*os.File
	// started is called once the browser process has started.
	started()
	// abort releases everything when the browser could not be started.
	abort()
	// connect returns a client attached to the browser's initial page.
	connect(ctx context.Context, waitDone <-chan struct{}) (*cdpClient, error)
}

type browserSession struct {
	cdp       *cdpClient
	cmd       *exec.Cmd
	cancel    context.CancelFunc
	waitDone  chan struct{}
	tempDir   string
	frameIn   chan screencastFrame // newest frame from the browser, still encoded
	frameCh   chan []byte          // decoded frame, handed to the viewer
	urlCh     chan string
	closed    chan struct{}
	closeOnce sync.Once

	// owedAcks are frames dropped for a newer one: the browser keeps waiting for
	// their acknowledgement, which is sent with the next hand-off to the viewer.
	ackMu    sync.Mutex
	owedAcks []int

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

	debug, err := newDebugChannel(tempDir)
	if err != nil {
		cleanupDir()
		return nil, err
	}
	args := make([]string, 0, len(opts.BrowserArgs)+16)
	args = append(args, "--headless=new")
	args = append(args, debug.flags()...)
	args = append(args,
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
	cmd.ExtraFiles = debug.extraFiles()
	setProcessGroup(cmd)
	if err = cmd.Start(); err != nil {
		procCancel()
		debug.abort()
		cleanupDir()
		return nil, fmt.Errorf("start isolated browser: %w", err)
	}
	debug.started()
	waitDone := make(chan struct{})
	session := &browserSession{
		cmd:      cmd,
		cancel:   procCancel,
		waitDone: waitDone,
		tempDir:  tempDir,
		frameIn:  make(chan screencastFrame, 1),
		frameCh:  make(chan []byte),
		urlCh:    make(chan string, 1),
		closed:   make(chan struct{}),
	}
	go func() {
		_ = cmd.Wait()
		close(waitDone)
	}()
	abort := func() {
		session.Close()
	}

	cdp, err := debug.connect(ctx, waitDone)
	if err != nil {
		abort()
		return nil, err
	}
	session.cdp = cdp
	session.currentURL = opts.URL
	cdp.onEvent("Page.screencastFrame", session.handleScreencastFrame)
	go session.pumpFrames()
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
		// A cookie the browser rejects only means the user may have to sign in
		// again in the handoff view; it must not fail the whole handoff.
		_ = setCookies(ctx, cdp, opts.Cookies)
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
	return browserEnv(runtime.GOOS, tempDir, os.Getenv)
}

// browserEnv builds the environment of the isolated browser. It never inherits
// PicoClaw's API keys or secrets: only what Chromium needs to start, with every
// writable home redirected to the disposable profile.
func browserEnv(goos, tempDir string, getenv func(string) string) []string {
	config, cache := filepath.Join(tempDir, "config"), filepath.Join(tempDir, "cache")
	home := tempDir
	if goos == "darwin" {
		// The one writable home that is not redirected. Measured: with HOME inside
		// the disposable profile about one in ten headless starts on macOS hangs
		// before its first navigation, while the real HOME never does. The
		// profile (--user-data-dir), cache and temp files still live in tempDir.
		if realHome := getenv("HOME"); realHome != "" {
			home = realHome
		}
	}
	env := []string{
		"HOME=" + home,
		"TMPDIR=" + tempDir,
		"XDG_CONFIG_HOME=" + config,
		"XDG_CACHE_HOME=" + cache,
		"XDG_RUNTIME_DIR=" + filepath.Join(tempDir, "run"),
		"LANG=C.UTF-8",
	}
	// __CF_USER_TEXT_ENCODING is macOS locale metadata, not a secret; without it
	// (and USER/LOGNAME) headless Chromium hangs before its first navigation.
	keep := []string{"PATH", "__CF_USER_TEXT_ENCODING", "USER", "LOGNAME"}
	if goos == "windows" {
		// Windows has no HOME/XDG: Chromium needs the system variables to load its
		// DLLs and find a shell, and takes its writable locations from these.
		env = append(env,
			"TEMP="+tempDir,
			"TMP="+tempDir,
			"USERPROFILE="+tempDir,
			"APPDATA="+config,
			"LOCALAPPDATA="+cache,
		)
		keep = append(keep, "SystemRoot", "windir", "ComSpec", "PATHEXT", "ProgramData")
	}
	for _, key := range keep {
		if value := getenv(key); value != "" {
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
		return "", fmt.Errorf("--browser-path %q is not executable", configured)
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
	return "", errors.New("no Chromium/Chrome binary found; set --browser-path (BROWSER_HANDOFF_BROWSER_PATH)")
}

const directHTTPTimeout = 5 * time.Second

// directHTTPClient talks to loopback CDP endpoints: no proxy, and no connection
// reuse. A handoff makes a few requests minutes apart, and the Transport it
// used to build per call kept every connection (and its goroutines) idle with
// no timeout, leaking a few per call against the long-lived source browser.
var directHTTPClient = &http.Client{
	Timeout: directHTTPTimeout,
	Transport: &http.Transport{
		Proxy:             nil,
		DialContext:       (&net.Dialer{Timeout: directHTTPTimeout}).DialContext,
		DisableKeepAlives: true,
	},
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

type screencastFrame struct {
	Data      string `json:"data"`
	SessionID int    `json:"sessionId"` // the ack id, not the target session
}

// handleScreencastFrame runs on the CDP read loop, so it must not block. It
// queues the newest frame for pumpFrames. If the pump is still busy with the
// previous one, the queued frame is replaced by this newer one; the browser
// keeps waiting for that dropped frame's acknowledgement, which is owed until
// the viewer takes a frame (see pumpFrames).
func (s *browserSession) handleScreencastFrame(params json.RawMessage) {
	var frame screencastFrame
	if err := json.Unmarshal(params, &frame); err != nil || frame.Data == "" {
		return
	}
	for {
		select {
		case s.frameIn <- frame:
			return
		default:
		}
		select {
		case old := <-s.frameIn:
			s.oweAck(old.SessionID)
		default:
		}
	}
}

func (s *browserSession) oweAck(id int) {
	s.ackMu.Lock()
	s.owedAcks = append(s.owedAcks, id)
	s.ackMu.Unlock()
}

// pumpFrames decodes queued frames and hands them to the viewer. Frames are
// acknowledged only once the viewer has taken one, and the acknowledgement
// covers any frames dropped meanwhile. The browser stops encoding while it has
// a few unacknowledged frames, so a slow viewer, or none at all, throttles the
// browser's JPEG encoding instead of the server decoding and discarding frames
// at up to 60fps.
func (s *browserSession) pumpFrames() {
	for {
		select {
		case <-s.closed:
			return
		case frame := <-s.frameIn:
			if decoded, err := base64.StdEncoding.DecodeString(frame.Data); err == nil && len(decoded) > 0 {
				select {
				case s.frameCh <- decoded:
				case <-s.closed:
					return
				}
			}
			s.ackFrame(frame.SessionID)
			s.ackAllOwed()
			// Cap the stream at about 30fps. The browser would otherwise repaint a
			// spinner at 60fps for a viewer that can drain every frame, and each
			// JPEG costs CPU on what may be a small host.
			select {
			case <-time.After(minFrameGap):
			case <-s.closed:
				return
			}
		}
	}
}

func (s *browserSession) ackAllOwed() {
	s.ackMu.Lock()
	owed := s.owedAcks
	s.owedAcks = nil
	s.ackMu.Unlock()
	for _, id := range owed {
		s.ackFrame(id)
	}
}

func (s *browserSession) ackFrame(id int) {
	s.cdp.notify("Page.screencastFrameAck", map[string]any{"sessionId": id})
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

const (
	errNotAttached      = "Not attached to an active page"
	screencastRetries   = 40
	screencastRetryWait = 50 * time.Millisecond
)

// StartScreencast starts the frame stream. For a few tens of milliseconds after
// a navigation commits the browser answers "Not attached to an active page";
// that is transient, so a viewer that connects right after the handoff starts
// would otherwise be closed for nothing.
func (s *browserSession) StartScreencast() error {
	// Frames held for the previous viewer belong to the previous screencast, whose
	// acknowledgements the browser no longer expects.
	select {
	case <-s.frameCh:
	default:
	}
	s.ackMu.Lock()
	s.owedAcks = nil
	s.ackMu.Unlock()
	params := map[string]any{
		"format":        "jpeg",
		"quality":       55,
		"maxWidth":      handoffViewportWidth,
		"maxHeight":     handoffViewportHeight,
		"everyNthFrame": 1,
	}
	var err error
	for range screencastRetries {
		err = s.cdp.Call(context.Background(), "Page.startScreencast", params, nil)
		if err == nil || !strings.Contains(err.Error(), errNotAttached) {
			return err
		}
		select {
		case <-time.After(screencastRetryWait):
		case <-s.closed:
			return err
		}
	}
	return err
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
		select {
		case <-s.waitDone:
			// Already reaped (the browser crashed or was OOM-killed): its pid, and
			// so its process group id, may belong to an unrelated process by now.
		default:
			killProcessTree(s.cmd)
		}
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
