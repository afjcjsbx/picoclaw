package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultListenAddr     = "127.0.0.1:18791"
	defaultTimeoutSeconds = 300
	defaultMaxSessions    = 2
	serverName            = "browser-handoff"
	serverVersion         = "0.1.0"
)

type serverConfig struct {
	ListenAddr        string
	PublicURL         string
	SourceCDPEndpoint string
	BrowserPath       string
	BrowserArgs       []string
	AllowedHosts      []string
	Timeout           time.Duration
	MaxSessions       int
}

type stringListFlag []string

func (f *stringListFlag) String() string { return strings.Join(*f, ",") }

func (f *stringListFlag) Set(value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return errors.New("argument must not be empty")
	}
	*f = append(*f, value)
	return nil
}

func parseConfig(args []string, getenv func(string) string, output io.Writer) (serverConfig, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if output == nil {
		output = io.Discard
	}
	timeoutDefault, err := envInt(getenv, "BROWSER_HANDOFF_TIMEOUT_SECONDS", defaultTimeoutSeconds)
	if err != nil {
		return serverConfig{}, err
	}
	maxSessionsDefault, err := envInt(getenv, "BROWSER_HANDOFF_MAX_SESSIONS", defaultMaxSessions)
	if err != nil {
		return serverConfig{}, err
	}

	fs := flag.NewFlagSet(serverName, flag.ContinueOnError)
	fs.SetOutput(output)
	var (
		cfg          serverConfig
		allowedHosts string
		timeoutSecs  int
		maxSessions  int
	)
	var browserArgs stringListFlag
	fs.StringVar(&cfg.ListenAddr, "listen", envOr(getenv, "BROWSER_HANDOFF_LISTEN", defaultListenAddr),
		"loopback HTTP listen address for handoff pages and the live view WebSocket")
	fs.StringVar(&cfg.PublicURL, "public-url", strings.TrimSpace(getenv("BROWSER_HANDOFF_PUBLIC_URL")),
		"externally reachable base URL returned in handoff links (optional; defaults to http://<listen>)")
	fs.StringVar(&cfg.SourceCDPEndpoint, "source-cdp", strings.TrimSpace(getenv("BROWSER_HANDOFF_SOURCE_CDP")),
		"loopback CDP endpoint of the agent browser (for example http://127.0.0.1:9222)")
	fs.StringVar(&cfg.BrowserPath, "browser-path", strings.TrimSpace(getenv("BROWSER_HANDOFF_BROWSER_PATH")),
		"Chromium/Chrome executable used for isolated handoff browsers")
	fs.Var(
		&browserArgs,
		"browser-arg",
		"extra Chromium/Chrome argument for isolated handoff browsers (repeatable; replaces BROWSER_HANDOFF_BROWSER_ARGS, "+
			"which is whitespace-separated)",
	)
	fs.StringVar(&allowedHosts, "allowed-hosts", strings.TrimSpace(getenv("BROWSER_HANDOFF_ALLOWED_HOSTS")),
		"comma-separated hosts a handoff may target, subdomains included (required; * allows any HTTPS host)")
	fs.IntVar(&timeoutSecs, "timeout-seconds", timeoutDefault,
		"how long a handoff stays available before expiring")
	fs.IntVar(&maxSessions, "max-sessions", maxSessionsDefault,
		"maximum concurrent isolated browser sessions")
	if parseErr := fs.Parse(args); parseErr != nil {
		return serverConfig{}, parseErr
	}
	if fs.NArg() != 0 {
		return serverConfig{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	cfg.ListenAddr = strings.TrimSpace(cfg.ListenAddr)
	host, port, err := net.SplitHostPort(cfg.ListenAddr)
	if err != nil {
		return serverConfig{}, fmt.Errorf("listen address must be host:port: %w", err)
	}
	if strings.TrimSpace(host) == "" {
		return serverConfig{}, errors.New("listen address must include a host (for example 127.0.0.1:18791)")
	}
	portNum, err := strconv.Atoi(port)
	if err != nil || portNum < 0 || portNum > 65535 {
		return serverConfig{}, fmt.Errorf("listen address has an invalid port %q", port)
	}
	if timeoutSecs <= 0 {
		return serverConfig{}, errors.New("timeout-seconds must be positive")
	}
	if maxSessions <= 0 {
		return serverConfig{}, errors.New("max-sessions must be positive")
	}
	if cfg.PublicURL != "" {
		cfg.PublicURL, err = normalizePublicURL(cfg.PublicURL)
		if err != nil {
			return serverConfig{}, err
		}
	}
	cfg.SourceCDPEndpoint = strings.TrimSpace(cfg.SourceCDPEndpoint)
	cfg.BrowserPath = strings.TrimSpace(cfg.BrowserPath)
	// Like every other setting, the flag wins over the environment: any
	// --browser-arg replaces the environment list instead of adding to it, so a
	// flag can drop an argument such as --no-sandbox that the environment sets.
	if len(browserArgs) > 0 {
		cfg.BrowserArgs = append([]string(nil), browserArgs...)
	} else {
		cfg.BrowserArgs = strings.Fields(getenv("BROWSER_HANDOFF_BROWSER_ARGS"))
	}
	cfg.AllowedHosts = splitHostList(allowedHosts)
	if len(cfg.AllowedHosts) == 0 {
		return serverConfig{}, errors.New(
			"allowed-hosts is required: list the hosts a handoff may target " +
				"(comma-separated, subdomains included), or * to allow any HTTPS host")
	}
	cfg.Timeout = time.Duration(timeoutSecs) * time.Second
	cfg.MaxSessions = maxSessions
	return cfg, nil
}

func envOr(getenv func(string) string, key, fallback string) string {
	if value := strings.TrimSpace(getenv(key)); value != "" {
		return value
	}
	return fallback
}

func envInt(getenv func(string) string, key string, fallback int) (int, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer: %w", key, err)
	}
	return value, nil
}

func normalizePublicURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil || parsed.Host == "" || parsed.Hostname() == "" {
		return "", errors.New("public-url must be a valid absolute http or https URL")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("public-url must use http or https")
	}
	if parsed.User != nil {
		return "", errors.New("public-url must not contain credentials")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("public-url must not contain a query or fragment")
	}
	if path := strings.TrimRight(parsed.Path, "/"); path != "" {
		return "", errors.New("public-url must not contain a path")
	}
	return scheme + "://" + parsed.Host, nil
}

func splitHostList(raw string) []string {
	parts := strings.Split(raw, ",")
	hosts := make([]string, 0, len(parts))
	for _, part := range parts {
		if host := strings.TrimSpace(part); host != "" {
			hosts = append(hosts, host)
		}
	}
	return hosts
}

// handoffBaseURL returns the externally visible base URL used to build
// handoff links. When public-url is empty it derives a loopback URL from the
// actual listener address, which also resolves an ephemeral port.
func (c serverConfig) handoffBaseURL(listenAddr net.Addr) (string, error) {
	if c.PublicURL != "" {
		return c.PublicURL, nil
	}
	if listenAddr == nil {
		return "", errors.New("handoff listener address is unavailable")
	}
	tcpAddr, ok := listenAddr.(*net.TCPAddr)
	if !ok {
		return "", fmt.Errorf("handoff listener is not TCP: %T", listenAddr)
	}
	host := "127.0.0.1"
	if tcpAddr.IP != nil && !tcpAddr.IP.IsUnspecified() {
		host = tcpAddr.IP.String()
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(tcpAddr.Port)), nil
}
