//go:build !custom_channels || channel_weixin

package gateway

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"

	"github.com/sipeed/picoclaw/pkg/channels/weixin"
	"github.com/sipeed/picoclaw/pkg/health"
)

func registerWeixinQR(server *health.Server, configPath string, ipc bool) {
	if !ipc {
		return
	}
	server.RegisterProtectedHandler(
		weixin.QRProtocolPath,
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if expected := r.Header.Get(
				"X-Picoclaw-Config-Path",
			); expected != "" &&
				!sameWeixinConfig(expected, configPath) {
				http.Error(w, "gateway uses a different configuration", http.StatusConflict)
				return
			}
			var reply bytes.Buffer
			if err := weixin.ServeQRRequest(
				r.Context(),
				configPath,
				http.MaxBytesReader(w, r.Body, 32<<10),
				&reply,
				weixin.AuthFlowOpts{},
			); err != nil {
				http.Error(w, "invalid WeChat QR request", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = reply.WriteTo(w)
		}),
	)
}

func sameWeixinConfig(a, b string) bool {
	a, errA := filepath.Abs(a)
	b, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return false
	}
	if a == b {
		return true
	}
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}
