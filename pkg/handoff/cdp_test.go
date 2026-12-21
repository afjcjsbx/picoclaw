package handoff

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeTransport is an in-memory cdpTransport: writes are delivered to out, and
// reads block on in until it is closed.
type fakeTransport struct {
	in        chan []byte
	out       chan []byte
	closeOnce sync.Once
}

func newFakeTransport() *fakeTransport {
	return &fakeTransport{in: make(chan []byte, 16), out: make(chan []byte, 16)}
}

func (f *fakeTransport) ReadMessage() ([]byte, error) {
	msg, ok := <-f.in
	if !ok {
		return nil, errors.New("closed")
	}
	return msg, nil
}

func (f *fakeTransport) WriteMessage(data []byte) error {
	f.out <- data
	return nil
}

func (f *fakeTransport) Close() error {
	f.closeOnce.Do(func() { close(f.in) })
	return nil
}

func TestCDPClientRoutesCommandsToSession(t *testing.T) {
	tr := newFakeTransport()
	c := newCDPClient(tr)
	defer c.Close()

	call := func(method string) map[string]any {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- c.Call(context.Background(), method, nil, nil) }()
		var sent map[string]any
		select {
		case raw := <-tr.out:
			if err := json.Unmarshal(raw, &sent); err != nil {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s was not written", method)
		}
		reply, _ := json.Marshal(map[string]any{"id": sent["id"], "result": map[string]any{}})
		tr.in <- reply
		if err := <-done; err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		return sent
	}

	if _, ok := call("Target.getTargets")["sessionId"]; ok {
		t.Fatal("browser-level command carried a sessionId")
	}
	c.setSession("S1")
	if got := call("Page.enable")["sessionId"]; got != "S1" {
		t.Fatalf("sessionId = %v, want S1", got)
	}
}

func envMap(entries []string) map[string]string {
	out := map[string]string{}
	for _, entry := range entries {
		key, value, _ := strings.Cut(entry, "=")
		out[key] = value
	}
	return out
}

func TestBrowserEnvKeepsSecretsOutAndHomesInsideProfile(t *testing.T) {
	parent := map[string]string{
		"PATH":                    "/usr/bin",
		"HOME":                    "/Users/real",
		"USER":                    "alice",
		"__CF_USER_TEXT_ENCODING": "0x1F5:0:0",
		"ANTHROPIC_API_KEY":       "sk-secret",
		"AWS_SECRET_ACCESS_KEY":   "secret",
		"SystemRoot":              `C:\Windows`,
		"windir":                  `C:\Windows`,
		"ComSpec":                 `C:\Windows\system32\cmd.exe`,
		"PATHEXT":                 ".EXE;.CMD",
		"ProgramData":             `C:\ProgramData`,
		"USERPROFILE":             `C:\Users\real`,
		"APPDATA":                 `C:\Users\real\AppData\Roaming`,
		"LOCALAPPDATA":            `C:\Users\real\AppData\Local`,
		"TEMP":                    `C:\Users\real\AppData\Local\Temp`,
	}
	getenv := func(key string) string { return parent[key] }
	tempDir := filepath.Join(os.TempDir(), "picoclaw-handoff-test")

	for _, goos := range []string{"linux", "darwin", "windows"} {
		raw := browserEnv(goos, tempDir, getenv)
		env := envMap(raw)
		for _, entry := range raw {
			if strings.Contains(entry, "secret") {
				t.Errorf("%s: environment leaks %q", goos, entry)
			}
		}
		for _, key := range []string{"TMPDIR", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR"} {
			if !strings.HasPrefix(env[key], tempDir) {
				t.Errorf("%s: %s = %q, want it inside the disposable profile", goos, key, env[key])
			}
		}
		// macOS keeps the real HOME (headless Chromium hangs without it).
		wantHome := tempDir
		if goos == "darwin" {
			wantHome = "/Users/real"
		}
		if !strings.HasPrefix(env["HOME"], wantHome) {
			t.Errorf("%s: HOME = %q, want %q", goos, env["HOME"], wantHome)
		}
		if env["__CF_USER_TEXT_ENCODING"] != "0x1F5:0:0" || env["PATH"] != "/usr/bin" {
			t.Errorf("%s: missing PATH/CF variables: %v", goos, env)
		}
	}

	win := envMap(browserEnv("windows", tempDir, getenv))
	for _, key := range []string{"TEMP", "TMP", "USERPROFILE", "APPDATA", "LOCALAPPDATA"} {
		if !strings.HasPrefix(win[key], tempDir) {
			t.Errorf("windows: %s = %q, want it inside the disposable profile", key, win[key])
		}
	}
	for key, want := range map[string]string{
		"SystemRoot": `C:\Windows`, "windir": `C:\Windows`, "PATHEXT": ".EXE;.CMD", "ProgramData": `C:\ProgramData`,
		"ComSpec": `C:\Windows\system32\cmd.exe`,
	} {
		if win[key] != want {
			t.Errorf("windows: %s = %q, want %q", key, win[key], want)
		}
	}
	if _, ok := envMap(browserEnv("linux", tempDir, getenv))["SystemRoot"]; ok {
		t.Error("linux environment carries Windows system variables")
	}
}

// serveCDP answers every command with handler's result, or with a CDP error
// when it returns one.
func serveCDP(t *testing.T, tr *fakeTransport, handler func(method string) (any, *cdpError)) {
	t.Helper()
	go func() {
		for raw := range tr.out {
			var req struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(raw, &req) != nil {
				continue
			}
			reply := map[string]any{"id": req.ID}
			if result, cdpErr := handler(req.Method); cdpErr != nil {
				reply["error"] = cdpErr
			} else {
				reply["result"] = result
			}
			msg, _ := json.Marshal(reply)
			tr.in <- msg
		}
	}()
}

