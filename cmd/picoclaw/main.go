// PicoClaw - Ultra-lightweight personal AI agent
// Inspired by and based on nanobot: https://github.com/HKUDS/nanobot
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package main

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal"
	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal/agent"
	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal/auth"
	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal/backupcmd"
	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal/cliui"
	configcmd "github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal/config"
	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal/cron"
	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal/gateway"
	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal/mcp"
	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal/model"
	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal/onboard"
	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal/plugin"
	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal/skills"
	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal/status"
	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal/usage"
	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal/version"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/memlimit"
	"github.com/afjcjsbx/picoclaw/pkg/updater"
)

var rootNoColor bool

// initTermuxSSL detects Termux environment and sets SSL_CERT_FILE if not already set.
// This fixes X509 certificate errors when running PicoClaw inside Termux or termux-chroot.
// See: https://github.com/sipeed/picoclaw/issues/2944
func initTermuxSSL() {
	// Only applicable on Linux/Android
	if runtime.GOOS != "linux" && runtime.GOOS != "android" {
		return
	}

	// Skip if already set
	if os.Getenv("SSL_CERT_FILE") != "" {
		return
	}

	// Check for Termux prefix in PATH or HOME
	home := os.Getenv("HOME")
	path := os.Getenv("PATH")

	isTermux := strings.Contains(home, "com.termux") ||
		strings.Contains(path, "com.termux") ||
		strings.Contains(home, "/data/data/com.termux")

	if !isTermux {
		return
	}

	// Check common CA bundle locations in Termux
	caPaths := []string{
		"$PREFIX/etc/tls/cert.pem",
		os.Getenv("PREFIX") + "/etc/tls/cert.pem",
		"/data/data/com.termux/files/usr/etc/tls/cert.pem",
		"/usr/etc/tls/cert.pem",
	}

	for _, caPath := range caPaths {
		expanded := os.ExpandEnv(caPath)
		if _, err := os.Stat(expanded); err == nil {
			os.Setenv("SSL_CERT_FILE", expanded)
			return
		}
	}
}

func syncCliUIColor(root *cobra.Command) {
	no, _ := root.PersistentFlags().GetBool("no-color")
	cliui.Init(no || os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb")
}

// earlyColorDisabled matches lipgloss/banner behavior from env and argv before Cobra parses flags.
func earlyColorDisabled() bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return true
	}
	for i := 1; i < len(os.Args); i++ {
		arg := os.Args[i]
		if arg == "--no-color" || arg == "--no-color=true" || arg == "--no-color=1" {
			return true
		}
	}
	return false
}

func NewPicoclawCommand() *cobra.Command {
	short := fmt.Sprintf("%s PicoClaw — personal AI assistant", internal.Logo)
	long := fmt.Sprintf(`%s PicoClaw is a lightweight personal AI assistant.

Version: %s`, internal.Logo, config.FormatVersion())

	cmd := &cobra.Command{
		Use:   "picoclaw",
		Short: short,
		Long:  long,
		Example: `picoclaw version
picoclaw onboard
picoclaw --no-color status`,
		SilenceErrors: true,
		// Avoid plain UsageString() on stderr/stdout when a command fails; cliui
		// renders matching panels on stderr instead.
		SilenceUsage: true,
		PersistentPreRun: func(c *cobra.Command, _ []string) {
			syncCliUIColor(c.Root())
		},
	}

	cmd.PersistentFlags().BoolVar(&rootNoColor, "no-color", false,
		"Disable colors (boxed layout unchanged)")

	cmd.SetHelpFunc(func(c *cobra.Command, _ []string) {
		syncCliUIColor(c.Root())
		fmt.Fprint(c.OutOrStdout(), cliui.RenderCommandHelp(c))
	})

	cmd.AddCommand(
		configcmd.NewConfigCommand(),
		onboard.NewOnboardCommand(),
		agent.NewAgentCommand(),
		auth.NewAuthCommand(),
		gateway.NewGatewayCommand(),
		status.NewStatusCommand(),
		usage.NewUsageCommand(),
		cron.NewCronCommand(),
		mcp.NewMCPCommand(),
		plugin.NewPluginCommand(),
		backupcmd.NewBackupCommand(),
		backupcmd.NewRestoreCommand(),
		skills.NewSkillsCommand(),
		model.NewModelCommand(),
		updater.NewUpdateCommand("picoclaw"),
		version.NewVersionCommand(),
	)

	return cmd
}

