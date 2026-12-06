package weixin

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/mdp/qrterminal/v3"

	"github.com/sipeed/picoclaw/pkg/logger"
)

// AuthFlowOpts configures the interactive QR login flow.
type AuthFlowOpts struct {
	BaseURL string
	BotType string
	Timeout time.Duration
	Proxy   string
}

// PerformLoginInteractive starts the Weixin QR login flow and blocks until login is successful or times out.
// It prints a QR code to the terminal for the user to scan.
// Returns the BotToken, UserID, AccountID, and BaseUrl on success.
func PerformLoginInteractive(
	ctx context.Context,
	opts AuthFlowOpts,
) (botToken, userID, accountID, baseURL string, err error) {
	return PerformConfiguredLoginInteractive(ctx, "", opts)
}

// PerformConfiguredLoginInteractive selects a QR backend from the core config
// before starting the terminal login flow. An empty path uses the native backend.
func PerformConfiguredLoginInteractive(
	ctx context.Context,
	configPath string,
	opts AuthFlowOpts,
) (botToken, userID, accountID, baseURL string, err error) {
	driver, err := openQRDriver(ctx, configPath, opts)
	if err != nil {
		return "", "", "", "", err
	}
	defer driver.close(ctx)
	logger.InfoC("weixin", "Requesting Weixin QR code...")
	state, content, err := driver.start(ctx)
	if err != nil {
		return "", "", "", "", err
	}

	fmt.Println("\nPlease scan the following QR code with WeChat to login:")
	qrterminal.GenerateWithConfig(content, qrterminal.Config{
		Level: qrterminal.L, Writer: os.Stdout, HalfBlocks: true,
	})
	fmt.Printf("\nQR Code Link: %s\n\n", content)
	fmt.Println("Waiting for scan...")

	timeoutCtx, cancel := context.WithDeadline(ctx, state.ExpiresAt)
	defer cancel()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	scannedPrinted := false
	for {
		select {
		case <-timeoutCtx.Done():
			return "", "", "", "", fmt.Errorf("WeChat QR login: %w", timeoutCtx.Err())
		case <-ticker.C:
			response, err := driver.poll(timeoutCtx, &state)
			if err != nil {
				if driver.plugin != nil {
					return "", "", "", "", err
				}
				continue
			}
			switch state.Status {
			case qrScanned:
				if !scannedPrinted {
					fmt.Println("QR Code scanned. Confirm login in WeChat.")
					scannedPrinted = true
				}
			case qrConfirmed:
				if response.BotToken == "" || response.IlinkBotID == "" {
					return "", "", "", "", fmt.Errorf("login confirmed without a bot token or account ID")
				}
				return response.BotToken, response.IlinkUserID, response.IlinkBotID, response.Baseurl, nil
			case qrExpired:
				return "", "", "", "", fmt.Errorf("WeChat QR code expired")
			}
		}
	}
}
