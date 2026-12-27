//go:build !no_mcp

package mcp

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/isolation"
)

func TestParseEnvAssignments(t *testing.T) {
	env, err := parseEnvAssignments([]string{"TOKEN=abc", " SPACED =value=with=equals"})
	if err != nil {
		t.Fatalf("parseEnvAssignments() error = %v", err)
	}
	want := map[string]string{"TOKEN": "abc", "SPACED": "value=with=equals"}
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("parseEnvAssignments() = %v, want %v", env, want)
	}

	if _, err := parseEnvAssignments([]string{"NO_EQUALS"}); err == nil {
		t.Fatal("parseEnvAssignments(no separator) = nil, want error")
	}
	if _, err := parseEnvAssignments([]string{"=value"}); err == nil {
		t.Fatal("parseEnvAssignments(empty key) = nil, want error")
	}
	if env, err := parseEnvAssignments(nil); err != nil || env != nil {
		t.Fatalf("parseEnvAssignments(nil) = (%v, %v), want (nil, nil)", env, err)
	}
}

func TestParseHeaderAssignments(t *testing.T) {
	headers, err := parseHeaderAssignments([]string{"Authorization: Bearer x", "X-Trace=1"})
	if err != nil {
		t.Fatalf("parseHeaderAssignments() error = %v", err)
	}
	want := map[string]string{"Authorization": "Bearer x", "X-Trace": "1"}
	if !reflect.DeepEqual(headers, want) {
		t.Fatalf("parseHeaderAssignments() = %v, want %v", headers, want)
	}

	if _, err := parseHeaderAssignments([]string{"NoSeparator"}); err == nil {
		t.Fatal("parseHeaderAssignments(no separator) = nil, want error")
	}
	if _, err := parseHeaderAssignments([]string{": value"}); err == nil {
		t.Fatal("parseHeaderAssignments(empty name) = nil, want error")
	}
}

func TestParseAddArgsRejectsConflictingDeferredFlags(t *testing.T) {
	if _, _, _, err := parseAddArgs([]string{"fs", "npx", "server", "--deferred", "--no-deferred"}); err == nil {
		t.Fatal("parseAddArgs(--deferred --no-deferred) = nil, want conflict error")
	}
	opts, target, _, err := parseAddArgs([]string{"fs", "npx", "server", "--no-deferred"})
	if err != nil {
		t.Fatalf("parseAddArgs(--no-deferred) error = %v", err)
	}
	if opts.Deferred == nil || *opts.Deferred {
		t.Fatalf("opts.Deferred = %v, want explicit false", opts.Deferred)
	}
	if target.Name != "fs" || target.Command != "npx" {
		t.Fatalf("target = %+v, want fs/npx", target)
	}
}

func TestParseAddArgsToolFilters(t *testing.T) {
	opts, _, _, err := parseAddArgs([]string{
		"fs", "npx", "server",
		"--allow-tools", "search",
		"--allow-tools=fetch",
		"--exclude-tools", "create_issue",
	})
	if err != nil {
		t.Fatalf("parseAddArgs() error = %v", err)
	}
	if want := []string{"search", "fetch"}; !reflect.DeepEqual(opts.AllowTools, want) {
		t.Fatalf("opts.AllowTools = %v, want %v", opts.AllowTools, want)
	}
	if want := []string{"create_issue"}; !reflect.DeepEqual(opts.ExcludeTools, want) {
		t.Fatalf("opts.ExcludeTools = %v, want %v", opts.ExcludeTools, want)
	}

	if _, _, _, err := parseAddArgs([]string{"fs", "npx", "server", "--allow-tools"}); err == nil {
		t.Fatal("parseAddArgs(--allow-tools with no value) = nil, want error")
	}
}

func TestBuildServerConfigAppliesToolFilters(t *testing.T) {
	server, err := buildServerConfig("npx", []string{"server"}, addOptions{
		Transport:    "stdio",
		AllowTools:   []string{" search ", "fetch", "SEARCH"},
		ExcludeTools: []string{"create_issue", ""},
	})
	if err != nil {
		t.Fatalf("buildServerConfig() error = %v", err)
	}
	if want := []string{"search", "fetch"}; !reflect.DeepEqual(server.AllowTools, want) {
		t.Fatalf("server.AllowTools = %v, want %v", server.AllowTools, want)
	}
	if want := []string{"create_issue"}; !reflect.DeepEqual(server.ExcludeTools, want) {
		t.Fatalf("server.ExcludeTools = %v, want %v", server.ExcludeTools, want)
	}
}

func TestLoadConfigConfiguresIsolation(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	configPath := filepath.Join(home, "config.json")
	raw := `{"version":3,"isolation":{"enabled":true,"backend":"docker","docker":{"image":"alpine:3.20"}}}`
	if err := os.WriteFile(configPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(config.EnvConfig, configPath)
	t.Cleanup(func() { isolation.Configure(config.DefaultConfig()) })

	if _, err := loadConfig(); err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	cfg := isolation.CurrentConfig()
	if !cfg.Enabled || cfg.Backend != config.IsolationBackendDocker {
		t.Fatalf("isolation.CurrentConfig() = %+v, want enabled docker backend", cfg)
	}
}
