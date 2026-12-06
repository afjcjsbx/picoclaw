//go:build !custom_channels || channel_weixin

package auth

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/sipeed/picoclaw/cmd/picoclaw/internal"
	"github.com/sipeed/picoclaw/pkg/channels/weixin"
	"github.com/sipeed/picoclaw/pkg/logger"
)

func newWeixinCommand() *cobra.Command {
	var baseURL string
	var proxy string
	var timeout int
	var stdio bool

	cmd := &cobra.Command{
		Use:   "weixin",
		Short: "Connect a WeChat personal account via QR code",
		Args:  cobra.NoArgs,
		Long: `Start the interactive Weixin (WeChat personal) QR code login flow.

A QR code is displayed in the terminal. Scan it with the WeChat mobile app
to authorize your account. On success, the bot token is saved to the picoclaw
config so you can start the gateway immediately.

Example:
  picoclaw auth weixin`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			flowOpts := weixin.AuthFlowOpts{
				BaseURL: baseURL,
				Proxy:   proxy,
				Timeout: time.Duration(timeout) * time.Second,
			}
			if stdio {
				logger.RedirectConsole(io.Discard)
				return weixin.ServeQRRequest(
					cmd.Context(),
					internal.GetConfigPath(),
					cmd.InOrStdin(),
					cmd.OutOrStdout(),
					flowOpts,
				)
			}
			return runWeixinOnboard(cmd.Context(), flowOpts)
		},
	}

	cmd.Flags().StringVar(&baseURL, "base-url", weixin.DefaultQRBaseURL, "iLink API base URL")
	cmd.Flags().StringVar(&proxy, "proxy", "", "HTTP proxy URL (e.g. http://localhost:7890)")
	cmd.Flags().IntVar(&timeout, "timeout", 300, "Login timeout in seconds")

	cmd.Flags().BoolVar(&stdio, "json", false, "Read a QR request from stdin and return JSON")
	_ = cmd.Flags().MarkHidden("json")

	return cmd
}

func registerWeixinCommand(cmd *cobra.Command) {
	cmd.AddCommand(newWeixinCommand())
}

func runWeixinOnboard(ctx context.Context, opts weixin.AuthFlowOpts) error {
	fmt.Println("Starting Weixin (WeChat personal) login...")
	configPath := internal.GetConfigPath()
	botToken, userID, accountID, returnedBaseURL, err := weixin.PerformConfiguredLoginInteractive(ctx, configPath, opts)
	if err != nil {
		return fmt.Errorf("login failed: %w", err)
	}

	binding := weixin.StatusResponse{BotToken: botToken, IlinkBotID: accountID, Baseurl: returnedBaseURL}
	if err := weixin.SaveQRBinding(configPath, binding, opts.BaseURL, opts.Proxy); err != nil {
		return err
	}

	fmt.Printf("\nLogin successful. Account ID: %s\n", accountID)
	if userID != "" {
		fmt.Printf("User ID: %s\n", userID)
	}
	fmt.Println("Config updated. Start the gateway with: picoclaw gateway")
	fmt.Println("To restrict who can send messages, set channels.weixin.allow_from in your config.")
	return nil
}
