//go:build !no_mcp

package mcp

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/fileutil"
)

type addOptions struct {
	Env          []string
	EnvFile      string
	InheritEnv   bool
	Headers      []string
	Transport    string
	Force        bool
	Deferred     *bool // nil = not set, true = deferred, false = not deferred
	AllowTools   []string
	ExcludeTools []string
}

// addTarget is the positional part of "mcp add": the server name plus the
// remote URL or local command with its arguments.
type addTarget struct {
	Name    string
	Command string
	Args    []string
}

const addUsage = "usage: picoclaw mcp add [flags] <name> <command-or-url> [args...] " +
	"or picoclaw mcp add [flags] <name> -- <command> [args...]"

func newAddCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:                "add [flags] <name> <command-or-url> [args...]",
		Short:              "Add or update an MCP server",
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts, target, showHelp, err := parseAddArgs(stripLeadingGlobalFlags(cmd, args))
			if showHelp {
				return cmd.Help()
			}
			if err != nil {
				return err
			}

			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			if cfg.Tools.MCP.Servers == nil {
				cfg.Tools.MCP.Servers = make(map[string]config.MCPServerConfig)
			}

			if _, exists := cfg.Tools.MCP.Servers[target.Name]; exists && !opts.Force {
				var overwrite bool

				overwrite, err = confirmOverwrite(cmd.InOrStdin(), cmd.OutOrStdout(), target.Name)
				if err != nil {
					return fmt.Errorf("failed to confirm overwrite: %w", err)
				}
				if !overwrite {
					return fmt.Errorf("aborted: MCP server %q already exists", target.Name)
				}
			}

			server, err := buildServerConfig(target.Command, target.Args, opts)
			if err != nil {
				return err
			}

			cfg.Tools.MCP.Enabled = true
			cfg.Tools.MCP.Servers[target.Name] = server

			if err := saveValidatedConfig(cfg); err != nil {
				return err
			}

			fmt.Fprintf(cmd.OutOrStdout(), "✓ MCP server %q saved.\n", target.Name)
			return nil
		},
	}

	flags := cmd.Flags()
	flags.StringArrayP("env", "e", nil, "Environment variable in KEY=value format (repeatable, saved to config)")
	flags.String("env-file", "", "Path to an env file for stdio servers (recommended for secrets)")
	flags.Bool("inherit-env", false, "Pass the full parent environment to this stdio server")
	flags.StringArrayP("header", "H", nil, "HTTP header in 'Name: Value' or 'Name=Value' format (repeatable)")
	flags.StringP("transport", "t", "stdio", "Transport type: stdio, http / streamable-http, or sse")
	flags.BoolP("force", "f", false, "Overwrite an existing server without prompting")
	flags.Bool("deferred", false, "Mark server as deferred (tools hidden until explicitly activated)")
	flags.Bool("no-deferred", false, "Mark server as non-deferred (tools always active)")
	flags.StringArray("allow-tools", nil, "Only register these raw MCP tool names for this server (repeatable)")
	flags.StringArray("exclude-tools", nil, "Do not register these raw MCP tool names for this server (repeatable)")

	return cmd
}

// stripLeadingGlobalFlags removes root persistent flags that Cobra forwards as
// positional arguments when a subcommand disables flag parsing. Only leading
// flags are removed: after the first positional argument, a dash-prefixed value
// belongs to the wrapped MCP server command line.
func stripLeadingGlobalFlags(cmd *cobra.Command, args []string) []string {
	if cmd == nil || len(args) == 0 {
		return args
	}

	persistent := cmd.Root().PersistentFlags()
	for len(args) > 0 {
		arg := args[0]
		if arg == "--" || !strings.HasPrefix(arg, "-") {
			break
		}

		name := strings.TrimLeft(arg, "-")
		hasValue := false
		if key, _, ok := strings.Cut(name, "="); ok {
			name, hasValue = key, true
		}

		flag := persistent.Lookup(name)
		if flag == nil {
			break
		}

		args = args[1:]
		if !hasValue && flag.NoOptDefVal == "" && len(args) > 0 {
			args = args[1:]
		}
	}
	return args
}

