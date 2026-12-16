package model

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

type modelEntry struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// fetchOpenAIModels GETs <baseURL>/models with Bearer auth and accepts both the
// {data:[…]} envelope and a bare array shape used by various OpenAI-compatible servers.
func fetchOpenAIModels(baseURL, apiKey string) ([]modelEntry, error) {
	if strings.TrimSpace(baseURL) == "" {
		return nil, fmt.Errorf("api base is required")
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, fmt.Errorf("api key is required")
	}

	fetchURL := strings.TrimRight(baseURL, "/") + "/models"
	client := &http.Client{Timeout: 15 * time.Second}
	headers := http.Header{"Authorization": {"Bearer " + apiKey}}

	raw, err := providers.ListUpstreamModels(context.Background(), fetchURL, client, headers)
	if err != nil {
		return nil, err
	}
	entries := make([]modelEntry, len(raw))
	for i, e := range raw {
		entries[i] = modelEntry{ID: e.ID, Name: e.Name, Description: e.Description}
	}
	return entries, nil
}
