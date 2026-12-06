package weixin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/sipeed/picoclaw/pkg/channels/wasmstate"
	"github.com/sipeed/picoclaw/pkg/config"
)

const (
	weixinNativeMode = "native"
	weixinWasmMode   = "wasm"
)

type weixinCheckpoint struct {
	Mode        string            `json:"mode"`
	Cursor      string            `json:"cursor,omitempty"`
	Contexts    map[string]string `json:"contexts,omitempty"`
	PendingWasm bool              `json:"pending_wasm,omitempty"`
}

type weixinDeliveryState struct {
	home     string
	account  string
	settings *config.WeixinSettings
}

func newWeixinDeliveryState(settings *config.WeixinSettings) weixinDeliveryState {
	account := strings.TrimSpace(settings.AccountID)
	if account == "" {
		account = genWeixinAccountKey(settings)
	}
	return weixinDeliveryState{home: picoclawHomeDir(), account: account, settings: settings}
}

func (d weixinDeliveryState) save(checkpoint weixinCheckpoint) error {
	data, err := json.Marshal(checkpoint)
	if err != nil {
		return err
	}
	return wasmstate.WriteCheckpoint(d.home, config.ChannelWeixin, d.account, data)
}

func (d weixinDeliveryState) read(ctx context.Context) (weixinCheckpoint, error) {
	data, err := wasmstate.ReadCheckpoint(d.home, config.ChannelWeixin, d.account)
	if errors.Is(err, os.ErrNotExist) {
		return d.readLegacy(ctx)
	}
	if err != nil {
		return weixinCheckpoint{}, errors.New("read private Weixin checkpoint")
	}
	var checkpoint weixinCheckpoint
	if err := json.Unmarshal(data, &checkpoint); err != nil ||
		(checkpoint.Mode != weixinNativeMode && checkpoint.Mode != weixinWasmMode) {
		return weixinCheckpoint{}, errors.New("invalid private Weixin checkpoint")
	}
	return checkpoint, nil
}

func (d weixinDeliveryState) readLegacy(ctx context.Context) (weixinCheckpoint, error) {
	cursor, err := loadGetUpdatesBuf(buildWeixinSyncBufPath(d.settings))
	if err != nil {
		return weixinCheckpoint{}, errors.New("read legacy Weixin cursor")
	}
	contexts, err := loadContextTokens(buildWeixinContextTokensPath(d.settings))
	if err != nil {
		return weixinCheckpoint{}, errors.New("read legacy Weixin reply state")
	}
	native := weixinCheckpoint{Mode: weixinNativeMode, Cursor: cursor, Contexts: contexts}
	store, err := wasmstate.OpenExisting(ctx, d.home, config.ChannelWeixin, d.account)
	if errors.Is(err, os.ErrNotExist) {
		return native, nil
	}
	if err != nil {
		return weixinCheckpoint{}, errors.New("open previous Weixin Wasm delivery state")
	}
	defer store.Close()
	previous, err := store.Checkpoint(ctx)
	if err != nil {
		return weixinCheckpoint{}, errors.New("read previous Weixin Wasm delivery state")
	}
	if !previous.Initialized {
		return native, nil
	}
	// Previous releases left both files writable and did not record which
	// mode advanced last. Avoid guessing from timestamps or opaque cursors.
	if cursor != "" && cursor != previous.Cursor {
		return weixinCheckpoint{}, errors.New(
			"legacy native and Wasm Weixin cursors disagree and have no ownership marker",
		)
	}
	for chat, token := range contexts {
		if token != "" && token != previous.Contexts[chat] {
			return weixinCheckpoint{}, errors.New(
				"legacy native and Wasm Weixin reply state disagrees and has no ownership marker",
			)
		}
	}
	return weixinCheckpoint{Mode: weixinWasmMode}, nil
}

func (d weixinDeliveryState) openWasm(ctx context.Context) (*wasmstate.Store, error) {
	checkpoint, err := d.read(ctx)
	if err != nil {
		return nil, err
	}
	if checkpoint.Mode == weixinWasmMode {
		store, _, openErr := d.existingWasm(ctx)
		if openErr != nil {
			return nil, openErr
		}
		if saveErr := d.save(checkpoint); saveErr != nil {
			_ = store.Close()
			return nil, errors.New("record private Wasm Weixin checkpoint")
		}
		return store, nil
	}
	// Preserve native ownership even if this is a first migration from the
	// old files and the process exits between importing and switching modes.
	if saveErr := d.save(checkpoint); saveErr != nil {
		return nil, errors.New("record native Weixin checkpoint before Wasm handoff")
	}
	store, err := wasmstate.Open(ctx, d.home, config.ChannelWeixin, d.account)
	if err != nil {
		return nil, errors.New("open private Weixin Wasm delivery state")
	}
	if err := store.ResumeNative(ctx, checkpoint.Cursor, checkpoint.Contexts); err != nil {
		_ = store.Close()
		return nil, errors.New("import native Weixin delivery state")
	}
	if err := ctx.Err(); err != nil {
		_ = store.Close()
		return nil, err
	}
	if err := d.save(weixinCheckpoint{Mode: weixinWasmMode}); err != nil {
		_ = store.Close()
		return nil, errors.New("switch private Weixin checkpoint to Wasm")
	}
	return store, nil
}

func (d weixinDeliveryState) openNative(ctx context.Context) (weixinCheckpoint, *wasmstate.Store, error) {
	checkpoint, err := d.read(ctx)
	if err != nil {
		return weixinCheckpoint{}, nil, err
	}
	var pending *wasmstate.Store
	if checkpoint.Mode == weixinWasmMode || checkpoint.PendingWasm {
		store, previous, err := d.existingWasm(ctx)
		if err != nil {
			return weixinCheckpoint{}, nil, err
		}
		if checkpoint.Mode == weixinWasmMode {
			checkpoint = weixinCheckpoint{
				Mode:        weixinNativeMode,
				Cursor:      previous.Cursor,
				Contexts:    previous.Contexts,
				PendingWasm: previous.Pending,
			}
		}
		if checkpoint.PendingWasm {
			pending = store
		} else {
			_ = store.Close()
		}
	}
	if err := ctx.Err(); err != nil {
		if pending != nil {
			_ = pending.Close()
		}
		return weixinCheckpoint{}, nil, err
	}
	if err := d.save(checkpoint); err != nil {
		if pending != nil {
			_ = pending.Close()
		}
		return weixinCheckpoint{}, nil, errors.New("record private native Weixin checkpoint")
	}
	return checkpoint, pending, nil
}

func (d weixinDeliveryState) existingWasm(ctx context.Context) (*wasmstate.Store, wasmstate.Checkpoint, error) {
	store, err := wasmstate.OpenExisting(ctx, d.home, config.ChannelWeixin, d.account)
	if err != nil {
		return nil, wasmstate.Checkpoint{}, errors.New("active Weixin Wasm delivery database could not be opened")
	}
	checkpoint, err := store.Checkpoint(ctx)
	if err != nil || !checkpoint.Initialized {
		_ = store.Close()
		return nil, wasmstate.Checkpoint{}, errors.New("active Weixin Wasm delivery database has no usable checkpoint")
	}
	return store, checkpoint, nil
}
