package api

import (
	"encoding/json"
	"net/http"

	"github.com/sipeed/picoclaw/pkg/memory"
	"github.com/sipeed/picoclaw/pkg/usage"
)

// usageBucketResponse is one time bucket of the usage report. It embeds the
// bucket's summary, so its totals and per-model rows are flattened into the
// same object as the bucket key.
type usageBucketResponse struct {
	Key string `json:"key"`
	usage.Summary
}

// usageReportResponse is the token usage of every session, split by day, week,
// and month, with a per-model ranking in descending token order.
type usageReportResponse struct {
	usage.Summary
	Days   []usageBucketResponse `json:"days"`
	Weeks  []usageBucketResponse `json:"weeks"`
	Months []usageBucketResponse `json:"months"`
}

func (h *Handler) registerUsageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/usage", h.handleGetUsage)
}

// handleGetUsage returns the token usage of every stored session, bucketed by
// day, week, and month, plus a per-model ranking.
//
//	GET /api/usage
func (h *Handler) handleGetUsage(w http.ResponseWriter, r *http.Request) {
	_, _, cfg, err := h.sessionRuntimeSettingsWithConfig()
	if err != nil {
		http.Error(w, "failed to resolve sessions directory", http.StatusInternalServerError)
		return
	}

	series, err := memory.ReadSessionUsageSeries(sessionDirs(cfg))
	if err != nil {
		http.Error(w, "failed to read usage", http.StatusInternalServerError)
		return
	}

	response := usageReportResponse{
		Summary: series.Totals,
		Days:    toUsageBucketResponses(series.Days),
		Weeks:   toUsageBucketResponses(series.Weeks),
		Months:  toUsageBucketResponses(series.Months),
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(response); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
		return
	}
}

func toUsageBucketResponses(buckets []memory.UsageBucket) []usageBucketResponse {
	out := make([]usageBucketResponse, 0, len(buckets))
	for _, bucket := range buckets {
		out = append(out, usageBucketResponse{Key: bucket.Key, Summary: bucket.Summary})
	}
	return out
}
