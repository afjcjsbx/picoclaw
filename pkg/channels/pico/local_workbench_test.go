//go:build windows || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package pico

import (
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/gatewayipc"
)

func TestLocalWorkbenchRequiresAuthenticatedPicoOverIPC(t *testing.T) {
	msgBus := bus.NewMessageBus()
	settings := &config.PicoSettings{}
	settings.SetToken("test-token")
	channel, err := NewPicoChannel(&config.Channel{Enabled: true}, settings, msgBus)
	if err != nil {
		t.Fatal(err)
	}
	if err = channel.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = channel.Stop(context.Background()) })

	serve := func(listener net.Listener) {
		server := &http.Server{Handler: channel, BaseContext: gatewayipc.HTTPBaseContext}
		go server.Serve(listener)
		t.Cleanup(func() { _ = server.Close() })
	}
	home := t.TempDir()
	ipc, err := gatewayipc.Listen(home)
	if err != nil {
		t.Fatal(err)
	}
	serve(ipc)
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serve(tcp)
	const sessionPath = "/pico/ws?session_id=shared"
	ipcURL := "ws://" + strings.TrimPrefix(gatewayipc.BaseURL, "http://") + sessionPath
	tcpURL := "ws://" + tcp.Addr().String() + sessionPath
	dialIPC := gatewayipc.Transport(home).DialContext

	tests := []struct {
		name, url, token string
		marker           []string
		ipc, wantTrusted bool
	}{
		{name: "local", url: ipcURL, token: "test-token", marker: []string{"1"}, ipc: true, wantTrusted: true},
		{name: "ordinary IPC", url: ipcURL, token: "test-token", ipc: true},
		{name: "ambiguous", url: ipcURL, token: "test-token", marker: []string{"1", "1"}, ipc: true},
		{name: "unauthenticated IPC", url: ipcURL, token: "wrong-token", marker: []string{"1"}, ipc: true},
		{name: "TCP spoof", url: tcpURL, token: "test-token", marker: []string{"1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dialer := websocket.Dialer{HandshakeTimeout: 2 * time.Second}
			if tc.ipc {
				dialer.NetDialContext = dialIPC
			}
			header := http.Header{"Authorization": {"Bearer " + tc.token}}
			for _, value := range tc.marker {
				header.Add(gatewayipc.LocalWorkbenchHeader, value)
			}
			conn, response, err := dialer.DialContext(t.Context(), tc.url, header)
			if response != nil {
				defer response.Body.Close()
			}
			if tc.token != "test-token" {
				if err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
					t.Fatalf("unauthenticated upgrade = %v, %v", response, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			msg := newMessage(TypeMessageSend, map[string]any{"content": "hello", "localWorkbench": true})
			if err := conn.WriteJSON(msg); err != nil {
				t.Fatal(err)
			}
			select {
			case msg := <-msgBus.InboundChan():
				if got := msg.Context.IsLocalWorkbench(); got != tc.wantTrusted {
					t.Fatalf("verified provenance = %t, want %t", got, tc.wantTrusted)
				}
			case <-time.After(time.Second):
				t.Fatal("expected inbound message")
			}
		})
	}
}
