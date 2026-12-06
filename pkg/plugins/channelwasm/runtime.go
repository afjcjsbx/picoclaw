package channelwasm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	extism "github.com/extism/go-sdk"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"

	"github.com/sipeed/picoclaw/pkg/plugins/packageinfo"
)

const (
	maxStepTimeout  = 2 * time.Second
	maxMemoryPages  = 1024 // 64 MiB per WebAssembly linear memory.
	moduleOpenLimit = 10 * time.Second
)

// Options can tighten the host's runtime limits. Zero uses the host limit.
type Options struct {
	StepTimeout time.Duration
	MemoryPages uint32
}

// Instance owns a compiled plugin. Each step starts with fresh guest memory.
// Keep durable account state in the host and perform HTTP outside Step.
type Instance struct {
	compiled *extism.CompiledPlugin
	digest   string
	timeout  time.Duration
	ctx      context.Context
	cancel   context.CancelFunc
	running  chan struct{}
}

// Open compiles the Wasm in a validated and explicitly enabled package.
func Open(ctx context.Context, pkg Package, opts Options) (*Instance, error) {
	if pkg.id == "" || pkg.root == "" {
		return nil, ErrNotEnabled
	}
	if err := validateDeclaration(pkg.declaration); err != nil {
		return nil, err
	}
	if opts.StepTimeout < 0 || opts.StepTimeout > maxStepTimeout || opts.MemoryPages > maxMemoryPages {
		return nil, errors.New("channel plugin limits exceed host policy")
	}
	if opts.StepTimeout == 0 {
		opts.StepTimeout = maxStepTimeout
	}
	if opts.MemoryPages == 0 {
		opts.MemoryPages = maxMemoryPages
	}
	data, err := packageinfo.ReadPackageFileLimit(pkg.root, pkg.declaration.Wasm, maxWasmBytes)
	if err != nil {
		return nil, errors.New("cannot read the package-owned channel Wasm file")
	}
	ctx, cancel := context.WithTimeout(ctx, moduleOpenLimit)
	defer cancel()
	if inspectErr := inspectModule(ctx, data, opts.MemoryPages); inspectErr != nil {
		return nil, inspectErr
	}
	compiled, err := extism.NewCompiledPlugin(ctx, extism.Manifest{
		Wasm:         []extism.Wasm{extism.WasmData{Data: data}},
		Memory:       &extism.ManifestMemory{MaxPages: opts.MemoryPages, MaxVarBytes: 64 << 10},
		AllowedHosts: nil,
		AllowedPaths: nil,
	}, extism.PluginConfig{
		EnableWasi:    true,
		RuntimeConfig: wazero.NewRuntimeConfig().WithCloseOnContextDone(true),
	}, nil)
	if err != nil {
		return nil, runtimeError(ctx, "cannot compile channel plugin")
	}
	probe, err := instantiate(ctx, compiled)
	if err != nil {
		_ = compiled.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	_ = probe.Close(context.WithoutCancel(ctx))
	lifetime, stop := context.WithCancel(context.Background())
	sum := sha256.Sum256(data)
	return &Instance{
		compiled: compiled, digest: hex.EncodeToString(sum[:]), timeout: opts.StepTimeout,
		ctx: lifetime, cancel: stop, running: make(chan struct{}, 1),
	}, nil
}

// Digest identifies the exact Wasm bytes loaded by Open.
func (i *Instance) Digest() string { return i.digest }

func inspectModule(ctx context.Context, data []byte, memoryPages uint32) error {
	runtime := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter().WithMemoryLimitPages(memoryPages))
	defer runtime.Close(context.WithoutCancel(ctx))
	module, err := runtime.CompileModule(ctx, data)
	if err != nil {
		return runtimeError(ctx, "cannot compile channel plugin")
	}
	step, ok := module.ExportedFunctions()[StepExport]
	if !ok {
		return errors.New("channel plugin does not export channel_step")
	}
	if results := step.ResultTypes(); len(step.ParamTypes()) != 0 || len(results) != 1 ||
		results[0] != api.ValueTypeI32 {
		return errors.New("channel_step must take no arguments and return i32")
	}
	return nil
}

// Step runs a single bounded ABI call and checks its response. The caller's
// context and Close both cancel execution. Guest diagnostic text is discarded.
func (i *Instance) Step(ctx context.Context, request Request) (Response, error) {
	if err := validateRequest(request); err != nil {
		return Response{}, err
	}
	payload, err := json.Marshal(request)
	if err != nil || len(payload) > maxMessageBytes {
		return Response{}, errors.New("cannot encode bounded channel plugin request")
	}
	ctx, cancel := context.WithTimeout(ctx, i.timeout)
	defer cancel()
	stop := context.AfterFunc(i.ctx, cancel)
	defer stop()
	select {
	case <-i.ctx.Done():
		return Response{}, errors.New("channel plugin is closed")
	case <-ctx.Done():
		return Response{}, ctx.Err()
	case i.running <- struct{}{}:
		defer func() { <-i.running }()
	}
	guest, err := instantiate(ctx, i.compiled)
	if err != nil {
		return Response{}, err
	}
	defer guest.Close(context.WithoutCancel(ctx))
	code, output, err := guest.CallWithContext(ctx, StepExport, payload)
	if err != nil || code != 0 {
		return Response{}, runtimeError(ctx, "channel plugin call failed")
	}
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	return parseResponse(request, output)
}

// Close cancels active calls and releases the compiled runtime.
func (i *Instance) Close(ctx context.Context) error {
	i.cancel()
	return i.compiled.Close(ctx)
}

func instantiate(ctx context.Context, compiled *extism.CompiledPlugin) (*extism.Plugin, error) {
	// The SDK overrides the module's writers when this debug environment
	// variable exists, including when set to an empty value.
	if _, debugOutput := os.LookupEnv("EXTISM_ENABLE_WASI_OUTPUT"); debugOutput {
		return nil, errors.New("channel plugins require EXTISM_ENABLE_WASI_OUTPUT to be unset")
	}
	module := wazero.NewModuleConfig().WithStdout(io.Discard).WithStderr(io.Discard)
	guest, err := compiled.Instance(ctx, extism.PluginInstanceConfig{ModuleConfig: module})
	if err != nil {
		return nil, runtimeError(ctx, "cannot instantiate channel plugin")
	}
	return guest, nil
}

func runtimeError(ctx context.Context, message string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New(message)
}
