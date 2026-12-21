package handoff

import (
	"context"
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
