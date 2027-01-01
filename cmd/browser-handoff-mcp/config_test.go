package main

import (
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func envMap(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

// allowedHostsArgs satisfies the required --allowed-hosts so a test can focus
// on one other setting.
var allowedHostsArgs = []string{"--allowed-hosts", "example.test"}

func TestParseConfigDefaults(t *testing.T) {
	t.Parallel()
	cfg, err := parseConfig(allowedHostsArgs, envMap(nil), io.Discard)
	if err != nil {
		t.Fatalf("parseConfig() error = %v", err)
	}
	if cfg.ListenAddr != defaultListenAddr {
		t.Fatalf("ListenAddr = %q, want %q", cfg.ListenAddr, defaultListenAddr)
	}
	if cfg.PublicURL != "" || cfg.SourceCDPEndpoint != "" || cfg.BrowserPath != "" {
		t.Fatalf("unexpected optional defaults: %+v", cfg)
	}
	if cfg.Timeout != time.Duration(defaultTimeoutSeconds)*time.Second {
		t.Fatalf("Timeout = %v", cfg.Timeout)
	}
	if cfg.MaxSessions != defaultMaxSessions {
		t.Fatalf("MaxSessions = %d", cfg.MaxSessions)
	}
	if len(cfg.AllowedHosts) != 1 || cfg.AllowedHosts[0] != "example.test" {
		t.Fatalf("AllowedHosts = %v", cfg.AllowedHosts)
	}
}

func TestParseConfigRequiresAllowedHosts(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		args []string
		env  map[string]string
	}{
		"unset":      {},
		"empty flag": {args: []string{"--allowed-hosts", " , "}},
		"empty env":  {env: map[string]string{"BROWSER_HANDOFF_ALLOWED_HOSTS": " "}},
	} {
		if _, err := parseConfig(tc.args, envMap(tc.env), io.Discard); err == nil ||
			!strings.Contains(err.Error(), "allowed-hosts") {
			t.Errorf("%s: error = %v, want allowed-hosts requirement", name, err)
		}
	}
	cfg, err := parseConfig([]string{"--allowed-hosts", "*"}, envMap(nil), io.Discard)
	if err != nil || len(cfg.AllowedHosts) != 1 || cfg.AllowedHosts[0] != "*" {
		t.Fatalf("wildcard config = %+v, err = %v", cfg, err)
	}
}

func TestParseConfigEnvAndFlagOverrides(t *testing.T) {
	t.Parallel()
	env := envMap(map[string]string{
		"BROWSER_HANDOFF_LISTEN":          "127.0.0.1:18000",
		"BROWSER_HANDOFF_PUBLIC_URL":      "https://env.example.test",
		"BROWSER_HANDOFF_SOURCE_CDP":      "http://127.0.0.1:9222",
		"BROWSER_HANDOFF_BROWSER_PATH":    "/env/chromium",
		"BROWSER_HANDOFF_ALLOWED_HOSTS":   "env.example.test,.Sub.Example.Test",
		"BROWSER_HANDOFF_TIMEOUT_SECONDS": "120",
		"BROWSER_HANDOFF_MAX_SESSIONS":    "3",
	})
	cfg, err := parseConfig(nil, env, io.Discard)
	if err != nil {
		t.Fatalf("parseConfig(env) error = %v", err)
	}
	if cfg.ListenAddr != "127.0.0.1:18000" || cfg.PublicURL != "https://env.example.test" {
		t.Fatalf("env config = %+v", cfg)
	}
	if cfg.SourceCDPEndpoint != "http://127.0.0.1:9222" || cfg.BrowserPath != "/env/chromium" {
		t.Fatalf("env optional config = %+v", cfg)
	}
	if cfg.Timeout != 120*time.Second || cfg.MaxSessions != 3 {
		t.Fatalf("env limits = timeout %v max %d", cfg.Timeout, cfg.MaxSessions)
	}
	if len(cfg.AllowedHosts) != 2 || cfg.AllowedHosts[0] != "env.example.test" ||
		cfg.AllowedHosts[1] != ".Sub.Example.Test" {
		t.Fatalf("AllowedHosts = %v", cfg.AllowedHosts)
	}

	cfg, err = parseConfig([]string{
		"--listen", "127.0.0.1:0",
		"--public-url", "https://flags.example.test/",
		"--source-cdp", "http://127.0.0.1:9333",
		"--browser-path", "/flags/chromium",
		"--allowed-hosts", "a.example.test, b.example.test",
		"--timeout-seconds", "45",
		"--max-sessions", "4",
	}, env, io.Discard)
	if err != nil {
		t.Fatalf("parseConfig(flags) error = %v", err)
	}
	if cfg.ListenAddr != "127.0.0.1:0" || cfg.PublicURL != "https://flags.example.test" {
		t.Fatalf("flag config = %+v", cfg)
	}
	if cfg.SourceCDPEndpoint != "http://127.0.0.1:9333" || cfg.BrowserPath != "/flags/chromium" {
		t.Fatalf("flag optional config = %+v", cfg)
	}
	if cfg.Timeout != 45*time.Second || cfg.MaxSessions != 4 {
		t.Fatalf("flag limits = timeout %v max %d", cfg.Timeout, cfg.MaxSessions)
	}
	if len(cfg.AllowedHosts) != 2 || cfg.AllowedHosts[0] != "a.example.test" ||
		cfg.AllowedHosts[1] != "b.example.test" {
		t.Fatalf("AllowedHosts = %v", cfg.AllowedHosts)
	}
}

func TestParseConfigBrowserArgs(t *testing.T) {
	t.Parallel()
	cfg, err := parseConfig(allowedHostsArgs, envMap(map[string]string{
		"BROWSER_HANDOFF_BROWSER_ARGS": "--no-sandbox --disable-gpu",
	}), io.Discard)
	if err != nil {
		t.Fatalf("parseConfig(env browser args) error = %v", err)
	}
	if len(cfg.BrowserArgs) != 2 || cfg.BrowserArgs[0] != "--no-sandbox" || cfg.BrowserArgs[1] != "--disable-gpu" {
		t.Fatalf("env BrowserArgs = %v", cfg.BrowserArgs)
	}
	cfg, err = parseConfig(append([]string{
		"--browser-arg", "--no-sandbox",
		"--browser-arg=--disable-gpu",
	}, allowedHostsArgs...), envMap(nil), io.Discard)
	if err != nil {
		t.Fatalf("parseConfig(flag browser args) error = %v", err)
	}
	if len(cfg.BrowserArgs) != 2 || cfg.BrowserArgs[0] != "--no-sandbox" || cfg.BrowserArgs[1] != "--disable-gpu" {
		t.Fatalf("flag BrowserArgs = %v", cfg.BrowserArgs)
	}
	if _, err = parseConfig(
		append([]string{"--browser-arg", "  "}, allowedHostsArgs...), envMap(nil), io.Discard,
	); err == nil {
		t.Fatal("empty browser arg was accepted")
	}
}

// Flags override the environment, including --browser-arg: it replaces the
// environment list, so a flag can drop an argument such as --no-sandbox.
func TestParseConfigBrowserArgFlagReplacesEnvironment(t *testing.T) {
	t.Parallel()
	env := envMap(map[string]string{"BROWSER_HANDOFF_BROWSER_ARGS": "--no-sandbox --disable-gpu"})
	cfg, err := parseConfig(append([]string{"--browser-arg", "--lang=de"}, allowedHostsArgs...), env, io.Discard)
	if err != nil {
		t.Fatalf("parseConfig() error = %v", err)
	}
	if len(cfg.BrowserArgs) != 1 || cfg.BrowserArgs[0] != "--lang=de" {
		t.Fatalf("BrowserArgs = %v, want only the flag's value", cfg.BrowserArgs)
	}
	cfg, err = parseConfig(allowedHostsArgs, env, io.Discard)
	if err != nil || len(cfg.BrowserArgs) != 2 || cfg.BrowserArgs[0] != "--no-sandbox" {
		t.Fatalf("without the flag BrowserArgs = %v, %v; want the environment list", cfg.BrowserArgs, err)
	}
}

func TestParseConfigRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
		env  map[string]string
	}{
		{name: "unexpected positional", args: []string{"extra"}},
		{name: "listen missing host", args: []string{"--listen", ":18791"}},
		{name: "listen bad port", args: []string{"--listen", "127.0.0.1:notaport"}},
		{name: "listen missing port", args: []string{"--listen", "127.0.0.1"}},
		{name: "zero timeout", args: []string{"--timeout-seconds", "0"}},
		{name: "negative max sessions", args: []string{"--max-sessions", "-1"}},
		{name: "invalid timeout env", env: map[string]string{"BROWSER_HANDOFF_TIMEOUT_SECONDS": "abc"}},
		{name: "invalid max sessions env", env: map[string]string{"BROWSER_HANDOFF_MAX_SESSIONS": "1.5"}},
		{name: "public url scheme", args: []string{"--public-url", "ftp://example.test"}},
		{name: "public url missing host", args: []string{"--public-url", "https:///path"}},
		{name: "public url credentials", args: []string{"--public-url", "https://user:pass@example.test"}},
		{name: "public url query", args: []string{"--public-url", "https://example.test/?a=1"}},
		{name: "public url fragment", args: []string{"--public-url", "https://example.test/#x"}},
		{name: "public url path", args: []string{"--public-url", "https://example.test/prefix"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := envMap(tc.env)
			args := append(append([]string(nil), tc.args...), allowedHostsArgs...)
			if _, err := parseConfig(args, env, io.Discard); err == nil {
				t.Fatalf("parseConfig(%v, %v) succeeded, want error", tc.args, tc.env)
			}
		})
	}
}

