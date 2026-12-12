package api

import (
	"encoding/json"
	"net/http"
	"reflect"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

type channelCatalogItem struct {
	Name      string `json:"name"`
	ConfigKey string `json:"config_key"`
	Variant   string `json:"variant,omitempty"`
}

var channelCatalog = []channelCatalogItem{
	{Name: "weixin", ConfigKey: "weixin"},
	{Name: "telegram", ConfigKey: "telegram"},
	{Name: "discord", ConfigKey: "discord"},
	{Name: "slack", ConfigKey: "slack"},
	{Name: "feishu", ConfigKey: "feishu"},
	{Name: "dingtalk", ConfigKey: "dingtalk"},
	{Name: "line", ConfigKey: "line"},
	{Name: "qq", ConfigKey: "qq"},
	{Name: "onebot", ConfigKey: "onebot"},
	{Name: "wecom", ConfigKey: "wecom"},
	{Name: "whatsapp", ConfigKey: "whatsapp", Variant: "bridge"},
	{Name: "whatsapp_native", ConfigKey: "whatsapp", Variant: "native"},
	{Name: "pico", ConfigKey: "pico"},
	{Name: "maixcam", ConfigKey: "maixcam"},
	{Name: "matrix", ConfigKey: "matrix"},
	{Name: "irc", ConfigKey: "irc"},
	{Name: "mqtt", ConfigKey: "mqtt"},
	{Name: "a2a", ConfigKey: "a2a"},
}

type channelConfigResponse struct {
	Config            any      `json:"config"`
	ConfiguredSecrets []string `json:"configured_secrets"`
	ConfigKey         string   `json:"config_key"`
	Variant           string   `json:"variant,omitempty"`
}

// registerChannelRoutes binds read-only channel catalog endpoints to the ServeMux.
func (h *Handler) registerChannelRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/channels/catalog", h.handleListChannelCatalog)
	mux.HandleFunc("GET /api/channels/{name}/config", h.handleGetChannelConfig)
}

// handleListChannelCatalog returns the channels supported by backend.
//
//	GET /api/channels/catalog
func (h *Handler) handleListChannelCatalog(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"channels": channelCatalog,
	})
}

// handleGetChannelConfig returns safe channel config plus secret presence metadata.
//
//	GET /api/channels/{name}/config
func (h *Handler) handleGetChannelConfig(w http.ResponseWriter, r *http.Request) {
	channelName := r.PathValue("name")
	item, ok := findChannelCatalogItem(channelName)
	if !ok {
		http.Error(w, "Channel not found", http.StatusNotFound)
		return
	}

	cfg, err := config.LoadConfig(h.configPath)
	if err != nil {
		http.Error(w, "Failed to load config", http.StatusInternalServerError)
		return
	}

	resp := buildChannelConfigResponse(cfg, item)

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}

func findChannelCatalogItem(name string) (channelCatalogItem, bool) {
	for _, item := range channelCatalog {
		if item.Name == name {
			return item, true
		}
	}
	return channelCatalogItem{}, false
}

func buildChannelConfigResponse(cfg *config.Config, item channelCatalogItem) channelConfigResponse {
	resp := channelConfigResponse{
		ConfiguredSecrets: []string{},
		ConfigKey:         item.ConfigKey,
		Variant:           item.Variant,
	}

	bc := cfg.Channels.Get(item.ConfigKey)
	if bc == nil {
		bc = defaultChannelConfig(item.ConfigKey)
		if bc == nil {
			resp.Config = map[string]any{}
			return resp
		}
	}

	// Detect configured secrets from the typed settings, so the field list
	// follows the SecureString/SecureStrings declarations instead of a
	// channel-by-channel map that can drift.
	secrets := detectConfiguredSecrets(bc.Settings, bc.SecureFieldNames())
	resp.ConfiguredSecrets = secrets

	// Parse settings into a generic map for JSON response
	settings := map[string]any{}
	if len(bc.Settings) > 0 {
		if err := json.Unmarshal(bc.Settings, &settings); err != nil {
			resp.Config = map[string]any{}
			return resp
		}
	}
	mergeA2ADefaultSettings(settings, item)

	// Remove secure fields from response
	for _, key := range secrets {
		delete(settings, key)
	}
	addChannelCommonConfig(settings, bc)
	resp.Config = settings

	return resp
}