func parseAddArgs(args []string) (addOptions, addTarget, bool, error) {
	opts := addOptions{Transport: "stdio"}
	var positional []string
	serverArgs := make([]string, 0)
	explicitCommand := make([]string, 0)

	for i := 0; i < len(args); i++ {
		arg := args[i]

		switch {
		case arg == "--help" || arg == "-h":
			return addOptions{}, addTarget{}, true, nil
		case arg == "--":
			if i+1 < len(args) {
				explicitCommand = append(explicitCommand, args[i+1:]...)
			}
			i = len(args)
		case arg == "--force" || arg == "-f":
			opts.Force = true
		case arg == "--inherit-env":
			opts.InheritEnv = true
		case arg == "--deferred":
			if opts.Deferred != nil && !*opts.Deferred {
				return addOptions{}, addTarget{}, false, errors.New("cannot use --deferred together with --no-deferred")
			}
			t := true
			opts.Deferred = &t
		case arg == "--no-deferred":
			if opts.Deferred != nil && *opts.Deferred {
				return addOptions{}, addTarget{}, false, errors.New("cannot use --deferred together with --no-deferred")
			}
			f := false
			opts.Deferred = &f
		case arg == "--transport" || arg == "-t":
			if i+1 >= len(args) {
				return addOptions{}, addTarget{}, false, fmt.Errorf("missing value for %s", arg)
			}
			i++
			opts.Transport = args[i]
		case strings.HasPrefix(arg, "--transport="):
			opts.Transport = strings.TrimPrefix(arg, "--transport=")
		case arg == "--env" || arg == "-e":
			if i+1 >= len(args) {
				return addOptions{}, addTarget{}, false, fmt.Errorf("missing value for %s", arg)
			}
			i++
			opts.Env = append(opts.Env, args[i])
		case arg == "--env-file":
			if i+1 >= len(args) {
				return addOptions{}, addTarget{}, false, fmt.Errorf("missing value for %s", arg)
			}
			i++
			opts.EnvFile = args[i]
		case strings.HasPrefix(arg, "--env="):
			opts.Env = append(opts.Env, strings.TrimPrefix(arg, "--env="))
		case strings.HasPrefix(arg, "--env-file="):
			opts.EnvFile = strings.TrimPrefix(arg, "--env-file=")
		case arg == "--allow-tools":
			if i+1 >= len(args) {
				return addOptions{}, addTarget{}, false, fmt.Errorf("missing value for %s", arg)
			}
			i++
			opts.AllowTools = append(opts.AllowTools, args[i])
		case strings.HasPrefix(arg, "--allow-tools="):
			opts.AllowTools = append(opts.AllowTools, strings.TrimPrefix(arg, "--allow-tools="))
		case arg == "--exclude-tools":
			if i+1 >= len(args) {
				return addOptions{}, addTarget{}, false, fmt.Errorf("missing value for %s", arg)
			}
			i++
			opts.ExcludeTools = append(opts.ExcludeTools, args[i])
		case strings.HasPrefix(arg, "--exclude-tools="):
			opts.ExcludeTools = append(opts.ExcludeTools, strings.TrimPrefix(arg, "--exclude-tools="))
		case arg == "--header" || arg == "-H":
			if i+1 >= len(args) {
				return addOptions{}, addTarget{}, false, fmt.Errorf("missing value for %s", arg)
			}
			i++
			opts.Headers = append(opts.Headers, args[i])
		case strings.HasPrefix(arg, "--header="):
			opts.Headers = append(opts.Headers, strings.TrimPrefix(arg, "--header="))
		case strings.HasPrefix(arg, "-") && len(positional) >= 2:
			serverArgs = append(serverArgs, args[i:]...)
			i = len(args)
		default:
			positional = append(positional, arg)
		}
	}

	if len(explicitCommand) > 0 {
		if len(positional) != 1 {
			return addOptions{}, addTarget{}, false, errors.New(addUsage)
		}
		return opts, addTarget{
			Name:    positional[0],
			Command: explicitCommand[0],
			Args:    explicitCommand[1:],
		}, false, nil
	}

	if len(positional) < 2 {
		return addOptions{}, addTarget{}, false, errors.New(addUsage)
	}

	targetArgs := make([]string, 0, len(positional)-2+len(serverArgs))
	targetArgs = append(targetArgs, positional[2:]...)
	targetArgs = append(targetArgs, serverArgs...)

	return opts, addTarget{
		Name:    positional[0],
		Command: positional[1],
		Args:    targetArgs,
	}, false, nil
}

