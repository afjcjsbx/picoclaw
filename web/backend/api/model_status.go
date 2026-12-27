package api

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/providers/common"
)

const (
	anthropicAPIVersion           = "2023-06-01"
	modelProbeTimeout             = 800 * time.Millisecond
	modelConnectivityProbeTimeout = 10 * time.Second
	modelProbeCacheTTL            = 30 * time.Second
)

const (
	modelStatusAvailable    = "available"
	modelStatusUnconfigured = "unconfigured"
	modelStatusUnreachable  = "unreachable"
)

type modelConfigurationSummary struct {
	Available bool
	Status    string
}

var (
	probeTCPServiceFunc            = probeTCPService
	probeOllamaModelFunc           = probeOllamaModel
	probeOpenAICompatibleModelFunc = probeOpenAICompatibleModel
	probeCommandAvailableFunc      = probeCommandAvailable
	modelProbeNowFunc              = time.Now
	modelProbeState                = newModelProbeCacheState()
)

type modelProbeCacheEntry struct {
	ok      bool
	expires time.Time
}

type modelProbeCacheState struct {
	mu      sync.Mutex
	entries map[string]modelProbeCacheEntry
}

func newModelProbeCacheState() *modelProbeCacheState {
	return &modelProbeCacheState{entries: map[string]modelProbeCacheEntry{}}
}

func hasModelConfiguration(m *config.ModelConfig) bool {
	protocol := modelProtocol(m)
	authMethod := strings.ToLower(strings.TrimSpace(m.AuthMethod))
	apiKey := strings.TrimSpace(m.APIKey())

	usesStoredAuth := authMethod == "oauth" || authMethod == "token"
	if usesStoredAuth {
		if configured, checked := hasStoredOAuthCredential(m); checked {
			return configured
		}
	}

	if authMethod == "" && providerUsesImplicitOAuth(protocol) {
		if configured, checked := hasStoredOAuthCredential(m); checked {
			return configured
		}
	}

	if providerUsesAmbientCredentials(protocol) {
		return true
	}

	if requiresRuntimeProbe(m) {
		return true
	}

	if apiKey != "" {
		return true
	}
	if usesStoredAuth {
		return false
	}
	apiBase := strings.TrimSpace(m.APIBase)
	if apiBase == "" {
		return false
	}
	switch providers.NormalizeProvider(protocol) {
	case "anthropic", "anthropic-messages", "alibaba-coding-anthropic":
		return false
	}
	defaultBase := providers.DefaultAPIBaseForProtocol(protocol)
	return defaultBase == "" ||
		normalizeAPIBaseForCompare(apiBase) != normalizeAPIBaseForCompare(defaultBase)
}

func hasStoredOAuthCredential(m *config.ModelConfig) (bool, bool) {
	provider, ok := oauthProviderForModel(m)
	if !ok {
		return false, false
	}
	cred, err := oauthGetCredential(provider)
	if err != nil || cred == nil {
		return false, true
	}
	return strings.TrimSpace(cred.AccessToken) != "" || strings.TrimSpace(cred.RefreshToken) != "", true
}

func providerUsesImplicitOAuth(protocol string) bool {
	switch protocol {
	case "antigravity":
		return true
	default:
		return false
	}
}

func providerUsesAmbientCredentials(protocol string) bool {
	switch protocol {
	case "bedrock":
		// Bedrock relies on the AWS SDK credential chain instead of an explicit
		// API key stored in ModelConfig. We cannot reliably preflight every AWS
		// credential source here, so avoid misclassifying valid environments as
		// "unconfigured" and defer concrete credential failures to runtime.
		return true
	default:
		return false
	}
}

func modelConfigurationStatus(m *config.ModelConfig) modelConfigurationSummary {
	if !hasModelConfiguration(m) {
		return modelConfigurationSummary{Available: false, Status: modelStatusUnconfigured}
	}
	if requiresRuntimeProbe(m) {
		if probeLocalModelAvailability(m) {
			return modelConfigurationSummary{Available: true, Status: modelStatusAvailable}
		}
		return modelConfigurationSummary{Available: false, Status: modelStatusUnreachable}
	}
	return modelConfigurationSummary{Available: true, Status: modelStatusAvailable}
}

