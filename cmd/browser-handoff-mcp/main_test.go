package main

import (
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func portOpen(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// `picoclaw mcp list` and restarts launch this server without starting any
// handoff. It must not take the port until a handoff needs it.
func TestPageServerBindsOnFirstUseOnly(t *testing.T) {
	addr := freeAddr(t)
	pages := &pageServer{
		cfg: serverConfig{ListenAddr: addr},
		handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "handoff page")
		}),
		logf: t.Logf,
	}
	t.Cleanup(func() { pages.shutdown(time.Second) })

	if portOpen(addr) {
		t.Fatal("listener bound before any handoff started")
	}
	base, err := pages.ensure()
	if err != nil {
		t.Fatalf("ensure() error = %v", err)
	}
	if base != "http://"+addr {
		t.Fatalf("base = %q, want http://%s", base, addr)
	}
	again, err := pages.ensure()
	if err != nil || again != base {
		t.Fatalf("second ensure() = %q, %v", again, err)
	}
	resp, err := http.Get(base + "/browser/handoff/x")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "handoff page" {
		t.Fatalf("served %q", body)
	}
}

func TestPageServerBindFailureIsNotCached(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pages := &pageServer{
		cfg:     serverConfig{ListenAddr: taken.Addr().String()},
		handler: http.NotFoundHandler(),
		logf:    t.Logf,
	}
	t.Cleanup(func() { pages.shutdown(time.Second) })

	if _, err = pages.ensure(); err == nil || !strings.Contains(err.Error(), "listen") {
		t.Fatalf("ensure() on a taken port: error = %v", err)
	}
	_ = taken.Close()
	if _, err = pages.ensure(); err != nil {
		t.Fatalf("ensure() did not retry after the port was freed: %v", err)
	}
}

func TestToolStartReportsPageServerFailureWithoutStartingBrowser(t *testing.T) {
	t.Parallel()
	fake := newFakeController()
	toolSrv := newHandoffToolServer(fake, defaultTestConfig(),
		func() (string, error) { return "", errors.New("listen 127.0.0.1:18791: address already in use") }, nil)
	_, err := toolSrv.executeTool(t.Context(), toolInput{Kind: "login", Service: "Example", Summary: "Sign in"})
	if err == nil || !strings.Contains(err.Error(), "address already in use") {
		t.Fatalf("error = %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.startOpts) != 0 {
		t.Fatalf("a browser was started without a page server: %+v", fake.startOpts)
	}
}
