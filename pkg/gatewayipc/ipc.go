// Package gatewayipc carries HTTP between a PicoClaw gateway and a local client.
package gatewayipc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"time"
)

// BaseURL is the HTTP origin to use with Transport.
const BaseURL = "http://gateway.local"

const gatewayAddress = "gateway.local:80"

// ErrInUse reports that the IPC endpoint is already occupied.
var ErrInUse = errors.New("gateway IPC endpoint is already in use")

// Listen opens the private IPC endpoint for an existing PicoClaw home directory.
func Listen(home string) (net.Listener, error) {
	path, err := absoluteHome(home)
	if err != nil {
		return nil, err
	}
	return listen(path)
}

// Transport returns an HTTP/1 transport for BaseURL over the local IPC endpoint.
// A transport can be made before the home directory exists, but it must exist
// when a connection is established. Reuse the transport for successive requests.
func Transport(home string) *http.Transport {
	path, pathErr := absoluteHome(home)
	return &http.Transport{
		DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
			if address != gatewayAddress {
				return nil, errors.New("gateway IPC transport requires " + BaseURL)
			}
			if pathErr != nil {
				return nil, pathErr
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			return dial(ctx, path)
		},
		DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("gateway IPC transport requires " + BaseURL)
		},
		IdleConnTimeout:    90 * time.Second,
		DisableCompression: true,
	}
}

func absoluteHome(home string) (string, error) {
	if home == "" {
		return "", errors.New("gateway IPC requires a PicoClaw home directory")
	}
	path, err := filepath.Abs(home)
	if err != nil {
		return "", fmt.Errorf("locate gateway IPC home: %w", err)
	}
	return path, nil
}

func endpointKey(owner, home string) string {
	key := sha256.Sum256([]byte(owner + "\x00" + home))
	return hex.EncodeToString(key[:16])
}
