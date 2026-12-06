package weixin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/sipeed/picoclaw/pkg/plugins/channelwasm"
)

// QRProtocolPath is the private gateway endpoint for WeChat login.
const QRProtocolPath = "/internal/weixin/qr"

type qrRequest struct {
	Action string   `json:"action"`
	State  *qrState `json:"state,omitempty"`
}

type qrReply struct {
	Status    string         `json:"status"`
	QRContent string         `json:"qr_content,omitempty"`
	State     *qrState       `json:"state,omitempty"`
	AccountID string         `json:"account_id,omitempty"`
	Error     string         `json:"error,omitempty"`
	Adapter   *qrAdapterInfo `json:"adapter,omitempty"`
}

type qrAdapterInfo struct {
	ID  string `json:"id"`
	ABI int    `json:"abi,omitempty"`
}

// ServeQRRequest handles one request for a trusted local backend. The private
// continuation is opaque to the caller, so a restart or a switch from
// IPC to stdio can resume a scan without storing a flow on disk. Credentials
// are written by the core and never included in protocol replies.
func ServeQRRequest(
	ctx context.Context,
	configPath string,
	input io.Reader,
	output io.Writer,
	opts AuthFlowOpts,
) error {
	const sizeLimit = 32 << 10
	payload, err := io.ReadAll(io.LimitReader(input, sizeLimit+1))
	if err != nil || len(payload) > sizeLimit {
		return errors.New("invalid WeChat QR request size")
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	var request qrRequest
	if decoder.Decode(&request) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return errors.New("invalid WeChat QR request")
	}
	ctx, cancel := context.WithTimeout(ctx, qrRequestTimeout)
	defer cancel()
	reply, err := executeQRRequest(ctx, configPath, request, opts)
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(reply)
}

func executeQRRequest(ctx context.Context, configPath string, request qrRequest, opts AuthFlowOpts) (qrReply, error) {
	switch request.Action {
	case "info":
		if request.State != nil {
			return qrReply{}, errors.New("unexpected WeChat QR state for info")
		}
		return qrInfoReply(configPath), nil
	case "start":
		if request.State != nil {
			return qrReply{}, errors.New("unexpected WeChat QR state for start")
		}
	case "poll":
		state := request.State
		if state == nil || state.Code == "" || (state.Status != qrWait && state.Status != qrScanned) ||
			(state.PollHost != "" && !validQRRedirectHost(state.PollHost)) {
			return qrReply{}, errors.New("invalid WeChat QR continuation")
		}
		if !time.Now().Before(state.ExpiresAt) {
			return qrReply{Status: qrExpired}, nil
		}
	default:
		return qrReply{}, errors.New("unknown WeChat QR action")
	}
	return runQRDriverStep(ctx, configPath, request, opts), nil
}

func runQRDriverStep(ctx context.Context, configPath string, request qrRequest, opts AuthFlowOpts) qrReply {
	driver, err := openQRDriver(ctx, configPath, opts)
	if err != nil {
		return qrReply{Status: "error", Error: err.Error()}
	}
	defer driver.close(ctx)
	if request.Action == "start" {
		state, content, startErr := driver.start(ctx)
		if startErr != nil {
			return qrReply{Status: "error", Error: startErr.Error()}
		}
		return qrReply{Status: state.Status, QRContent: content, State: &state}
	}
	return driver.pollReply(ctx, configPath, request.State)
}

func qrInfoReply(configPath string) qrReply {
	selected, err := configuredQRPlugin(configPath)
	if errors.Is(err, channelwasm.ErrNotEnabled) {
		return qrReply{Status: "ok", Adapter: &qrAdapterInfo{ID: "native"}}
	}
	if err != nil {
		return qrReply{Status: "error", Error: err.Error()}
	}
	return qrReply{Status: "ok", Adapter: &qrAdapterInfo{ID: selected.ID(), ABI: channelwasm.ABI}}
}

func (d *qrDriver) pollReply(ctx context.Context, configPath string, state *qrState) qrReply {
	response, err := d.poll(ctx, state)
	if err != nil && d.plugin != nil {
		return qrReply{Status: "error", Error: err.Error()}
	}
	if err != nil || state.Status == qrWait || state.Status == qrScanned {
		return qrReply{Status: state.Status, State: state}
	}
	if state.Status == qrConfirmed {
		if saveErr := SaveQRBinding(configPath, response, d.opts.BaseURL, d.opts.Proxy); saveErr != nil {
			return qrReply{Status: "error", Error: saveErr.Error()}
		}
	}
	return qrReply{Status: state.Status, AccountID: response.IlinkBotID}
}
