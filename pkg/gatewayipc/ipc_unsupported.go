//go:build !windows && !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris

package gatewayipc

import (
	"context"
	"errors"
	"net"
	"runtime"
)

var errUnsupported = errors.New("gateway IPC is unavailable on " + runtime.GOOS)

func listen(string) (net.Listener, error) {
	return nil, errUnsupported
}

func dial(context.Context, string) (net.Conn, error) {
	return nil, errUnsupported
}