func requiresRuntimeProbe(m *config.ModelConfig) bool {
	authMethod := strings.ToLower(strings.TrimSpace(m.AuthMethod))
	if authMethod == "local" {
		return true
	}

	protocol := modelProtocol(m)

	switch protocol {
	case "claude-cli", "codex-cli", "github-copilot":
		return true
	}

	if providers.IsHTTPAPIProtocol(protocol) && providers.IsEmptyAPIKeyAllowedForProtocol(protocol) {
		apiBase := strings.TrimSpace(m.APIBase)
		return apiBase == "" || hasLocalAPIBase(apiBase)
	}

	if hasLocalAPIBase(m.APIBase) {
		return true
	}

	return false
}

func probeLocalModelAvailability(m *config.ModelConfig) bool {
	cacheKey := modelProbeCacheKey(m)
	now := modelProbeNowFunc()

	modelProbeState.mu.Lock()
	if e, ok := modelProbeState.entries[cacheKey]; ok && now.Before(e.expires) {
		modelProbeState.mu.Unlock()
		return e.ok
	}
	modelProbeState.mu.Unlock()

	result := runLocalModelProbe(m)

	modelProbeState.mu.Lock()
	modelProbeState.entries[cacheKey] = modelProbeCacheEntry{ok: result, expires: now.Add(modelProbeCacheTTL)}
	modelProbeState.mu.Unlock()

	return result
}

func runLocalModelProbe(m *config.ModelConfig) bool {
	apiBase := modelProbeAPIBase(m)
	protocol, modelID := splitModel(m)
	switch protocol {
	case "ollama":
		return probeOllamaModelFunc(apiBase, modelID)
	case "vllm", "lmstudio", "gpt4free":
		return probeOpenAICompatibleModelFunc(apiBase, modelID, m.APIKey())
	case "github-copilot":
		return probeTCPServiceFunc(apiBase)
	case "anthropic", "anthropic-messages", "alibaba-coding-anthropic":
		// Anthropic APIs do not expose the OpenAI-style GET /models contract for
		// Bearer-authenticated probes. For a local endpoint (for example a proxy)
		// a TCP check is enough to decide whether the gateway can start.
		return probeTCPServiceFunc(apiBase)
	case "claude-cli":
		return probeCommandAvailableFunc("claude")
	case "codex-cli":
		return probeCommandAvailableFunc("codex")
	default:
		if hasLocalAPIBase(apiBase) {
			return probeOpenAICompatibleModelFunc(apiBase, modelID, m.APIKey())
		}
		return false
	}
}

func probeCommandAvailable(command string) bool {
	_, err := exec.LookPath(command)
	return err == nil
}

func modelProbeCacheKey(m *config.ModelConfig) string {
	protocol, modelID := splitModel(m)

	apiBaseRaw := modelProbeAPIBase(m)
	apiBase := strings.ToLower(strings.TrimRight(strings.TrimSpace(apiBaseRaw), "/"))
	apiKeyFingerprint := modelProbeAPIKeyFingerprint(m.APIKey())

	var b strings.Builder
	b.Grow(len(protocol) + len(modelID) + len(apiBase) + len(apiKeyFingerprint) + 8)
	b.WriteString(protocol)
	b.WriteByte('|')
	b.WriteString(modelID)
	b.WriteByte('|')
	b.WriteString(apiBase)
	b.WriteByte('|')
	b.WriteString(apiKeyFingerprint)

	return b.String()
}

func modelProbeAPIKeyFingerprint(raw string) string {
	apiKey := strings.TrimSpace(raw)
	if apiKey == "" {
		return "none"
	}

	h := fnv.New64a()
	_, _ = h.Write([]byte(apiKey))
	return strconv.FormatUint(h.Sum64(), 36)
}

func modelProbeAPIBase(m *config.ModelConfig) string {
	if apiBase := strings.TrimSpace(m.APIBase); apiBase != "" {
		return normalizeModelProbeAPIBase(apiBase)
	}

	protocol := modelProtocol(m)

	// Resolve the default API base for any known protocol so that probes
	// work even when the config stores only a provider without an explicit api_base.
	if defaultBase := providers.DefaultAPIBaseForProtocol(protocol); defaultBase != "" {
		return normalizeModelProbeAPIBase(defaultBase)
	}

	switch protocol {
	case "github-copilot":
		return "localhost:4321"
	default:
		return ""
	}
}

