//go:build windows || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package gatewayipc

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const testTimeout = 5 * time.Second

func TestTransportIsolationAndProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")
	homes := []string{testHome(t), testHome(t)}

	for index, home := range homes {
		body := fmt.Sprintf("gateway %d", index)
		serve(t, home, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Host != "gateway.local" {
				t.Errorf("request host = %q", r.Host)
			}
			io.WriteString(w, body)
		}))
	}

	for index, home := range homes {
		tr := Transport(home)
		t.Cleanup(tr.CloseIdleConnections)
		client := &http.Client{Transport: tr, Timeout: testTimeout}
		response, err := client.Get(BaseURL)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || string(body) != fmt.Sprintf("gateway %d", index) {
			t.Fatalf("gateway %d responded %q, error %v", index, body, err)
		}
	}
}

func TestTransportRejectsOtherOrigins(t *testing.T) {
	client := &http.Client{Transport: Transport(testHome(t)), Timeout: testTimeout}
	for _, endpoint := range []string{"http://127.0.0.1", "https://gateway.local:80", "http://gateway.local:81"} {
		response, err := client.Get(endpoint)
		if response != nil {
			response.Body.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "requires "+BaseURL) {
			t.Errorf("request to %s: %v", endpoint, err)
		}
	}
}

func TestConcurrentListenAndRestart(t *testing.T) {
	home := testHome(t)
	const attempts = 8
	type result struct {
		listener net.Listener
		err      error
	}
	results := make(chan result, attempts)
	start := make(chan struct{})
	for range attempts {
		go func() {
			<-start
			listener, err := Listen(home)
			results <- result{listener: listener, err: err}
		}()
	}
	close(start)

	var winners []net.Listener
	for range attempts {
		result := <-results
		if result.err == nil {
			winners = append(winners, result.listener)
		} else if !errors.Is(result.err, ErrInUse) {
			t.Errorf("duplicate listener: %v", result.err)
		}
	}
	for _, listener := range winners {
		if err := listener.Close(); err != nil {
			t.Errorf("close listener: %v", err)
		}
	}
	if len(winners) != 1 {
		t.Fatalf("successful listeners = %d, want 1", len(winners))
	}

	restarted, err := Listen(home)
	if err != nil {
		t.Fatalf("restart listener: %v", err)
	}
	restarted.Close()
}

func TestTransportStreamsAndCancels(t *testing.T) {
	home := testHome(t)
	serverCanceled := make(chan struct{})
	serve(t, home, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "first event\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(serverCanceled)
	}))

	tr := Transport(home)
	t.Cleanup(tr.CloseIdleConnections)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, BaseURL+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}

	response, err := tr.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	line, err := reader.ReadString('\n')
	if err != nil || line != "first event\n" {
		t.Fatalf("first event = %q, error %v", line, err)
	}

	cancel()
	if _, err := reader.ReadString('\n'); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled read returned %v", err)
	}
	select {
	case <-serverCanceled:
	case <-time.After(testTimeout):
		t.Fatal("gateway did not observe cancellation")
	}
}

func TestReverseProxyWebSocketUpgrade(t *testing.T) {
	home := testHome(t)
	upgrader := websocket.Upgrader{}
	serve(t, home, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		conn.SetReadDeadline(time.Now().Add(testTimeout))
		conn.SetWriteDeadline(time.Now().Add(testTimeout))
		messageType, message, err := conn.ReadMessage()
		if err != nil {
			t.Error(err)
			return
		}
		if err = conn.WriteMessage(messageType, message); err != nil {
			t.Error(err)
		}
	}))

	target, err := url.Parse(BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	tr := Transport(home)
	t.Cleanup(tr.CloseIdleConnections)
	proxy.Transport = tr
	frontend := httptest.NewServer(proxy)
	defer frontend.Close()

	dialer := &websocket.Dialer{HandshakeTimeout: testTimeout}
	endpoint := "ws" + strings.TrimPrefix(frontend.URL, "http")
	conn, wsResp, err := dialer.Dial(endpoint, nil)
	if wsResp != nil {
		_ = wsResp.Body.Close()
	}
	if err != nil {
		t.Fatalf("websocket through reverse proxy: %v", err)
	}
	defer conn.Close()

	conn.SetReadDeadline(time.Now().Add(testTimeout))
	conn.SetWriteDeadline(time.Now().Add(testTimeout))
	if err = conn.WriteMessage(websocket.TextMessage, []byte("gateway message")); err != nil {
		t.Fatal(err)
	}
	messageType, message, err := conn.ReadMessage()
	if err != nil || messageType != websocket.TextMessage || string(message) != "gateway message" {
		t.Fatalf("websocket echo = %q, type %d, error %v", message, messageType, err)
	}
}

func serve(t *testing.T, home string, handler http.Handler) {
	t.Helper()
	listener, err := Listen(home)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	done := make(chan error, 1)
	go func() {
		done <- server.Serve(listener)
	}()
	t.Cleanup(func() {
		server.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("server exited with %v", err)
		}
	})
}
