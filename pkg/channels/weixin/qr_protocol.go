package weixin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"
)

// QRProtocolPath is the private gateway endpoint for WeChat login.
const QRProtocolPath = "/internal/weixin/qr"

type qrRequest struct {
	Action string   `json:"action"`
	State  *qrState `json:"state,omitempty"`
}

type qrReply struct {
	Status    string   `json:"status"`
	QRContent string   `json:"qr_content,omitempty"`
	State     *qrState `json:"state,omitempty"`
	AccountID string   `json:"account_id,omitempty"`
	Error     string   `json:"error,omitempty"`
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
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	reply, err := executeQRRequest(ctx, configPath, request, normalizeAuthFlow(opts))
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(reply)
}

func executeQRRequest(ctx context.Context, configPath string, request qrRequest, opts AuthFlowOpts) (qrReply, error) {
	switch request.Action {
	case "start":
		if request.State != nil {
			return qrReply{}, errors.New("unexpected WeChat QR state for start")
		}
		return startQRReply(ctx, opts), nil
	case "poll":
		state := request.State
		if state == nil || state.Code == "" || (state.Status != qrWait && state.Status != qrScanned) ||
			(state.PollHost != "" && !validQRRedirectHost(state.PollHost)) {
			return qrReply{}, errors.New("invalid WeChat QR continuation")
		}
		return pollQRReply(ctx, configPath, state, opts), nil
	default:
		return qrReply{}, errors.New("unknown WeChat QR action")
	}
}

func startQRReply(ctx context.Context, opts AuthFlowOpts) qrReply {
	state, content, err := startQRCode(ctx, opts)
	if err != nil {
		return qrReply{Status: "error", Error: err.Error()}
	}
	return qrReply{Status: state.Status, QRContent: content, State: &state}
}

func pollQRReply(ctx context.Context, configPath string, state *qrState, opts AuthFlowOpts) qrReply {
	response, err := pollQRCode(ctx, opts, state)
	if err != nil || state.Status == qrWait || state.Status == qrScanned {
		return qrReply{Status: state.Status, State: state}
	}
	if state.Status == qrConfirmed {
		if saveErr := SaveQRBinding(configPath, response, opts.BaseURL, opts.Proxy); saveErr != nil {
			return qrReply{Status: "error", Error: saveErr.Error()}
		}
	}
	return qrReply{Status: state.Status, AccountID: response.IlinkBotID}
}