func normalizeModelProbeAPIBase(raw string) string {
	u, err := parseAPIBase(raw)
	if err != nil {
		return strings.TrimSpace(raw)
	}

	switch strings.ToLower(u.Hostname()) {
	case "0.0.0.0":
		u.Host = net.JoinHostPort("127.0.0.1", u.Port())
	case "::":
		u.Host = net.JoinHostPort("::1", u.Port())
	default:
		return strings.TrimSpace(raw)
	}

	if u.Port() == "" {
		u.Host = u.Hostname()
	}

	return u.String()
}

func oauthProviderForModel(m *config.ModelConfig) (string, bool) {
	switch modelProtocol(m) {
	case "openai":
		return oauthProviderOpenAI, true
	case "anthropic":
		return oauthProviderAnthropic, true
	case "antigravity":
		return oauthProviderGoogleAntigravity, true
	default:
		return "", false
	}
}

func modelProtocol(m *config.ModelConfig) string {
	protocol, _ := splitModel(m)
	return protocol
}

func splitModel(m *config.ModelConfig) (protocol, modelID string) {
	protocol, modelID = providers.ExtractProtocol(m)
	return strings.ToLower(strings.TrimSpace(protocol)), strings.ToLower(strings.TrimSpace(modelID))
}

func hasLocalAPIBase(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}

	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		u, err = url.Parse("//" + raw)
		if err != nil {
			return false
		}
	}

	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1", "0.0.0.0":
		return true
	default:
		return false
	}
}

func probeTCPService(raw string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), modelProbeTimeout)
	defer cancel()
	return probeTCPServiceContext(ctx, raw)
}

func probeTCPServiceContext(ctx context.Context, raw string) bool {
	hostPort, err := hostPortFromAPIBase(raw)
	if err != nil {
		return false
	}

	dialer := &net.Dialer{}
	conn, err := dialer.DialContext(ctx, "tcp", hostPort)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func probeOllamaModel(apiBase, modelID string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), modelProbeTimeout)
	defer cancel()
	return probeOllamaModelContext(ctx, apiBase, modelID)
}

func probeOllamaModelContext(ctx context.Context, apiBase, modelID string) bool {
	root, err := apiRootFromAPIBase(apiBase)
	if err != nil {
		return false
	}

	var resp struct {
		Models []struct {
			Name  string `json:"name"`
			Model string `json:"model"`
		} `json:"models"`
	}
	if err := getJSONContext(ctx, root+"/api/tags", &resp, nil); err != nil {
		return false
	}

	for _, model := range resp.Models {
		if ollamaModelMatches(model.Name, modelID) || ollamaModelMatches(model.Model, modelID) {
			return true
		}
	}
	return false
}

func probeOpenAICompatibleModel(apiBase, modelID, apiKey string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), modelProbeTimeout)
	defer cancel()
	return probeOpenAICompatibleModelContext(ctx, apiBase, modelID, apiKey)
}

func probeOpenAICompatibleModelContext(ctx context.Context, apiBase, modelID, apiKey string) bool {
	if strings.TrimSpace(apiBase) == "" {
		return false
	}
	fetchURL := strings.TrimRight(strings.TrimSpace(apiBase), "/") + "/models"
	h := http.Header{}
	if k := strings.TrimSpace(apiKey); k != "" {
		h.Set("Authorization", "Bearer "+k)
	}
	entries, err := providers.ListUpstreamModels(ctx, fetchURL, nil, h)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if strings.EqualFold(strings.TrimSpace(e.ID), modelID) {
			return true
		}
	}
	return false
}

// probeAnthropicModel verifies an Anthropic-compatible endpoint with the
// headers the native API expects. The OpenAI-style Bearer probe is rejected by
// Anthropic.
func probeAnthropicModelContext(ctx context.Context, apiBase, modelID, apiKey string) bool {
	apiKey = strings.TrimSpace(apiKey)
	if strings.TrimSpace(apiBase) == "" || apiKey == "" {
		return false
	}

	base := common.NormalizeBaseURL(apiBase, "https://api.anthropic.com/v1", true)
	var respEnvelope struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	headers := map[string]string{
		"X-Api-Key":         apiKey,
		"Anthropic-Version": anthropicAPIVersion,
	}
	if err := getJSONContext(ctx, base+"/models?limit=1000", &respEnvelope, headers); err != nil {
		return false
	}

	for _, model := range respEnvelope.Data {
		if strings.EqualFold(strings.TrimSpace(model.ID), modelID) {
			return true
		}
	}
	return false
}