func TestHandoffBaseURL(t *testing.T) {
	t.Parallel()
	cfg := serverConfig{}
	base, err := cfg.handoffBaseURL(&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 18791})
	if err != nil || base != "http://127.0.0.1:18791" {
		t.Fatalf("loopback base = %q, err = %v", base, err)
	}
	base, err = cfg.handoffBaseURL(&net.TCPAddr{IP: net.IPv4zero, Port: 19000})
	if err != nil || base != "http://127.0.0.1:19000" {
		t.Fatalf("unspecified base = %q, err = %v", base, err)
	}
	base, err = cfg.handoffBaseURL(&net.TCPAddr{IP: net.ParseIP("::1"), Port: 19001})
	if err != nil || base != "http://[::1]:19001" {
		t.Fatalf("ipv6 loopback base = %q, err = %v", base, err)
	}
	if _, addrErr := cfg.handoffBaseURL(nil); addrErr == nil {
		t.Fatal("nil listener address accepted")
	}
	cfg.PublicURL = "https://handoff.example.test"
	base, err = cfg.handoffBaseURL(&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 1234})
	if err != nil || base != "https://handoff.example.test" {
		t.Fatalf("public base = %q, err = %v", base, err)
	}
}

func TestConfigErrorsMentionUsefulContext(t *testing.T) {
	t.Parallel()
	_, err := parseConfig(
		append([]string{"--public-url", "https://example.test/path"}, allowedHostsArgs...), envMap(nil), io.Discard,
	)
	if err == nil || !strings.Contains(err.Error(), "public-url") {
		t.Fatalf("error = %v, want public-url context", err)
	}
}