func TestStartScreencastRetriesWhilePageIsStillAttaching(t *testing.T) {
	tr := newFakeTransport()
	s := &browserSession{cdp: newCDPClient(tr), closed: make(chan struct{})}
	t.Cleanup(func() { s.cdp.Close() })
	attempts := 0
	serveCDP(t, tr, func(method string) (any, *cdpError) {
		attempts++
		if attempts <= 2 {
			return nil, &cdpError{Code: -32000, Message: errNotAttached}
		}
		return map[string]any{}, nil
	})
	if err := s.StartScreencast(); err != nil {
		t.Fatalf("StartScreencast() error = %v", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
}

func TestStartScreencastDoesNotRetryOtherErrors(t *testing.T) {
	tr := newFakeTransport()
	s := &browserSession{cdp: newCDPClient(tr), closed: make(chan struct{})}
	t.Cleanup(func() { s.cdp.Close() })
	attempts := 0
	serveCDP(t, tr, func(string) (any, *cdpError) {
		attempts++
		return nil, &cdpError{Code: -32601, Message: "'Page.startScreencast' wasn't found"}
	})
	if err := s.StartScreencast(); err == nil {
		t.Fatal("StartScreencast() hid a real error")
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
}

// newFramePumpSession is a browserSession wired to an in-memory CDP transport.
func newFramePumpSession(t *testing.T) (*browserSession, *fakeTransport) {
	t.Helper()
	tr := newFakeTransport()
	s := &browserSession{
		cdp:     newCDPClient(tr),
		closed:  make(chan struct{}),
		frameIn: make(chan screencastFrame, 1),
		frameCh: make(chan []byte),
	}
	s.cdp.onEvent("Page.screencastFrame", s.handleScreencastFrame)
	go s.pumpFrames()
	t.Cleanup(func() {
		close(s.closed)
		s.cdp.Close()
	})
	return s, tr
}

func sendFrame(t *testing.T, tr *fakeTransport, ackID int, payload string) {
	t.Helper()
	msg, _ := json.Marshal(map[string]any{
		"method": "Page.screencastFrame",
		"params": map[string]any{
			"data":      base64.StdEncoding.EncodeToString([]byte(payload)),
			"sessionId": ackID,
		},
	})
	tr.in <- msg
}

// nextAck returns the sessionId of the next Page.screencastFrameAck.
func nextAck(t *testing.T, tr *fakeTransport) int {
	t.Helper()
	select {
	case raw := <-tr.out:
		var msg struct {
			Method string `json:"method"`
			Params struct {
				SessionID int `json:"sessionId"`
			} `json:"params"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil || msg.Method != "Page.screencastFrameAck" {
			t.Fatalf("unexpected CDP message %s (%v)", raw, err)
		}
		return msg.Params.SessionID
	case <-time.After(2 * time.Second):
		t.Fatal("no frame acknowledgement")
		return 0
	}
}

func noAck(t *testing.T, tr *fakeTransport) {
	t.Helper()
	select {
	case raw := <-tr.out:
		t.Fatalf("unexpected CDP message %s", raw)
	case <-time.After(100 * time.Millisecond):
	}
}

func nextFrame(t *testing.T, s *browserSession) string {
	t.Helper()
	select {
	case frame := <-s.Frames():
		return string(frame)
	case <-time.After(2 * time.Second):
		t.Fatal("no frame delivered")
		return ""
	}
}

// With nobody watching, or a slow viewer, the browser must not be told to keep
// encoding frames that will be thrown away: nothing is acknowledged, not even
// a frame dropped for a newer one, until the viewer takes a frame.
func TestScreencastFramesAreAckedOnlyWhenTheViewerTakesThem(t *testing.T) {
	s, tr := newFramePumpSession(t)

	sendFrame(t, tr, 1, "frame-1") // taken by the pump, waits for a viewer
	sendFrame(t, tr, 2, "frame-2") // queued behind it
	sendFrame(t, tr, 3, "frame-3") // replaces frame 2, whose ack is now owed
	noAck(t, tr)

	if got := nextFrame(t, s); got != "frame-1" {
		t.Fatalf("first frame = %q", got)
	}
	// Taking a frame releases the held one and the one dropped for a newer.
	if got, want := nextAck(t, tr), 1; got != want {
		t.Fatalf("first ack = %d, want %d", got, want)
	}
	if got, want := nextAck(t, tr), 2; got != want {
		t.Fatalf("second ack = %d, want the dropped frame %d", got, want)
	}
	noAck(t, tr)
	if got := nextFrame(t, s); got != "frame-3" {
		t.Fatalf("second frame = %q, want the newest (frame-3), not the dropped one", got)
	}
	if got := nextAck(t, tr); got != 3 {
		t.Fatalf("ack after viewer took frame 3 = %d", got)
	}
}

func TestScreencastIgnoresUndecodableFramesButStillAcksThem(t *testing.T) {
	s, tr := newFramePumpSession(t)
	msg, _ := json.Marshal(map[string]any{
		"method": "Page.screencastFrame",
		"params": map[string]any{"data": "!!not base64!!", "sessionId": 7},
	})
	tr.in <- msg
	if got := nextAck(t, tr); got != 7 {
		t.Fatalf("ack = %d, want 7 (the browser must not stall on a bad frame)", got)
	}
	sendFrame(t, tr, 8, "good")
	if got := nextFrame(t, s); got != "good" {
		t.Fatalf("frame after a bad one = %q", got)
	}
}
