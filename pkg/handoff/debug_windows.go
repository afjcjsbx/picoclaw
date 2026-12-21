//go:build windows

package handoff

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const browserPollInterval = 50 * time.Millisecond

// tcpChannel exposes CDP on a loopback TCP port. Go cannot hand pipe handles to
// the browser on Windows, so unlike the Unix pipe channel the port is reachable
// by other local processes of the same machine.
type tcpChannel struct{ tempDir string }

func newDebugChannel(tempDir string) (debugChannel, error) {
	return &tcpChannel{tempDir: tempDir}, nil
}

func (t *tcpChannel) flags() []string {
	return []string{"--remote-debugging-port=0", "--remote-debugging-address=127.0.0.1"}
}

func (t *tcpChannel) extraFiles() []*os.File { return nil }
func (t *tcpChannel) started()               {}
func (t *tcpChannel) abort()                 {}

func (t *tcpChannel) connect(ctx context.Context, waitDone <-chan struct{}) (*cdpClient, error) {
	port, err := waitDevToolsPort(ctx, t.tempDir, browserReadyTimeout, waitDone)
	if err != nil {
		return nil, err
	}
	wsURL, err := findPageTarget(ctx, port)
	if err != nil {
		return nil, err
	}
	return dialCDP(ctx, wsURL)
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

func findPageTarget(ctx context.Context, port int) (string, error) {
	targets, err := listCDPTargets(ctx, port)
	if err != nil {
		return "", err
	}
	for _, target := range targets {
		if target.Type != "page" || target.WebSocketDebuggerURL == "" {
			continue
		}
		if _, ok := loopbackWSURL(target.WebSocketDebuggerURL); !ok {
			return "", errors.New("isolated browser exposed a non-loopback CDP websocket")
		}
		return target.WebSocketDebuggerURL, nil
	}
	return "", errors.New("isolated browser has no page target")
}
