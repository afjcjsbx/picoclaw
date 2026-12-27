package gatewayipc

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func testHome(t *testing.T) string {
	return t.TempDir()
}

func TestWindowsPipeSecurityDescriptor(t *testing.T) {
	home := testHome(t)
	listener, err := Listen(home)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	accepted := make(chan net.Conn, 1)
	go func() {
		conn, _ := listener.Accept()
		accepted <- conn
	}()
	_, expected, err := pipeEndpoint(home)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	client, err := Transport(home).DialContext(ctx, "tcp", gatewayAddress)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	select {
	case server := <-accepted:
		if server == nil {
			t.Fatal("accept failed")
		}
		defer server.Close()
	case <-ctx.Done():
		t.Fatal("accept timed out")
	}

	file := client.(interface{ Fd() uintptr })
	descriptor, err := windows.GetSecurityInfo(
		windows.Handle(file.Fd()), windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION,
	)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil || dacl == nil || dacl.AceCount != 1 {
		t.Fatalf("expected a DACL with one ACE, got %+v, error %v", dacl, err)
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err = windows.GetAce(dacl, 0, &ace); err != nil {
		t.Fatal(err)
	}
	if sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)); !sid.Equals(expected) {
		t.Fatalf("DACL granted access to %s, want %s", sid, expected)
	}

	wrongOwner, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyPipeOwner(client, wrongOwner); err == nil {
		t.Fatal("owner check accepted a SID that differs from the connected pipe's owner")
	}
}

func TestWindowsCancelBusyPipeDial(t *testing.T) {
	home := testHome(t)
	// Until the listener calls Accept, go-winio keeps the first instance busy.
	listener, err := Listen(home)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if conn, err := Transport(home).DialContext(ctx, "tcp", gatewayAddress); !errors.Is(err, context.DeadlineExceeded) {
		if conn != nil {
			conn.Close()
		}
		t.Fatalf("dial on busy pipe returned %v", err)
	}
}

func TestWindowsHomePathNormalization(t *testing.T) {
	home := filepath.Join(testHome(t), strings.Repeat("LongHome", 20), strings.Repeat("Gateway", 20))
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	want, _, err := pipeEndpoint(home)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := pipeEndpoint(strings.ToUpper(home))
	if err != nil || got != want {
		t.Fatalf("normalized endpoint = %q, want %q, error %v", got, want, err)
	}
}

func TestWindowsReservedPipeCannotBeReplaced(t *testing.T) {
	home := testHome(t)
	path, owner, err := pipeEndpoint(home)
	if err != nil {
		t.Fatal(err)
	}
	reserved, err := winio.ListenPipe(path, &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GA;;;" + owner.String() + ")",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer reserved.Close()
	listener, err := Listen(home)
	if listener != nil {
		listener.Close()
	}
	if !errors.Is(err, ErrInUse) {
		t.Fatalf("opening a reserved pipe returned %v", err)
	}
}
