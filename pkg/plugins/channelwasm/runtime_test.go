package channelwasm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/plugins/packageinfo"
)

func fixturePackage(t *testing.T, workspace, id, file string, declaration Declaration) {
	t.Helper()
	root := filepath.Join(workspace, "plugins", id)
	require.NoError(t, os.MkdirAll(root, 0o755))
	component, err := json.Marshal(declaration)
	require.NoError(t, err)
	manifest, err := json.Marshal(packageinfo.PluginManifest{
		Schema:     packageinfo.ManifestSchema,
		Name:       id,
		Extensions: map[string]json.RawMessage{ManifestExtension: component},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "plugin.json"), manifest, 0o600))
	wasm, err := os.ReadFile(filepath.Join("testdata", file))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "channel.wasm"), wasm, 0o600))
}

func fixtureConfig() config.PluginsConfig {
	return config.PluginsConfig{
		Enabled:     true,
		Directories: []string{"plugins"},
		Entries: map[string]config.PluginEntryConfig{
			"fixture": {Enabled: true},
		},
	}
}

func testPackage(t *testing.T, file string) Package {
	t.Helper()
	workspace := t.TempDir()
	fixturePackage(t, workspace, "fixture", file, Declaration{ABI: 1, Type: "weixin", Wasm: "channel.wasm"})
	pkg, err := FindEnabled(fixtureConfig(), workspace, "weixin")
	require.NoError(t, err)
	return pkg
}

func sampleLoginRequest() Request {
	return Request{
		Version: ABI, ID: "sample-1", Op: OpLoginPoll, Phase: Respond,
		Data: json.RawMessage(`{"http_status":200,"body_text":"{\"status\":\"scaned\"}"}`),
	}
}

func TestChannelWasmRunsSharedFixture(t *testing.T) {
	pkg := testPackage(t, "login.wasm")
	plugin, err := Open(t.Context(), pkg, Options{})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, plugin.Close(context.Background())) })
	data, err := os.ReadFile(filepath.Join(pkg.root, pkg.declaration.Wasm))
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("%x", sha256.Sum256(data)), plugin.Digest())
	request := sampleLoginRequest()
	response, err := plugin.Step(t.Context(), request)
	require.NoError(t, err)
	require.Equal(t, 1, response.Version)
	require.Equal(t, request.ID, response.ID)
	require.Equal(t, "login", response.Kind)
	require.JSONEq(t, `{"state":"scanned"}`, string(response.Data))

	request.ID = "unique-other-id"
	_, err = plugin.Step(t.Context(), request)
	require.ErrorContains(t, err, "response envelope")
}

func TestChannelWasmUsesTimeAndMemoryLimits(t *testing.T) {
	_, err := Open(t.Context(), testPackage(t, "missing_export.wasm"), Options{})
	require.ErrorContains(t, err, "does not export")
	_, err = Open(t.Context(), testPackage(t, "excess_memory.wasm"), Options{})
	require.ErrorContains(t, err, "cannot compile")
	loop, err := Open(t.Context(), testPackage(t, "loop.wasm"), Options{StepTimeout: 50 * time.Millisecond})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, loop.Close(context.Background())) })
	_, err = loop.Step(t.Context(), sampleLoginRequest())
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestChannelWasmCloseCancelsRunningStep(t *testing.T) {
	loop, err := Open(t.Context(), testPackage(t, "loop.wasm"), Options{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = loop.Close(context.Background()) })
	done := make(chan error, 1)
	go func() {
		_, stepErr := loop.Step(t.Context(), sampleLoginRequest())
		done <- stepErr
	}()
	require.Eventually(t, func() bool { return len(loop.running) == 1 }, time.Second, time.Millisecond)
	require.NoError(t, loop.Close(t.Context()))
	select {
	case stepErr := <-done:
		require.Error(t, stepErr)
	case <-time.After(time.Second):
		t.Fatal("closing the host did not cancel the pending step")
	}
	_, err = loop.Step(t.Context(), sampleLoginRequest())
	require.Error(t, err)
}

