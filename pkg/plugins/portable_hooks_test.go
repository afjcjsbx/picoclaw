//go:build !no_mcp

package plugins

import (
	"bytes"
	"image"
	"image/png"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDiscoverPortableHooks(t *testing.T) {
	root, _ := canonicalRoot(t.TempDir())
	dataDir := t.TempDir()
	manifest := PluginManifest{Schema: ManifestSchema110, Name: "demo"}
	writeTestFile(t, root, "hooks/check.sh", []byte("#!/bin/sh\n"))
	writeTestFile(t, root, "hooks.json", []byte(`{
		"$schema": "https://agent-plugins.org/schemas/1.1.0/hooks.schema.json",
		"hooks": {
			"SessionStart": [{"command": "./hooks/check.sh", "args": ["--data", "${PLUGIN_DATA}/state"]}],
			"PreToolUse": [{"command": "./hooks/check.sh", "extensions": {"com.example.x": {"mode": 1}}}],
			"PostToolUse": [
				{"command": "./hooks/check.sh"},
				{"command": "./hooks/missing.sh"},
				{"command": "../escape.sh"},
				{"command": "./hooks/check.sh", "extra": true}
			],
			"UnknownEvent": [{"command": "./hooks/check.sh"}]
		}
	}`))
	pc := PluginContext{ID: "demo", Root: root, DataDir: dataDir}
	hooks, diagnostics := discoverPortableHooks(manifest, pc)
	if len(hooks) != 3 {
		t.Fatalf("hooks = %+v, diagnostics = %+v", hooks, diagnostics)
	}
	if len(diagnostics) != 4 {
		t.Fatalf("diagnostics = %+v, want four skipped member/handler findings", diagnostics)
	}
	var session, pre, post *PortableHook
	for i := range hooks {
		switch hooks[i].Event {
		case HookEventSessionStart:
			session = &hooks[i]
		case HookEventPreToolUse:
			pre = &hooks[i]
		case HookEventPostToolUse:
			post = &hooks[i]
		}
	}
	if session == nil || pre == nil || post == nil {
		t.Fatalf("missing events: %+v", hooks)
	}
	if session.Command != filepath.Join(root, "hooks", "check.sh") {
		t.Fatalf("command = %q", session.Command)
	}
	if len(session.Args) != 2 || session.Args[1] != filepath.Join(dataDir, "state") {
		t.Fatalf("args = %v", session.Args)
	}
	if !slices.Contains(session.Env, "PLUGIN_ROOT="+root) ||
		!slices.Contains(session.Env, "PLUGIN_DATA="+dataDir) {
		t.Fatalf("env = %v", session.Env)
	}
	if session.Dir != root {
		t.Fatalf("dir = %q, want plugin root", session.Dir)
	}
	if pre.Extensions["com.example.x"] == nil {
		t.Fatalf("extensions = %v", pre.Extensions)
	}
	if post.Index != 0 {
		t.Fatalf("post index = %d", post.Index)
	}
	if got := session.DiscoveryName(); got != "demo:SessionStart#1" {
		t.Fatalf("DiscoveryName = %q", got)
	}
}

func TestDiscoverPortableHooksVersionMismatchAndOuterFailure(t *testing.T) {
	root, _ := canonicalRoot(t.TempDir())
	writeTestFile(t, root, "hooks/check.sh", []byte("#!/bin/sh\n"))
	writeTestFile(t, root, "hooks.json", []byte(`{
		"$schema": "https://agent-plugins.org/schemas/1.1.0/hooks.schema.json",
		"hooks": {}
	}`))
	pc := PluginContext{ID: "demo", Root: root, DataDir: t.TempDir()}
	v10 := PluginManifest{Schema: ManifestSchema100, Name: "demo"}
	if hooks, diagnostics := discoverPortableHooks(v10, pc); len(hooks) != 0 || len(diagnostics) != 0 {
		t.Fatalf("v1.0 package hooks = %+v diagnostics = %+v", hooks, diagnostics)
	}
	// Empty hooks object is valid.
	v11 := PluginManifest{Schema: ManifestSchema110, Name: "demo"}
	if hooks, diagnostics := discoverPortableHooks(v11, pc); len(hooks) != 0 || len(diagnostics) != 0 {
		t.Fatalf("empty hooks = %+v diagnostics = %+v", hooks, diagnostics)
	}
	writeTestFile(t, root, "hooks.json", []byte(`{
		"$schema": "https://agent-plugins.org/schemas/1.0.0/hooks.schema.json",
		"hooks": {}
	}`))
	if hooks, diagnostics := discoverPortableHooks(v11, pc); len(hooks) != 0 || len(diagnostics) != 1 {
		t.Fatalf("mismatched hooks schema = %+v diagnostics = %+v", hooks, diagnostics)
	}
	writeTestFile(t, root, "hooks.json", []byte(`{"$schema":"`+HooksSchema110+`","hooks":{},"extra":1}`))
	if hooks, diagnostics := discoverPortableHooks(v11, pc); len(hooks) != 0 || len(diagnostics) != 1 {
		t.Fatalf("outer failure hooks = %+v diagnostics = %+v", hooks, diagnostics)
	}
}

func TestMCPExtensionsAndVersionMatching(t *testing.T) {
	valid := `{"$schema":"` + MCPSchema110 + `","mcpServers":{
		"ok":{"type":"stdio","command":"echo","extensions":{"com.example.x":{"flag":true}}},
		"bad":{"type":"stdio","command":"echo","extensions":{"com.example.x":7}}
	}}`
	servers, diagnostics, err := ParseMCPForPlugin([]byte(valid), ManifestSchema110)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := servers["ok"]; !ok || len(servers) != 1 || len(diagnostics) != 1 {
		t.Fatalf("servers = %+v diagnostics = %+v", servers, diagnostics)
	}
	if servers["ok"].Extensions["com.example.x"] == nil {
		t.Fatalf("extensions = %+v", servers["ok"].Extensions)
	}
	old := strings.ReplaceAll(valid, MCPSchema110, MCPSchema100)
	if _, _, err = ParseMCPForPlugin([]byte(old), ManifestSchema110); err == nil ||
		!strings.Contains(err.Error(), "does not match") {
		t.Fatalf("version mismatch accepted: %v", err)
	}
	// The per-server extensions field is a 1.1.0 addition; a 1.0.0 package
	// that includes it has that server skipped.
	servers, diagnostics, err = ParseMCPForPlugin([]byte(old), ManifestSchema100)
	if err != nil || len(servers) != 0 || len(diagnostics) != 2 {
		t.Fatalf("v1.0 extensions accepted: servers=%+v diagnostics=%+v err=%v", servers, diagnostics, err)
	}
}

func TestDiscoverIcon(t *testing.T) {
	root, _ := canonicalRoot(t.TempDir())
	if icon := DiscoverIcon(root); icon != "" {
		t.Fatalf("icon without assets = %q", icon)
	}
	for _, invalid := range []string{
		"assets/icon.PNG",
		"assets/icons/icon.png",
		"assets/icon.png.backup",
	} {
		badRoot, _ := canonicalRoot(t.TempDir())
		writeTestFile(t, badRoot, invalid, []byte("png"))
		if icon := DiscoverIcon(badRoot); icon != "" {
			t.Fatalf("invalid icon candidate %q accepted: %q", invalid, icon)
		}
	}
	writeTestFile(t, root, "assets/icon.svg", []byte("<svg/>"))
	writeTestFile(t, root, "assets/icon.png", []byte("not a png"))
	if icon := DiscoverIcon(root); icon != filepath.Join(root, "assets", "icon.svg") {
		t.Fatalf("corrupt png should fall back to svg, got %q", icon)
	}
	writeTestFile(t, root, "assets/icon.png", testIconPNG(t))
	if icon := DiscoverIcon(root); icon != filepath.Join(root, "assets", "icon.png") {
		t.Fatalf("icon = %q", icon)
	}
	// A candidate that is well-formed XML but not an SVG root is ignored.
	badSVG, _ := canonicalRoot(t.TempDir())
	writeTestFile(t, badSVG, "assets/icon.svg", []byte("<html/>"))
	if icon := DiscoverIcon(badSVG); icon != "" {
		t.Fatalf("non-svg XML accepted: %q", icon)
	}
}

func testIconPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
