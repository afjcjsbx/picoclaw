package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	wecomqr "github.com/afjcjsbx/picoclaw/pkg/channels/wecom"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

const (
	wecomFlowTTL           = 5 * time.Minute
	wecomFlowGCAge         = 30 * time.Minute
	wecomPollStartTimeout  = 15 * time.Second
	wecomPollStatusTimeout = 10 * time.Second
)

const (
	wecomStatusWait      = "wait"
	wecomStatusScanned   = "scaned"
	wecomStatusConfirmed = "confirmed"
	wecomStatusExpired   = "expired"
	wecomStatusError     = "error"
)

type wecomFlow struct {
	ID        string
	SCode     string
	QRDataURI string
	BotID     string
	Status    string
	Error     string
	CreatedAt time.Time
	UpdatedAt time.Time
	ExpiresAt time.Time
}

type wecomFlowResponse struct {
	FlowID    string `json:"flow_id"`
	Status    string `json:"status"`
	QRDataURI string `json:"qr_data_uri,omitempty"`
	BotID     string `json:"bot_id,omitempty"`
	Error     string `json:"error,omitempty"`
}

// registerWecomRoutes binds WeCom QR login endpoints to the ServeMux.
func (h *Handler) registerWecomRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/wecom/flows", h.handleStartWecomFlow)
	mux.HandleFunc("GET /api/wecom/flows/{id}", h.handlePollWecomFlow)
}

// handleStartWecomFlow starts a new WeCom QR login flow.
//
//	POST /api/wecom/flows
func (h *Handler) handleStartWecomFlow(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), wecomPollStartTimeout)
	defer cancel()

	session, err := fetchWecomQRCode(ctx)
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to get QR code: %v", err), http.StatusInternalServerError)
		return
	}

	dataURI, err := generateQRDataURI(session.AuthURL)
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to generate QR image: %v", err), http.StatusInternalServerError)
		return
	}

	now := time.Now()
	flow := &wecomFlow{
		ID:        newWecomFlowID(),
		SCode:     session.SCode,
		QRDataURI: dataURI,
		Status:    wecomStatusWait,
		CreatedAt: now,
		UpdatedAt: now,
		ExpiresAt: now.Add(wecomFlowTTL),
	}
	h.storeWecomFlow(flow)

	logger.InfoCF("wecom", "QR flow started", map[string]any{"flow_id": flow.ID})

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(wecomFlowResponse{
		FlowID:    flow.ID,
		Status:    flow.Status,
		QRDataURI: flow.QRDataURI,
	})
}

