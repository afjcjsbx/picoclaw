package wsutil

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestDialAndWriteMessage(t *testing.T) {
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer conn.Close()

		for {
			messageType, message, readErr := conn.ReadMessage()
			if readErr != nil {
				return
			}
			if writeErr := conn.WriteMessage(messageType, message); writeErr != nil {
				return
			}
		}
	}))
	defer server.Close()

	conn, err := Dial(
		context.Background(),
		"ws"+strings.TrimPrefix(server.URL, "http"),
		nil,
		5*time.Second,
	)
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	defer conn.Close()

	if writeErr := conn.WriteMessage(websocket.TextMessage, []byte("hello")); writeErr != nil {
		t.Fatalf("WriteMessage() error = %v", writeErr)
	}
	messageType, message, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("ReadMessage() error = %v", err)
	}
	if messageType != websocket.TextMessage || string(message) != "hello" {
		t.Fatalf("echo = (%d, %q), want (text, hello)", messageType, message)
	}
}

func TestConnSerializesConcurrentWrites(t *testing.T) {
	const messageCount = 20

	upgrader := websocket.Upgrader{}
	received := make(chan int, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer conn.Close()

		for i := 0; i < messageCount; i++ {
			if _, _, readErr := conn.ReadMessage(); readErr != nil {
				t.Errorf("server read %d: %v", i, readErr)
				return
			}
		}
		received <- messageCount
	}))
	defer server.Close()

	conn, err := Dial(
		context.Background(),
		"ws"+strings.TrimPrefix(server.URL, "http"),
		nil,
		5*time.Second,
	)
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	defer conn.Close()

	var writes sync.WaitGroup
	for i := 0; i < messageCount; i++ {
		writes.Add(1)
		go func() {
			defer writes.Done()
			if writeErr := conn.WriteMessage(websocket.TextMessage, []byte("payload")); writeErr != nil {
				t.Errorf("WriteMessage() error = %v", writeErr)
			}
		}()
	}
	writes.Wait()

	select {
	case count := <-received:
		if count != messageCount {
			t.Fatalf("server received %d messages, want %d", count, messageCount)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for server reads")
	}
}

func TestConnCloseOnCancel(t *testing.T) {
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer conn.Close()
		_, _, _ = conn.ReadMessage()
	}))
	defer server.Close()

	conn, err := Dial(
		context.Background(),
		"ws"+strings.TrimPrefix(server.URL, "http"),
		nil,
		5*time.Second,
	)
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	stop := conn.CloseOnCancel(ctx)
	cancel()

	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("SetReadDeadline() error = %v", err)
	}
	if _, _, readErr := conn.ReadMessage(); readErr == nil {
		t.Fatal("ReadMessage() succeeded after CloseOnCancel")
	}
	stop()
}
