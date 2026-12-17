package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/mdp/qrterminal/v3"
	"github.com/spf13/cobra"

	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal"
	wecomqr "github.com/afjcjsbx/picoclaw/pkg/channels/wecom"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

const (
	wecomQRPollInterval = 3 * time.Second
	wecomQRPollTimeout  = 5 * time.Minute
)

type wecomQRScanner func(context.Context, wecomQRFlowOptions) (wecomqr.QRBotInfo, error)

type wecomQRFlowOptions struct {
	HTTPClient    *http.Client
	GenerateURL   string
	QueryURL      string
	QRCodePageURL string
	SourceID      string
	PollInterval  time.Duration
	PollTimeout   time.Duration
	Writer        io.Writer
}

func newWeComCommand() *cobra.Command {
	var timeout time.Duration

	cmd := &cobra.Command{
		Use:   "wecom",
		Short: "Scan a WeCom QR code and configure channels.wecom",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			return authWeComCmd(timeout)
		},
	}

	cmd.Flags().DurationVar(&timeout, "timeout", wecomQRPollTimeout, "How long to wait for QR confirmation")

	return cmd
}

func authWeComCmd(timeout time.Duration) error {
	return authWeComCmdWithScanner(context.Background(), os.Stdout, timeout, scanWeComQRCodeInteractive)
}

func authWeComCmdWithScanner(
	ctx context.Context,
	writer io.Writer,
	timeout time.Duration,
	scanner wecomQRScanner,
) error {
	if scanner == nil {
		return fmt.Errorf("wecom QR scanner is nil")
	}
	if writer == nil {
		writer = os.Stdout
	}

	cfg, err := internal.LoadConfig()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	opts := defaultWeComQRFlowOptions(timeout)
	opts.Writer = writer

	botInfo, err := scanner(ctx, opts)
	if err != nil {
		return err
	}

	applyWeComAuthResult(cfg, botInfo)

	if saveErr := config.SaveConfig(internal.GetConfigPath(), cfg); saveErr != nil {
		return fmt.Errorf("failed to save config: %w", saveErr)
	}

	fmt.Fprintln(writer)
	fmt.Fprintln(writer, "WeCom connected.")
	fmt.Fprintf(writer, "Bot ID: %s\n", botInfo.BotID)
	fmt.Fprintf(writer, "Config: %s\n", internal.GetConfigPath())

	return nil
}

func defaultWeComQRFlowOptions(timeout time.Duration) wecomQRFlowOptions {
	if timeout <= 0 {
		timeout = wecomQRPollTimeout
	}

	return wecomQRFlowOptions{
		HTTPClient:    &http.Client{Timeout: wecomqr.QRHTTPTimeout},
		GenerateURL:   wecomqr.QRGenerateEndpoint,
		QueryURL:      wecomqr.QRQueryEndpoint,
		QRCodePageURL: wecomqr.QRCodePageEndpoint,
		SourceID:      wecomqr.QRSourceID,
		PollInterval:  wecomQRPollInterval,
		PollTimeout:   timeout,
		Writer:        os.Stdout,
	}
}

func applyWeComAuthResult(cfg *config.Config, botInfo wecomqr.QRBotInfo) {
	bc := cfg.Channels.GetByType(config.ChannelWeCom)
	if bc == nil {
		bc = &config.Channel{Type: config.ChannelWeCom}
		cfg.Channels["wecom"] = bc
	}
	bc.Enabled = true

	decoded, err := bc.GetDecoded()
	if err != nil {
		logger.ErrorCF("wecom", "failed to decode WeCom settings", map[string]any{
			"error": err.Error(),
		})
		return
	}
	wecomCfg, ok := decoded.(*config.WeComSettings)
	if !ok {
		logger.ErrorCF("wecom", "unexpected WeCom settings type", map[string]any{
			"got": fmt.Sprintf("%T", decoded),
		})
		return
	}
	wecomCfg.BotID = botInfo.BotID
	wecomCfg.Secret = *config.NewSecureString(botInfo.Secret)
	if strings.TrimSpace(wecomCfg.WebSocketURL) == "" {
		wecomCfg.WebSocketURL = wecomqr.DefaultWebSocketURL
	}
}