// handlePollWecomFlow polls the WeCom API for QR code status and updates the flow.
//
//	GET /api/wecom/flows/{id}
func (h *Handler) handlePollWecomFlow(w http.ResponseWriter, r *http.Request) {
	flowID := strings.TrimSpace(r.PathValue("id"))
	if flowID == "" {
		http.Error(w, "missing flow id", http.StatusBadRequest)
		return
	}

	flow, ok := h.getWecomFlow(flowID)
	if !ok {
		http.Error(w, "flow not found", http.StatusNotFound)
		return
	}

	if flow.Status == wecomStatusConfirmed ||
		flow.Status == wecomStatusExpired ||
		flow.Status == wecomStatusError {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(wecomFlowResponse{
			FlowID: flow.ID,
			Status: flow.Status,
			BotID:  flow.BotID,
			Error:  flow.Error,
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), wecomPollStatusTimeout)
	defer cancel()

	statusResp, err := queryWecomQRCodeStatus(ctx, flow.SCode)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(wecomFlowResponse{
			FlowID:    flow.ID,
			Status:    flow.Status,
			QRDataURI: flow.QRDataURI,
		})
		return
	}

	switch strings.ToLower(statusResp.Data.Status) {
	case wecomStatusWait:
		// no-op
	case wecomStatusScanned, "scanned":
		h.updateWecomFlowStatus(flowID, wecomStatusScanned)
	case "success":
		if statusResp.Data.BotInfo.BotID == "" || statusResp.Data.BotInfo.Secret == "" {
			h.setWecomFlowError(flowID, "login confirmed but missing bot credentials")
			break
		}
		if saveErr := h.saveWecomBinding(
			statusResp.Data.BotInfo.BotID,
			statusResp.Data.BotInfo.Secret,
		); saveErr != nil {
			h.setWecomFlowError(flowID, fmt.Sprintf("failed to save credentials: %v", saveErr))
			logger.ErrorCF("wecom", "failed to save credentials", map[string]any{"error": saveErr.Error()})
			break
		}
		h.setWecomFlowConfirmed(flowID, statusResp.Data.BotInfo.BotID)
		logger.InfoCF("wecom", "QR login confirmed, credentials saved", map[string]any{
			"flow_id": flowID,
			"bot_id":  statusResp.Data.BotInfo.BotID,
		})
	case wecomStatusExpired:
		h.updateWecomFlowStatus(flowID, wecomStatusExpired)
	}

	flow, _ = h.getWecomFlow(flowID)
	w.Header().Set("Content-Type", "application/json")
	resp := wecomFlowResponse{
		FlowID: flow.ID,
		Status: flow.Status,
		BotID:  flow.BotID,
		Error:  flow.Error,
	}
	if flow.Status == wecomStatusWait || flow.Status == wecomStatusScanned {
		resp.QRDataURI = flow.QRDataURI
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func (h *Handler) saveWecomBinding(botID, secret string) error {
	cfg, err := config.LoadConfig(h.configPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	bc := cfg.Channels.Get(config.ChannelWeCom)
	if bc == nil {
		bc = &config.Channel{Type: config.ChannelWeCom}
		cfg.Channels["wecom"] = bc
	}
	bc.Enabled = true

	var wecomCfg config.WeComSettings
	bc.Decode(&wecomCfg)
	wecomCfg.BotID = botID
	wecomCfg.Secret = *config.NewSecureString(secret)
	if strings.TrimSpace(wecomCfg.WebSocketURL) == "" {
		wecomCfg.WebSocketURL = wecomqr.DefaultWebSocketURL
	}
	if err := config.SaveConfig(h.configPath, cfg); err != nil {
		return err
	}

	status := h.gatewayStatusData()
	gatewayStatus, _ := status["gateway_status"].(string)
	if gatewayStatus != "running" {
		return nil
	}

	if _, err := h.RestartGateway(); err != nil {
		logger.ErrorCF("wecom", "failed to restart gateway after saving binding", map[string]any{
			"error": err.Error(),
		})
	}
	return nil
}

func fetchWecomQRCode(ctx context.Context) (wecomqr.QRSession, error) {
	return wecomqr.FetchQRCode(
		ctx,
		&http.Client{Timeout: wecomqr.QRHTTPTimeout},
		wecomqr.QRGenerateEndpoint,
		wecomqr.QRSourceID,
		wecomqr.PlatformCode(),
	)
}

func queryWecomQRCodeStatus(ctx context.Context, scode string) (wecomqr.QRQueryResponse, error) {
	return wecomqr.QueryQRCodeStatus(
		ctx,
		&http.Client{Timeout: wecomqr.QRHTTPTimeout},
		wecomqr.QRQueryEndpoint,
		scode,
	)
}

func newWecomFlowID() string {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("wc_%d", time.Now().UnixNano())
	}
	return "wc_" + hex.EncodeToString(buf)
}

func (h *Handler) storeWecomFlow(flow *wecomFlow) {
	h.wecomMu.Lock()
	defer h.wecomMu.Unlock()
	h.gcWecomFlowsLocked(time.Now())
	h.wecomFlows[flow.ID] = flow
}

func (h *Handler) getWecomFlow(flowID string) (*wecomFlow, bool) {
	h.wecomMu.Lock()
	defer h.wecomMu.Unlock()
	h.gcWecomFlowsLocked(time.Now())
	flow, ok := h.wecomFlows[flowID]
	if !ok {
		return nil, false
	}
	cp := *flow
	return &cp, true
}

func (h *Handler) updateWecomFlowStatus(flowID, status string) {
	h.wecomMu.Lock()
	defer h.wecomMu.Unlock()
	if flow, ok := h.wecomFlows[flowID]; ok {
		flow.Status = status
		flow.UpdatedAt = time.Now()
	}
}

func (h *Handler) setWecomFlowConfirmed(flowID, botID string) {
	h.wecomMu.Lock()
	defer h.wecomMu.Unlock()
	if flow, ok := h.wecomFlows[flowID]; ok {
		flow.Status = wecomStatusConfirmed
		flow.BotID = botID
		flow.UpdatedAt = time.Now()
	}
}

func (h *Handler) setWecomFlowError(flowID, errMsg string) {
	h.wecomMu.Lock()
	defer h.wecomMu.Unlock()
	if flow, ok := h.wecomFlows[flowID]; ok {
		flow.Status = wecomStatusError
		flow.Error = errMsg
		flow.UpdatedAt = time.Now()
	}
}

func (h *Handler) gcWecomFlowsLocked(now time.Time) {
	for id, flow := range h.wecomFlows {
		if flow.Status == wecomStatusWait || flow.Status == wecomStatusScanned {
			if !flow.ExpiresAt.IsZero() && now.After(flow.ExpiresAt) {
				flow.Status = wecomStatusExpired
				flow.UpdatedAt = now
			}
		}
		if flow.Status != wecomStatusWait &&
			flow.Status != wecomStatusScanned &&
			now.Sub(flow.UpdatedAt) > wecomFlowGCAge {
			delete(h.wecomFlows, id)
		}
	}
}
