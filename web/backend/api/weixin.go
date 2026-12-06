//go:build !custom_channels || channel_weixin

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

	"github.com/sipeed/picoclaw/pkg/logger"
	"github.com/sipeed/picoclaw/pkg/plugins/packageinfo"
)

const (
	weixinFlowTTL   = 5 * time.Minute
	weixinFlowGCAge = 30 * time.Minute
)

const (
	weixinStatusWait      = "wait"
	weixinStatusScanned   = "scaned"
	weixinStatusConfirmed = "confirmed"
	weixinStatusExpired   = "expired"
	weixinStatusError     = "error"
)

type weixinFlow struct {
	ID        string
	CoreState json.RawMessage // private continuation passed only to the core
	QRDataURI string          // base64 PNG data URI for display
	AccountID string          // IlinkBotID returned on confirmed
	Status    string          // wait / scaned / confirmed / expired / error
	Error     string
	UpdatedAt time.Time
	ExpiresAt time.Time
}

type weixinFlowResponse struct {
	FlowID    string `json:"flow_id"`
	Status    string `json:"status"`
	QRDataURI string `json:"qr_data_uri,omitempty"`
	AccountID string `json:"account_id,omitempty"`
	Error     string `json:"error,omitempty"`
}

// registerWeixinRoutes binds WeChat QR login endpoints to the ServeMux.
func (h *Handler) registerWeixinRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/weixin/adapter", h.handleWeixinAdapter)
	mux.HandleFunc("POST /api/weixin/flows", h.handleStartWeixinFlow)
	mux.HandleFunc("GET /api/weixin/flows/{id}", h.handlePollWeixinFlow)
}

