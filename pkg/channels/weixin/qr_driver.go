package weixin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/plugins/channelwasm"
)

const qrRequestTimeout = 15 * time.Second

type qrPluginRevision struct {
	ID     string `json:"id"`
	ABI    int    `json:"abi"`
	Digest string `json:"digest"`
}

type qrDriver struct {
	opts    AuthFlowOpts
	plugin  *qrPluginRevision
	step    func(context.Context, string, map[string]string, any) error
	release func(context.Context) error
}

func openQRDriver(ctx context.Context, configPath string, opts AuthFlowOpts) (*qrDriver, error) {
	driver := &qrDriver{opts: normalizeAuthFlow(opts)}
	selected, err := configuredQRPlugin(configPath)
	if errors.Is(err, channelwasm.ErrNotEnabled) {
		return driver, nil
	}
	if err != nil {
		return nil, err
	}
	base, err := wasmOrigin(driver.opts.BaseURL)
	if err != nil || base+"/" != DefaultQRBaseURL || driver.opts.BotType != "3" {
		return nil, errors.New("the WeChat channel plugin requires the default QR login origin and bot type")
	}
	guest, err := channelwasm.Open(ctx, selected, channelwasm.Options{})
	if err != nil {
		return nil, fmt.Errorf("could not open the enabled WeChat channel plugin: %w", err)
	}
	protocol, err := newWasmProtocol(guest, driver.opts.BaseURL, "", driver.opts.Proxy)
	if err != nil {
		_ = guest.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	driver.plugin = &qrPluginRevision{ID: selected.ID(), ABI: channelwasm.ABI, Digest: guest.Digest()}
	driver.step = protocol.step
	driver.release = guest.Close
	return driver, nil
}

func configuredQRPlugin(configPath string) (channelwasm.Package, error) {
	if configPath == "" {
		return channelwasm.Package{}, channelwasm.ErrNotEnabled
	}
	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		return channelwasm.Package{}, errors.New("could not load the configuration for WeChat login")
	}
	selected, err := channelwasm.FindEnabled(cfg.Plugins, cfg.WorkspacePath(), config.ChannelWeixin)
	if err != nil && !errors.Is(err, channelwasm.ErrNotEnabled) {
		return channelwasm.Package{}, fmt.Errorf("could not select the enabled WeChat channel plugin: %w", err)
	}
	return selected, err
}

func (d *qrDriver) close(ctx context.Context) {
	if d.release != nil {
		_ = d.release(context.WithoutCancel(ctx))
	}
}

func (d *qrDriver) start(ctx context.Context) (qrState, string, error) {
	if d.plugin == nil {
		return startQRCode(ctx, d.opts)
	}
	ctx, cancel := context.WithTimeout(ctx, qrRequestTimeout)
	defer cancel()
	var login channelwasm.Login
	if err := d.step(ctx, channelwasm.OpLoginStart, map[string]string{}, &login); err != nil {
		return qrState{}, "", errors.New("the WeChat channel plugin could not start QR login")
	}
	if login.State != "waiting" || strings.TrimSpace(login.QRHandle) == "" || strings.TrimSpace(login.QRContent) == "" {
		return qrState{}, "", errors.New("the WeChat channel plugin returned an incomplete QR code")
	}
	return qrState{
		Code: login.QRHandle, Status: qrWait, ExpiresAt: time.Now().Add(d.opts.Timeout), Plugin: d.plugin,
	}, login.QRContent, nil
}

func (d *qrDriver) poll(ctx context.Context, state *qrState) (StatusResponse, error) {
	if !d.canResume(state.Plugin) || !time.Now().Before(state.ExpiresAt) {
		state.Status = qrExpired
		return StatusResponse{}, nil
	}
	if d.plugin == nil {
		return pollQRCode(ctx, d.opts, state)
	}
	ctx, cancel := context.WithTimeout(ctx, qrRequestTimeout)
	defer cancel()
	input := map[string]string{"qr_handle": state.Code}
	if state.PollHost != "" {
		input["poll_host"] = state.PollHost
	}
	var login channelwasm.Login
	if err := d.step(ctx, channelwasm.OpLoginPoll, input, &login); err != nil {
		var failure *pluginProtocolError
		if ctx.Err() != nil || errors.As(err, &failure) && failure.protocol.Retryable {
			return StatusResponse{}, nil
		}
		return StatusResponse{}, errors.New("the WeChat channel plugin could not continue QR login")
	}
	switch login.State {
	case "waiting":
	case "scanned":
		if login.PollHost != "" {
			if !validQRRedirectHost(login.PollHost) {
				return StatusResponse{}, errors.New("the WeChat channel plugin returned an invalid QR polling host")
			}
			state.PollHost = login.PollHost
		}
		state.Status = qrScanned
	case "expired":
		state.Status = qrExpired
	case "confirmed":
		if strings.TrimSpace(login.BotToken) == "" {
			return StatusResponse{}, errors.New("the WeChat channel plugin confirmed login without a bot token")
		}
		if login.BaseURL != "" {
			if _, err := wasmOrigin(login.BaseURL); err != nil {
				return StatusResponse{}, errors.New("the WeChat channel plugin returned an invalid account origin")
			}
		}
		state.Status = qrConfirmed
		return StatusResponse{
			Status: qrConfirmed, BotToken: login.BotToken, IlinkBotID: login.AccountID,
			IlinkUserID: login.UserID, Baseurl: login.BaseURL,
		}, nil
	default:
		return StatusResponse{}, errors.New("the WeChat channel plugin returned an invalid QR status")
	}
	return StatusResponse{}, nil
}

func (d *qrDriver) canResume(previous *qrPluginRevision) bool {
	if d.plugin == nil || previous == nil {
		return d.plugin == previous
	}
	return *d.plugin == *previous
}
