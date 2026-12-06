//go:build !custom_channels || channel_weixin

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"time"

	"github.com/sipeed/picoclaw/pkg/channels/weixin"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/web/backend/utils"
)

var (
	weixinCoreCommand   = exec.CommandContext
	weixinLegacyRequest = weixin.ServeQRRequest
)

type weixinCoreRequest struct {
	Action string          `json:"action"`
	State  json.RawMessage `json:"state,omitempty"`
}

type weixinCoreReply struct {
	Status    string          `json:"status"`
	QRContent string          `json:"qr_content,omitempty"`
	State     json.RawMessage `json:"state,omitempty"`
	AccountID string          `json:"account_id,omitempty"`
	Adapter   *weixinAdapter  `json:"adapter,omitempty"`
}

type weixinAdapter struct {
	ID  string `json:"id"`
	ABI int    `json:"abi,omitempty"`
}

func (h *Handler) requestWeixinCore(ctx context.Context, input weixinCoreRequest) (weixinCoreReply, error) {
	payload, err := json.Marshal(input)
	if err != nil {
		return weixinCoreReply{}, err
	}
	pidData := h.gatewayPIDForProxy()
	if gatewayUsesIPC(pidData) {
		if pidData.Token == "" {
			return weixinCoreReply{}, errors.New("missing authorization for the core's WeChat QR API")
		}
		endpoint := h.gatewayIPCEndpoint()
		endpoint.url.Path = weixin.QRProtocolPath
		request, err := http.NewRequestWithContext(
			ctx,
			http.MethodPost,
			endpoint.url.String(),
			bytes.NewReader(payload),
		)
		if err != nil {
			return weixinCoreReply{}, err
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Picoclaw-Config-Path", h.configPath)
		setGatewayReloadAuth(request, pidData.Token)
		response, err := endpoint.client(15 * time.Second).Do(request)
		if err != nil {
			return weixinCoreReply{}, errors.New("could not reach the core's WeChat QR API")
		}
		defer response.Body.Close()
		switch response.StatusCode {
		case http.StatusOK:
			return decodeWeixinCoreReply(response.Body)
		case http.StatusNotFound:
			// An older IPC gateway may predate the private QR route.
		case http.StatusConflict:
			return weixinCoreReply{}, errors.New("the gateway uses a different configuration")
		default:
			return weixinCoreReply{}, errors.New("the core rejected the WeChat QR request")
		}
	}
	return h.requestWeixinStdio(ctx, payload, input.Action != "info")
}

func (h *Handler) requestWeixinStdio(ctx context.Context, payload []byte, allowLegacy bool) (weixinCoreReply, error) {
	cmd := weixinCoreCommand(ctx, utils.FindPicoclawBinary(), "auth", "weixin", "--json")
	applyLauncherProcAttrs(cmd)
	cmd.Env = append(os.Environ(), config.EnvHome+"="+globalConfigDir(), config.EnvConfig+"="+h.configPath)
	cmd.Stdin = bytes.NewReader(payload)
	output, err := cmd.Output()
	if err == nil {
		return decodeWeixinCoreReply(bytes.NewReader(output))
	}
	var exit *exec.ExitError
	if !allowLegacy || !errors.As(err, &exit) || !bytes.Contains(exit.Stderr, []byte("unknown flag: --json")) {
		return weixinCoreReply{}, errors.New("could not run the core's WeChat QR command")
	}

	// Legacy standalone cores predate the stdio protocol. The launcher can
	// use the same Core implementation locally without sending secrets over TCP.
	var reply bytes.Buffer
	if err := weixinLegacyRequest(
		ctx,
		h.configPath,
		bytes.NewReader(payload),
		&reply,
		weixin.AuthFlowOpts{},
	); err != nil {
		return weixinCoreReply{}, err
	}
	return decodeWeixinCoreReply(&reply)
}

func decodeWeixinCoreReply(input io.Reader) (weixinCoreReply, error) {
	var reply weixinCoreReply
	dec := json.NewDecoder(io.LimitReader(input, 32<<10))
	if err := dec.Decode(&reply); err != nil || reply.Status == "" || dec.Decode(new(json.RawMessage)) != io.EOF {
		return weixinCoreReply{}, errors.New("invalid WeChat QR response from the core")
	}
	return reply, nil
}