const (
	colorBlue = "\033[1;38;2;62;93;185m"
	colorRed  = "\033[1;38;2;213;70;70m"
	banner    = "\r\n" +
		colorBlue + "██████╗ ██╗ ██████╗ ██████╗ " + colorRed + " ██████╗██╗      █████╗ ██╗    ██╗\n" +
		colorBlue + "██╔══██╗██║██╔════╝██╔═══██╗" + colorRed + "██╔════╝██║     ██╔══██╗██║    ██║\n" +
		colorBlue + "██████╔╝██║██║     ██║   ██║" + colorRed + "██║     ██║     ███████║██║ █╗ ██║\n" +
		colorBlue + "██╔═══╝ ██║██║     ██║   ██║" + colorRed + "██║     ██║     ██╔══██║██║███╗██║\n" +
		colorBlue + "██║     ██║╚██████╗╚██████╔╝" + colorRed + "╚██████╗███████╗██║  ██║╚███╔███╔╝\n" +
		colorBlue + "╚═╝     ╚═╝ ╚═════╝ ╚═════╝ " + colorRed + " ╚═════╝╚══════╝╚═╝  ╚═╝ ╚══╝╚══╝\n " +
		"\033[0m\r\n"
	plainBanner = "\r\n" +
		"██████╗ ██╗ ██████╗ ██████╗  ██████╗██╗      █████╗ ██╗    ██╗\n" +
		"██╔══██╗██║██╔════╝██╔═══██╗██╔════╝██║     ██╔══██╗██║    ██║\n" +
		"██████╔╝██║██║     ██║   ██║██║     ██║     ███████║██║ █╗ ██║\n" +
		"██╔═══╝ ██║██║     ██║   ██║██║     ██║     ██╔══██║██║███╗██║\n" +
		"██║     ██║╚██████╗╚██████╔╝╚██████╗███████╗██║  ██║╚███╔███╔╝\n" +
		"╚═╝     ╚═╝ ╚═════╝ ╚═════╝  ╚═════╝╚══════╝╚═╝  ╚═╝ ╚══╝╚══╝\n " +
		"\r\n"
)

// machineOutputFlag is the flag that makes a command write machine-readable output.
const machineOutputFlag = "json"

// machineOutputRequested reports whether the command selected by args writes
// machine-readable output. The flags are parsed by cobra, so the answer matches
// what the command sees: `--json=1` counts, and a value that only looks like
// the flag, as in `usage -s --json`, does not. The probe builds its own command
// tree, so the command that runs keeps unparsed flags.
func machineOutputRequested(args []string) bool {
	cmd, rest, err := NewPicoclawCommand().Find(args)
	if err != nil {
		return false
	}
	if cmd.ParseFlags(rest) != nil {
		return false
	}
	if cmd.Flags().Lookup(machineOutputFlag) != nil {
		enabled, err := cmd.Flags().GetBool(machineOutputFlag)
		if err == nil && enabled {
			return true
		}
	}
	if cmd.Flags().Lookup("output-format") != nil {
		format, err := cmd.Flags().GetString("output-format")
		if err == nil {
			switched := strings.ToLower(strings.TrimSpace(format))
			if switched == "json" || switched == "stream-json" {
				return true
			}
		}
	}
	return false
}

func main() {
	// Initialize Termux SSL certificate detection before anything else
	initTermuxSSL()

	// Apply memory/GC tuning from the environment before any work starts.
	memlimit.Apply()

	cliui.Init(earlyColorDisabled())

	diag := io.Writer(os.Stdout)
	if machineOutputRequested(os.Args[1:]) {
		diag = io.Discard
		logger.RedirectConsole(os.Stderr)
	}

	if earlyColorDisabled() {
		fmt.Fprint(diag, plainBanner)
	} else {
		fmt.Fprintf(diag, "%s", banner)
	}

	tzEnv := os.Getenv("TZ")
	if tzEnv != "" {
		fmt.Fprintln(diag, "TZ environment:", tzEnv)
		zoneinfoEnv := os.Getenv("ZONEINFO")
		fmt.Fprintln(diag, "ZONEINFO environment:", zoneinfoEnv)
		loc, err := time.LoadLocation(tzEnv)
		if err != nil {
			fmt.Fprintln(diag, "Error loading time zone:", err)
		} else {
			fmt.Fprintln(diag, "Time zone loaded successfully:", loc)
			time.Local = loc //nolint:gosmopolitan // We intentionally set local timezone from TZ env
		}
	}

	cmd := NewPicoclawCommand()
	last, err := cmd.ExecuteC()
	if err != nil {
		syncCliUIColor(cmd)
		fmt.Fprint(os.Stderr, cliui.FormatCLIError(err.Error(), last))
		os.Exit(1)
	}
}