func probeGeminiModel(apiBase, modelID, apiKey string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), modelProbeTimeout)
	defer cancel()
	return probeGeminiModelContext(ctx, apiBase, modelID, apiKey)
}

func probeGeminiModelContext(ctx context.Context, apiBase, modelID, apiKey string) bool {
	if strings.TrimSpace(apiBase) == "" {
		return false
	}
	if strings.TrimSpace(apiKey) == "" {
		return false
	}

	// Gemini uses x-goog-api-key header or query parameter, not Bearer token.
	// The models endpoint is /v1beta/models?key=API_KEY (or using x-goog-api-key header)
	baseURL := strings.TrimRight(strings.TrimSpace(apiBase), "/")

	// Try with x-goog-api-key header first (more secure, doesn't log key in URLs)
	var respEnvelope struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	fetchURL := baseURL + "/models"
	if err := getJSONContext(ctx, fetchURL, &respEnvelope, map[string]string{"X-Goog-Api-Key": apiKey}); err == nil {
		for _, model := range respEnvelope.Models {
			if strings.EqualFold(strings.TrimSpace(model.Name), modelID) ||
				strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(model.Name, "models/")), modelID) {
				return true
			}
		}
		return false
	}

	// Fallback: try with key as query parameter
	fetchURL = baseURL + "/models?key=" + url.QueryEscape(apiKey)
	if err := getJSONContext(ctx, fetchURL, &respEnvelope, nil); err == nil {
		for _, model := range respEnvelope.Models {
			if strings.EqualFold(strings.TrimSpace(model.Name), modelID) ||
				strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(model.Name, "models/")), modelID) {
				return true
			}
		}
		return false
	}

	return false
}

// getJSONContext performs a GET request to rawURL, sets headers from the
// headers map, and JSON-decodes a 200 response into out.
func getJSONContext(ctx context.Context, rawURL string, out any, headers map[string]string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %d", resp.StatusCode)
	}

	return json.NewDecoder(resp.Body).Decode(out)
}

func apiRootFromAPIBase(raw string) (string, error) {
	u, err := parseAPIBase(raw)
	if err != nil {
		return "", err
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host}).String(), nil
}

func hostPortFromAPIBase(raw string) (string, error) {
	u, err := parseAPIBase(raw)
	if err != nil {
		return "", err
	}

	if port := u.Port(); port != "" {
		return u.Host, nil
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return net.JoinHostPort(u.Hostname(), "443"), nil
	default:
		return net.JoinHostPort(u.Hostname(), "80"), nil
	}
}

func parseAPIBase(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("empty api base")
	}

	u, err := url.Parse(raw)
	if err == nil && u.Hostname() != "" {
		return u, nil
	}

	u, err = url.Parse("//" + raw)
	if err != nil || u.Hostname() == "" {
		return nil, fmt.Errorf("invalid api base %q", raw)
	}
	if u.Scheme == "" {
		u.Scheme = "http"
	}
	return u, nil
}

func ollamaModelMatches(candidate, want string) bool {
	candidate = strings.TrimSpace(candidate)
	want = strings.TrimSpace(want)
	if candidate == "" || want == "" {
		return false
	}

	candidateBase, candidateTag := splitOllamaModel(candidate)
	wantBase, wantTag := splitOllamaModel(want)
	if candidateBase == "" || wantBase == "" {
		return false
	}

	if candidateTag == "" {
		candidateTag = "latest"
	}
	if wantTag == "" {
		wantTag = "latest"
	}

	return strings.EqualFold(candidateBase, wantBase) && strings.EqualFold(candidateTag, wantTag)
}

func splitOllamaModel(raw string) (base, tag string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}

	base, tag, _ = strings.Cut(raw, ":")
	return strings.TrimSpace(base), strings.TrimSpace(tag)
}
