package weixin

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sipeed/picoclaw/pkg/config"
)

const (
	DefaultQRBaseURL = "https://ilinkai.weixin.qq.com/"
	qrFlowTimeout    = 5 * time.Minute
	qrWait           = "wait"
	qrScanned        = "scaned"
	qrConfirmed      = "confirmed"
	qrExpired        = "expired"
)

type qrState struct {
	Code      string            `json:"code"`
	PollHost  string            `json:"poll_host,omitempty"`
	Status    string            `json:"status"`
	ExpiresAt time.Time         `json:"expires_at"`
	Plugin    *qrPluginRevision `json:"plugin,omitempty"`
}

func normalizeAuthFlow(opts AuthFlowOpts) AuthFlowOpts {
	if opts.BaseURL == "" {
		opts.BaseURL = DefaultQRBaseURL
	}
	if opts.BotType == "" {
		opts.BotType = "3"
	}
	if opts.Timeout <= 0 {
		opts.Timeout = qrFlowTimeout
	}
	return opts
}

func startQRCode(ctx context.Context, opts AuthFlowOpts) (qrState, string, error) {
	api, err := newQRClient(opts.BaseURL, opts.Proxy)
	if err != nil {
		return qrState{}, "", errors.New("could not initialize WeChat QR login")
	}
	response, err := api.GetQRCode(ctx, opts.BotType)
	if err != nil || response.Qrcode == "" || response.QrcodeImgContent == "" {
		return qrState{}, "", errors.New("could not request a WeChat QR code")
	}
	return qrState{Code: response.Qrcode, Status: qrWait, ExpiresAt: time.Now().Add(opts.Timeout)},
		response.QrcodeImgContent, nil
}

func pollQRCode(ctx context.Context, opts AuthFlowOpts, state *qrState) (StatusResponse, error) {
	if !time.Now().Before(state.ExpiresAt) {
		state.Status = qrExpired
		return StatusResponse{}, nil
	}
	baseURL := opts.BaseURL
	if state.PollHost != "" {
		if !validQRRedirectHost(state.PollHost) {
			return StatusResponse{}, errors.New("invalid WeChat QR polling host")
		}
		baseURL = "https://" + state.PollHost + "/"
	}
	api, err := newQRClient(baseURL, opts.Proxy)
	if err != nil {
		return StatusResponse{}, err
	}
	response, err := api.GetQRCodeStatus(ctx, state.Code)
	if err != nil {
		return StatusResponse{}, err
	}
	switch response.Status {
	case qrScanned, qrConfirmed, qrExpired:
		state.Status = response.Status
	case "scaned_but_redirect":
		if validQRRedirectHost(response.RedirectHost) {
			state.PollHost = response.RedirectHost
		}
		state.Status = qrScanned
	}
	return *response, nil
}

func newQRClient(baseURL, proxy string) (*ApiClient, error) {
	client, err := NewApiClient(baseURL, "", proxy)
	if err != nil {
		return nil, err
	}
	client.HttpClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) < 10 && req.URL.Scheme == via[0].URL.Scheme && req.URL.Host == via[0].URL.Host &&
			req.URL.User == nil {
			return nil
		}
		// iLink provides cross-host handoffs in the JSON polling response.
		return http.ErrUseLastResponse
	}
	return client, nil
}

// Redirects are selected by iLink. Only iLink hosts may receive its QR code,
// including when the dashboard resumes a flow through a different transport.
func validQRRedirectHost(host string) bool {
	parsed, err := url.Parse("https://" + host)
	return err == nil && parsed.Host == host && parsed.Hostname() == host && parsed.User == nil &&
		parsed.Path == "" && parsed.RawQuery == "" && parsed.Fragment == "" &&
		strings.HasSuffix(strings.ToLower(host), ".weixin.qq.com")
}

// SaveQRBinding persists a confirmed account through the core config and secret store.
func SaveQRBinding(configPath string, binding StatusResponse, baseURL, proxy string) error {
	if binding.BotToken == "" {
		return errors.New("WeChat confirmed login without a bot token")
	}
	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		return errors.New("could not load the configuration for WeChat login")
	}
	channel := cfg.Channels.Get(config.ChannelWeixin)
	if channel == nil {
		channel = cfg.Channels.GetByType(config.ChannelWeixin)
	}
	if channel == nil {
		if cfg.Channels == nil {
			cfg.Channels = make(config.ChannelsConfig)
		}
		channel = &config.Channel{Type: config.ChannelWeixin}
		cfg.Channels[config.ChannelWeixin] = channel
	}
	var settings config.WeixinSettings
	if err := channel.Decode(&settings); err != nil {
		return errors.New("could not read the WeChat channel configuration")
	}
	channel.Enabled = true
	settings.SetToken(binding.BotToken)
	if binding.IlinkBotID != "" {
		settings.AccountID = binding.IlinkBotID
	}
	if binding.Baseurl != "" {
		settings.BaseURL = binding.Baseurl
	} else if baseURL != "" && baseURL != DefaultQRBaseURL {
		settings.BaseURL = baseURL
	}
	if proxy != "" {
		settings.Proxy = proxy
	}
	if err := config.SaveConfig(configPath, cfg); err != nil {
		return errors.New("could not save the WeChat binding to the core configuration")
	}
	return nil
}