func defaultChannelConfig(configKey string) *config.Channel {
	return config.DefaultConfig().Channels.Get(configKey)
}

// mergeA2ADefaultSettings keeps the Web UI useful for existing configs that
// only set a few A2A fields. The channel itself applies the same defaults at
// runtime; here they are exposed so the form can display and edit them.
func mergeA2ADefaultSettings(settings map[string]any, item channelCatalogItem) {
	if item.Name != config.ChannelA2A {
		return
	}
	bc := defaultChannelConfig(item.ConfigKey)
	if bc == nil || len(bc.Settings) == 0 {
		return
	}
	var defaults map[string]any
	if err := json.Unmarshal(bc.Settings, &defaults); err != nil {
		return
	}
	for key, value := range defaults {
		if _, exists := settings[key]; !exists {
			settings[key] = value
		}
	}
}

func addChannelCommonConfig(settings map[string]any, bc *config.Channel) {
	settings["enabled"] = bc.Enabled
	if len(bc.AllowFrom) > 0 {
		settings["allow_from"] = []string(bc.AllowFrom)
	}
	settings["commands_enabled"] = bc.CommandsAreEnabled()
	if bc.ReasoningChannelID != "" {
		settings["reasoning_channel_id"] = bc.ReasoningChannelID
	}
	if bc.GroupTrigger.MentionOnly || len(bc.GroupTrigger.Prefixes) > 0 ||
		bc.GroupTrigger.ObserveUnmentionedGroupMessages {
		settings["group_trigger"] = bc.GroupTrigger
	}
	if bc.Typing.Enabled {
		settings["typing"] = bc.Typing
	}
	if bc.Placeholder.Enabled || len(bc.Placeholder.Text) > 0 {
		settings["placeholder"] = bc.Placeholder
	}
	if !bc.InboundRateLimit.IsZero() {
		settings["inbound_rate_limit"] = bc.InboundRateLimit
	}
	if _, exists := settings["streaming"]; !exists {
		if streaming, ok := channelStreamingConfig(bc); ok {
			if !streaming.IsZero() {
				settings["streaming"] = streaming
			}
		}
	}
}

func channelStreamingConfig(bc *config.Channel) (config.StreamingConfig, bool) {
	if bc == nil {
		return config.StreamingConfig{}, false
	}

	decoded, err := bc.GetDecoded()
	if err != nil || decoded == nil {
		return config.StreamingConfig{}, false
	}

	value := reflect.ValueOf(decoded)
	if value.Kind() == reflect.Pointer {
		if value.IsNil() {
			return config.StreamingConfig{}, false
		}
		value = value.Elem()
	}
	if value.Kind() != reflect.Struct {
		return config.StreamingConfig{}, false
	}

	field := value.FieldByName("Streaming")
	if !field.IsValid() || !field.CanInterface() {
		return config.StreamingConfig{}, false
	}
	streaming, ok := field.Interface().(config.StreamingConfig)
	return streaming, ok
}

func detectConfiguredSecrets(settings config.RawNode, fields []string) []string {
	found := []string{}
	if len(settings) == 0 || len(fields) == 0 {
		return found
	}

	var m map[string]any
	if err := json.Unmarshal(settings, &m); err != nil {
		return found
	}

	for _, key := range fields {
		if secretValuePresent(m[key]) {
			found = append(found, key)
		}
	}
	return found
}

func secretValuePresent(value any) bool {
	switch v := value.(type) {
	case string:
		return v != ""
	case map[string]any:
		s, ok := v["s"].(string)
		return ok && s != ""
	case []any:
		for _, item := range v {
			if secretValuePresent(item) {
				return true
			}
		}
	}
	return false
}
