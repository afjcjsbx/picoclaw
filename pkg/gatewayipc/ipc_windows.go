package gatewayipc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func pipeEndpoint(home string) (string, *windows.SID, error) {
	dir, err := os.Open(home)
	if err != nil {
		return "", nil, fmt.Errorf("open gateway IPC home: %w", err)
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return "", nil, fmt.Errorf("stat gateway IPC home: %w", err)
	}
	if !info.IsDir() {
		return "", nil, errors.New("gateway IPC home must be a directory")
	}
	// Resolve junctions, volume mount points, long paths and on-disk spelling.
	// VOLUME_NAME_NT makes the resulting identity independent of drive letters.
	const volumeNameNT = 2
	path := make([]uint16, 512)
	for {
		size, pathErr := windows.GetFinalPathNameByHandle(
			windows.Handle(dir.Fd()),
			&path[0],
			uint32(len(path)),
			volumeNameNT,
		)
		if pathErr != nil {
			return "", nil, fmt.Errorf("resolve gateway IPC home: %w", pathErr)
		}
		if size < uint32(len(path)) {
			path = path[:size]
			break
		}
		path = make([]uint16, size)
	}

	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", nil, fmt.Errorf("identify gateway IPC user: %w", err)
	}
	sid := user.User.Sid
	key := endpointKey(sid.String(), windows.UTF16ToString(path))
	return "\\\\.\\pipe\\picoclaw-gateway-" + key, sid, nil
}

func listen(home string) (net.Listener, error) {
	path, owner, err := pipeEndpoint(home)
	if err != nil {
		return nil, err
	}
	sid := owner.String()
	// Specify the owner explicitly, including for an elevated token. A protected
	// DACL grants access only to this user. go-winio rejects remote clients and
	// creates the first instance exclusively.
	listener, err := winio.ListenPipe(path, &winio.PipeConfig{
		SecurityDescriptor: "O:" + sid + "D:P(A;;GA;;;" + sid + ")",
	})
	if err != nil {
		switch {
		case errors.Is(err, windows.ERROR_ACCESS_DENIED),
			errors.Is(err, windows.ERROR_ALREADY_EXISTS),
			errors.Is(err, windows.ERROR_PIPE_BUSY):
			return nil, fmt.Errorf("%w: %w", ErrInUse, err)
		default:
			return nil, err
		}
	}
	return listener, nil
}

func dial(ctx context.Context, home string) (net.Conn, error) {
	path, expectedOwner, err := pipeEndpoint(home)
	if err != nil {
		return nil, err
	}
	conn, err := winio.DialPipeContext(ctx, path)
	if err != nil {
		return nil, err
	}
	if err = verifyPipeOwner(conn, expectedOwner); err == nil {
		err = ctx.Err()
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func verifyPipeOwner(conn net.Conn, expectedOwner *windows.SID) error {
	file, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return errors.New("gateway IPC cannot inspect the connected pipe")
	}
	// Inspect the connected handle so another process cannot swap the named
	// object between verification and the first HTTP write.
	descriptor, err := windows.GetSecurityInfo(
		windows.Handle(file.Fd()), windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION,
	)
	if err != nil {
		return fmt.Errorf("read gateway IPC pipe owner: %w", err)
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return fmt.Errorf("read gateway IPC pipe owner SID: %w", err)
	}
	if owner == nil || !owner.Equals(expectedOwner) {
		return errors.New("gateway IPC pipe is owned by a different Windows user")
	}
	return nil
}