func scanWeComQRCodeInteractive(ctx context.Context, opts wecomQRFlowOptions) (wecomqr.QRBotInfo, error) {
	opts = normalizeWeComQRFlowOptions(opts)

	fmt.Fprintln(opts.Writer, "Requesting WeCom QR code...")

	session, err := fetchWeComQRCode(ctx, opts)
	if err != nil {
		return wecomqr.QRBotInfo{}, err
	}

	fmt.Fprintln(opts.Writer)
	fmt.Fprintln(opts.Writer, "=======================================================")
	fmt.Fprintln(opts.Writer, "Please scan the following QR code with WeCom:")
	fmt.Fprintln(opts.Writer, "=======================================================")
	fmt.Fprintln(opts.Writer)

	qrterminal.GenerateWithConfig(session.AuthURL, qrterminal.Config{
		Level:      qrterminal.L,
		Writer:     opts.Writer,
		HalfBlocks: true,
	})

	pageURL, err := wecomqr.BuildQRCodePageURL(opts.QRCodePageURL, opts.SourceID, session.SCode)
	if err != nil {
		return wecomqr.QRBotInfo{}, err
	}

	fmt.Fprintln(opts.Writer)
	fmt.Fprintf(opts.Writer, "QR Code Link: %s\n", pageURL)
	fmt.Fprintln(opts.Writer)
	fmt.Fprintln(opts.Writer, "Waiting for scan...")

	return pollWeComQRCodeResult(ctx, opts, session.SCode)
}

func normalizeWeComQRFlowOptions(opts wecomQRFlowOptions) wecomQRFlowOptions {
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: wecomqr.QRHTTPTimeout}
	}
	if strings.TrimSpace(opts.GenerateURL) == "" {
		opts.GenerateURL = wecomqr.QRGenerateEndpoint
	}
	if strings.TrimSpace(opts.QueryURL) == "" {
		opts.QueryURL = wecomqr.QRQueryEndpoint
	}
	if strings.TrimSpace(opts.QRCodePageURL) == "" {
		opts.QRCodePageURL = wecomqr.QRCodePageEndpoint
	}
	if strings.TrimSpace(opts.SourceID) == "" {
		opts.SourceID = wecomqr.QRSourceID
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = wecomQRPollInterval
	}
	if opts.PollTimeout <= 0 {
		opts.PollTimeout = wecomQRPollTimeout
	}
	if opts.Writer == nil {
		opts.Writer = os.Stdout
	}

	return opts
}

func fetchWeComQRCode(ctx context.Context, opts wecomQRFlowOptions) (wecomqr.QRSession, error) {
	return wecomqr.FetchQRCode(ctx, opts.HTTPClient, opts.GenerateURL, opts.SourceID, wecomqr.PlatformCode())
}

func pollWeComQRCodeResult(ctx context.Context, opts wecomQRFlowOptions, scode string) (wecomqr.QRBotInfo, error) {
	if strings.TrimSpace(scode) == "" {
		return wecomqr.QRBotInfo{}, fmt.Errorf("missing WeCom QR scode")
	}

	timeoutCtx, cancel := context.WithTimeout(ctx, opts.PollTimeout)
	defer cancel()

	var scannedPrinted bool

	for {
		status, err := queryWeComQRCodeStatus(timeoutCtx, opts, scode)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(timeoutCtx.Err(), context.DeadlineExceeded) {
				return wecomqr.QRBotInfo{}, fmt.Errorf("WeCom QR scan timed out after %s", opts.PollTimeout)
			}
			return wecomqr.QRBotInfo{}, err
		}

		switch strings.ToLower(status.Data.Status) {
		case "success":
			if status.Data.BotInfo.BotID == "" || status.Data.BotInfo.Secret == "" {
				return wecomqr.QRBotInfo{}, fmt.Errorf("WeCom QR scan succeeded but bot credentials are missing")
			}
			return wecomqr.QRBotInfo{
				BotID:  status.Data.BotInfo.BotID,
				Secret: status.Data.BotInfo.Secret,
			}, nil
		case "expired":
			return wecomqr.QRBotInfo{}, fmt.Errorf("WeCom QR code expired, please retry")
		case "scaned", "scanned":
			if !scannedPrinted {
				fmt.Fprintln(opts.Writer, "QR code scanned. Confirm the login in WeCom.")
				scannedPrinted = true
			}
		}

		select {
		case <-timeoutCtx.Done():
			if errors.Is(timeoutCtx.Err(), context.DeadlineExceeded) {
				return wecomqr.QRBotInfo{}, fmt.Errorf("WeCom QR scan timed out after %s", opts.PollTimeout)
			}
			return wecomqr.QRBotInfo{}, timeoutCtx.Err()
		case <-time.After(opts.PollInterval):
		}
	}
}

func queryWeComQRCodeStatus(
	ctx context.Context,
	opts wecomQRFlowOptions,
	scode string,
) (wecomqr.QRQueryResponse, error) {
	return wecomqr.QueryQRCodeStatus(ctx, opts.HTTPClient, opts.QueryURL, scode)
}
