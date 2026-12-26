//go:build !windows

package handoff

import (
	"bufio"
	"bytes"
	"os"
	"testing"
)

func TestPipeTransportFramesNULTerminatedMessages(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	tr := &pipeTransport{reader: bufio.NewReaderSize(r, 64<<10), read: r, write: w}
	defer tr.Close()

	// Larger than the reader's buffer, so the message spans several reads.
	big := bytes.Repeat([]byte("a"), 200<<10)
	go func() {
		_ = tr.WriteMessage([]byte(`{"id":1}`))
		_ = tr.WriteMessage(big)
	}()
	first, err := tr.ReadMessage()
	if err != nil || string(first) != `{"id":1}` {
		t.Fatalf("first = %q, %v", first, err)
	}
	second, err := tr.ReadMessage()
	if err != nil || !bytes.Equal(second, big) {
		t.Fatalf("second len = %d, %v", len(second), err)
	}
}

func TestPipeTransportRejectsOversizedMessage(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	tr := &pipeTransport{reader: bufio.NewReaderSize(r, 64<<10), read: r, write: w}
	defer tr.Close()

	go func() { _ = tr.WriteMessage(bytes.Repeat([]byte("a"), cdpReadLimitBytes+1)) }()
	if _, err := tr.ReadMessage(); err == nil {
		t.Fatal("oversized message was accepted")
	}
}