// cleanToolNameList trims whitespace, drops empty entries, and de-duplicates a
// tool-name list while preserving first-seen order. A nil/empty result leaves
// the corresponding allow/exclude filter unset.
func cleanToolNameList(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(names))
	out := make([]string, 0, len(names))
	for _, name := range names {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func buildServerConfig(target string, args []string, opts addOptions) (config.MCPServerConfig, error) {
	transport := config.NormalizeMCPTransportType(opts.Transport)
	if transport == "" {
		transport = "stdio"
	}
	switch transport {
	case "stdio", "http", "sse":
	default:
		return config.MCPServerConfig{}, fmt.Errorf("unsupported transport %q", opts.Transport)
	}

	env, err := parseEnvAssignments(opts.Env)
	if err != nil {
		return config.MCPServerConfig{}, err
	}
	headers, err := parseHeaderAssignments(opts.Headers)
	if err != nil {
		return config.MCPServerConfig{}, err
	}

	server := config.MCPServerConfig{
		Enabled:      true,
		Type:         transport,
		Deferred:     opts.Deferred,
		AllowTools:   cleanToolNameList(opts.AllowTools),
		ExcludeTools: cleanToolNameList(opts.ExcludeTools),
	}

	switch transport {
	case "http", "sse":
		if len(env) > 0 {
			return config.MCPServerConfig{}, fmt.Errorf("--env can only be used with stdio transport")
		}
		if strings.TrimSpace(opts.EnvFile) != "" {
			return config.MCPServerConfig{}, fmt.Errorf("--env-file can only be used with stdio transport")
		}
		if opts.InheritEnv {
			return config.MCPServerConfig{}, fmt.Errorf("--inherit-env can only be used with stdio transport")
		}
		if len(args) > 0 {
			return config.MCPServerConfig{}, fmt.Errorf("%s transport does not accept command arguments", transport)
		}
		parsedURL, err := url.ParseRequestURI(target)
		if err != nil || parsedURL.Scheme == "" || parsedURL.Host == "" {
			return config.MCPServerConfig{}, fmt.Errorf("invalid MCP URL %q", target)
		}
		server.URL = target
		server.Headers = headers
		return server, nil
	}

	if len(headers) > 0 {
		return config.MCPServerConfig{}, fmt.Errorf("--header can only be used with http or sse transport")
	}

	if looksLikeRemoteURL(target) {
		return config.MCPServerConfig{}, fmt.Errorf(
			"target %q looks like a remote MCP URL, but transport is %q. Use --transport http or --transport sse",
			target,
			transport,
		)
	}

	command := target
	commandArgs := append([]string(nil), args...)

	if err := validateLocalCommandPath(target); err != nil {
		return config.MCPServerConfig{}, err
	}
	if isLocalCommandPath(command) {
		command = fileutil.ExpandHome(command)
	}

	server.Command = command
	server.Args = commandArgs
	server.Env = env
	server.EnvFile = strings.TrimSpace(opts.EnvFile)
	server.InheritEnv = opts.InheritEnv

	return server, nil
}
