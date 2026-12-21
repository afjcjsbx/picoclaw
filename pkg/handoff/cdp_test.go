package handoff

import (
	"context"
	"encoding/json"
	"errors"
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