func (h *Handler) handleWeixinAdapter(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	reply, err := h.requestWeixinCore(ctx, weixinCoreRequest{Action: "info"})
	adapter := reply.Adapter
	if err != nil || reply.Status != "ok" || adapter == nil || !packageinfo.ValidName(adapter.ID) ||
		adapter.ABI < 0 || (adapter.ABI == 0 && adapter.ID != "native") {
		http.Error(w, "WeChat driver information is unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(adapter)
}

// handleStartWeixinFlow starts a new WeChat QR login flow.
//
//	POST /api/weixin/flows
func (h *Handler) handleStartWeixinFlow(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	reply, err := h.requestWeixinCore(ctx, weixinCoreRequest{Action: "start"})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if reply.Status == weixinStatusError {
		http.Error(w, "could not request a WeChat QR code", http.StatusBadGateway)
		return
	}
	if reply.Status != weixinStatusWait || len(reply.State) == 0 || reply.QRContent == "" {
		http.Error(w, "invalid WeChat QR start response", http.StatusInternalServerError)
		return
	}
	dataURI, err := generateQRDataURI(reply.QRContent)
	if err != nil {
		http.Error(w, "failed to generate QR image", http.StatusInternalServerError)
		return
	}

	now := time.Now()
	flow := &weixinFlow{
		ID:        newWeixinFlowID(),
		CoreState: reply.State,
		QRDataURI: dataURI,
		Status:    weixinStatusWait,
		UpdatedAt: now,
		ExpiresAt: now.Add(weixinFlowTTL),
	}
	h.storeWeixinFlow(flow)

	logger.InfoCF("weixin", "QR flow started", map[string]any{"flow_id": flow.ID})

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(weixinFlowResponse{
		FlowID:    flow.ID,
		Status:    flow.Status,
		QRDataURI: flow.QRDataURI,
	})
}

// handlePollWeixinFlow polls the WeChat API for QR code status and updates the flow.
//
//	GET /api/weixin/flows/{id}
func (h *Handler) handlePollWeixinFlow(w http.ResponseWriter, r *http.Request) {
	flowID := strings.TrimSpace(r.PathValue("id"))
	if flowID == "" {
		http.Error(w, "missing flow id", http.StatusBadRequest)
		return
	}

	flow, restart := h.pollWeixinFlow(r.Context(), flowID)
	if flow == nil {
		http.Error(w, "flow not found", http.StatusNotFound)
		return
	}
	if restart && h.gatewayStatusData()["gateway_status"] == "running" {
		if _, err := h.RestartGateway(); err != nil {
			logger.WarnC("weixin", "WeChat binding saved but the gateway could not restart")
		}
	}

	resp := weixinFlowResponse{FlowID: flow.ID, Status: flow.Status, AccountID: flow.AccountID, Error: flow.Error}
	if flow.Status == weixinStatusWait || flow.Status == weixinStatusScanned {
		resp.QRDataURI = flow.QRDataURI
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (h *Handler) pollWeixinFlow(ctx context.Context, flowID string) (*weixinFlow, bool) {
	// The core can persist a confirmed binding during a poll. Hold the same
	// lock as the dashboard's config writers until that save has returned.
	h.configMu.Lock()
	defer h.configMu.Unlock()

	flow, ok := h.getWeixinFlow(flowID)
	if !ok || (flow.Status != weixinStatusWait && flow.Status != weixinStatusScanned) {
		return flow, false
	}

	pollCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	reply, err := h.requestWeixinCore(pollCtx, weixinCoreRequest{Action: "poll", State: flow.CoreState})
	cancel()
	if err != nil {
		// Preserve the continuation for the next browser poll.
		return flow, false
	}
	h.updateWeixinFlow(flowID, reply)
	flow, _ = h.getWeixinFlow(flowID)
	return flow, flow != nil && flow.Status == weixinStatusConfirmed
}

func newWeixinFlowID() string {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("wx_%d", time.Now().UnixNano())
	}
	return "wx_" + hex.EncodeToString(buf)
}

func (h *Handler) storeWeixinFlow(flow *weixinFlow) {
	h.weixinMu.Lock()
	defer h.weixinMu.Unlock()
	h.gcWeixinFlowsLocked(time.Now())
	h.weixinFlows[flow.ID] = flow
}

func (h *Handler) getWeixinFlow(flowID string) (*weixinFlow, bool) {
	h.weixinMu.Lock()
	defer h.weixinMu.Unlock()
	h.gcWeixinFlowsLocked(time.Now())
	flow, ok := h.weixinFlows[flowID]
	if !ok {
		return nil, false
	}
	cp := *flow
	return &cp, true
}

func (h *Handler) updateWeixinFlow(flowID string, reply weixinCoreReply) {
	h.weixinMu.Lock()
	defer h.weixinMu.Unlock()
	flow := h.weixinFlows[flowID]
	if flow == nil {
		return
	}
	switch reply.Status {
	case weixinStatusWait, weixinStatusScanned:
		if len(reply.State) == 0 {
			return
		}
		flow.CoreState = reply.State
	case weixinStatusConfirmed, weixinStatusExpired, weixinStatusError:
		flow.CoreState = nil
		flow.QRDataURI = ""
		flow.AccountID = reply.AccountID
		if reply.Status == weixinStatusError {
			flow.Error = "could not complete WeChat login"
		}
	default:
		return
	}
	flow.Status = reply.Status
	flow.UpdatedAt = time.Now()
}

func (h *Handler) gcWeixinFlowsLocked(now time.Time) {
	for id, flow := range h.weixinFlows {
		if flow.Status == weixinStatusWait || flow.Status == weixinStatusScanned {
			if !flow.ExpiresAt.IsZero() && now.After(flow.ExpiresAt) {
				flow.Status = weixinStatusExpired
				flow.CoreState = nil
				flow.QRDataURI = ""
				flow.UpdatedAt = now
			}
		}
		if flow.Status != weixinStatusWait &&
			flow.Status != weixinStatusScanned &&
			now.Sub(flow.UpdatedAt) > weixinFlowGCAge {
			delete(h.weixinFlows, id)
		}
	}
}