func TestChannelWasmRequiresExplicitActivationAndSafePath(t *testing.T) {
	workspace := t.TempDir()
	good := Declaration{ABI: 1, Type: "weixin", Wasm: "channel.wasm"}
	fixturePackage(t, workspace, "fixture", "login.wasm", good)
	cfg := fixtureConfig()
	cfg.Entries = nil
	_, err := FindEnabled(cfg, workspace, "weixin")
	require.ErrorIs(t, err, ErrNotEnabled)
	cfg = fixtureConfig()
	cfg.Entries["fixture"] = config.PluginEntryConfig{}
	_, err = FindEnabled(cfg, workspace, "weixin")
	require.ErrorIs(t, err, ErrNotEnabled)
	cfg = fixtureConfig()
	cfg.Enabled = false
	_, err = FindEnabled(cfg, workspace, "weixin")
	require.ErrorIs(t, err, ErrNotEnabled)
	bad := good
	bad.ABI = 2
	fixturePackage(t, workspace, "fixture", "login.wasm", bad)
	_, err = FindEnabled(fixtureConfig(), workspace, "weixin")
	require.ErrorContains(t, err, "unsupported channel plugin ABI")
	for _, unsafe := range []string{"../channel.wasm", "/channel.wasm", `C:\tmp\channel.wasm`, "channel.wasm:alt.wasm"} {
		require.Error(t, validateDeclaration(Declaration{ABI: 1, Type: "weixin", Wasm: unsafe}))
	}
	fixturePackage(t, workspace, "fixture", "login.wasm", good)
	fixturePackage(t, workspace, "second", "login.wasm", good)
	cfg = fixtureConfig()
	cfg.Entries["second"] = config.PluginEntryConfig{Enabled: true}
	_, err = FindEnabled(cfg, workspace, "weixin")
	require.ErrorContains(t, err, "multiple enabled plugins")
}

func TestChannelWasmGuestCannotMakeDirectNetworkRequest(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	_, port, ok := strings.Cut(strings.TrimPrefix(server.URL, "http://"), ":")
	require.True(t, ok)
	require.LessOrEqual(t, len(port), 5)
	port = strings.Repeat("0", 5-len(port)) + port
	pkg := testPackage(t, "network_disabled.wasm")
	modulePath := filepath.Join(pkg.root, pkg.declaration.Wasm)
	input, err := os.ReadFile(modulePath)
	require.NoError(t, err)
	require.Equal(t, 1, bytes.Count(input, []byte("00000")))
	require.NoError(t, os.WriteFile(modulePath, bytes.ReplaceAll(input, []byte("00000"), []byte(port)), 0o600))
	guest, err := Open(t.Context(), pkg, Options{})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, guest.Close(context.Background())) })
	_, err = guest.Step(t.Context(), sampleLoginRequest())
	require.ErrorContains(t, err, "channel plugin call failed")
	require.Zero(t, calls.Load())
}

func TestChannelWasmRejectsInvalidProtocolShape(t *testing.T) {
	for _, payload := range []string{
		`{"v":2,"id":"sample-1","kind":"login","data":{"state":"scanned"}}`,
		`{"v":1,"id":"sample-1","id":"sample-1","kind":"login","data":{"state":"scanned"}}`,
		`{"v":1,"id":"sample-1","kind":"login","data":null}`,
		`{"v":1,"id":"sample-1","kind":"http","data":{"method":"GET","url":"https://example.com"}}`,
		`{"v":1,"id":"sample-1","kind":"login","data":{"state":"confirmed","account_id":123,"bot_token":"fixture"}}`,
	} {
		_, err := parseResponse(sampleLoginRequest(), []byte(payload))
		require.Error(t, err)
	}
	data := json.RawMessage(`{"http_status":0,"body_text":""}`)
	request := Request{Version: ABI, ID: "missing-receipt", Op: OpSendText, Phase: Respond, Data: data}
	require.NoError(t, validateRequest(request))
	request.Op = OpPoll
	require.Error(t, validateRequest(request))
}
