package config

import (
	"encoding/json"
	"testing"
)

func TestIsolationDockerConfigRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	if got := cfg.Isolation.EffectiveBackend(); got != IsolationBackendAuto {
		t.Fatalf("EffectiveBackend() = %q, want %q", got, IsolationBackendAuto)
	}
	raw := []byte(`{
		"isolation": {
			"enabled": true,
			"backend": "docker",
			"block_network": true,
			"docker": {
				"image": "alpine:3.20",
				"mcp_image": "mcp-python:3.13",
				"host": "ssh://pi@buildbox",
				"remote_root": "/srv/picoclaw",
				"network": "",
				"user": "1000:1000",
				"pull": "never",
				"extra_args": ["--cap-drop=ALL"]
			}
		}
	}`)
	if err := json.Unmarshal(raw, cfg); err != nil {
		t.Fatalf("json.Unmarshal isolation config: %v", err)
	}
	if !cfg.Isolation.Enabled || !cfg.Isolation.BlockNetwork {
		t.Fatalf("Isolation flags not decoded: %+v", cfg.Isolation)
	}
	if got := cfg.Isolation.EffectiveBackend(); got != IsolationBackendDocker {
		t.Fatalf("EffectiveBackend() = %q, want %q", got, IsolationBackendDocker)
	}
	if got := cfg.Isolation.Docker.EffectiveHost(); got != "ssh://pi@buildbox" {
		t.Fatalf("EffectiveHost() = %q", got)
	}
	if got := cfg.Isolation.Docker.EffectiveRemoteRoot(); got != "/srv/picoclaw" {
		t.Fatalf("EffectiveRemoteRoot() = %q", got)
	}
	if got := cfg.Isolation.EffectiveDockerNetwork(); got != "none" {
		t.Fatalf("EffectiveDockerNetwork() = %q, want none from block_network", got)
	}
	if cfg.Isolation.DockerNetworkEnabled() {
		t.Fatal("DockerNetworkEnabled() = true with block_network")
	}
	if got := cfg.Isolation.Docker.EffectiveNetwork(); got != "" {
		t.Fatalf("Docker.EffectiveNetwork() = %q, want empty (Docker's default network)", got)
	}
	if got := cfg.Isolation.Docker.EffectiveMCPImage(); got != "mcp-python:3.13" {
		t.Fatalf("EffectiveMCPImage() = %q, want mcp-python:3.13", got)
	}
	if got := cfg.Isolation.Docker.EffectivePull(); got != "never" {
		t.Fatalf("EffectivePull() = %q, want never", got)
	}
	if len(cfg.Isolation.Docker.ExtraArgs) != 1 || cfg.Isolation.Docker.ExtraArgs[0] != "--cap-drop=ALL" {
		t.Fatalf("ExtraArgs = %v", cfg.Isolation.Docker.ExtraArgs)
	}
}

func TestIsolationBackendAliases(t *testing.T) {
	tests := map[string]string{
		"":                 IsolationBackendAuto,
		"auto":             IsolationBackendAuto,
		"native":           IsolationBackendAuto,
		"bwrap":            IsolationBackendBubblewrap,
		"bubblewrap":       IsolationBackendBubblewrap,
		"sandbox-exec":     IsolationBackendSeatbelt,
		"seatbelt":         IsolationBackendSeatbelt,
		"restricted-token": IsolationBackendWindows,
		"windows":          IsolationBackendWindows,
		"Docker":           IsolationBackendDocker,
		"Podman":           "podman",
	}
	for input, want := range tests {
		cfg := IsolationConfig{Backend: input}
		if got := cfg.EffectiveBackend(); got != want {
			t.Errorf("EffectiveBackend(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestIsolationMCPImageOverride(t *testing.T) {
	docker := DockerIsolationConfig{Image: "base:latest"}
	if got := docker.EffectiveMCPImage(); got != "base:latest" {
		t.Fatalf("EffectiveMCPImage() = %q, want base:latest", got)
	}
	docker.MCPImage = " mcp:latest "
	if got := docker.EffectiveMCPImage(); got != "mcp:latest" {
		t.Fatalf("EffectiveMCPImage() = %q, want mcp:latest", got)
	}

	cfg := DefaultConfig()
	raw := []byte(`{
		"version": 3,
		"tools": {
			"mcp": {
				"enabled": true,
				"servers": {
					"filesystem": {
						"enabled": true,
						"command": "npx",
						"args": ["-y", "@modelcontextprotocol/server-filesystem"],
						"isolation_image": "mcp-node:22"
					}
				}
			}
		}
	}`)
	if err := json.Unmarshal(raw, cfg); err != nil {
		t.Fatalf("json.Unmarshal MCP isolation image: %v", err)
	}
	if got := cfg.Tools.MCP.Servers["filesystem"].IsolationImage; got != "mcp-node:22" {
		t.Fatalf("IsolationImage = %q, want mcp-node:22", got)
	}
}
