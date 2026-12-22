package config

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"
)

const redactedConfigValue = "[REDACTED]"

// SanitizedSnapshot returns the effective configuration as a JSON-compatible
// map with credentials removed. SecureString fields are already omitted by
// their JSON marshaling; this method additionally redacts plaintext secrets
// (for example provider API keys, MCP environment values and HTTP headers)
// and replaces them with a stable marker so the model can tell they exist
// without seeing their value.
//
// The result is intentionally a fresh map: callers must not use it to mutate
// the live configuration.
func (c *Config) SanitizedSnapshot() map[string]any {
	if c == nil {
		return map[string]any{}
	}
	encoded, err := json.Marshal(c)
	if err != nil {
		return map[string]any{"error": "configuration is not serializable"}
	}

	// Replace exact secure values that may have been copied into a plaintext
	// field (plugin config, command arguments, and so on).
	encoded = []byte(c.SensitiveDataReplacer().Replace(string(encoded)))

	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var raw any
	if err := decoder.Decode(&raw); err != nil {
		return map[string]any{"error": "configuration is not serializable"}
	}
	snapshot, ok := sanitizeConfigValue("", raw).(map[string]any)
	if !ok {
		return map[string]any{}
	}
	redactMessageTargets(snapshot)
	redactChannelIdentifiers(snapshot)
	return snapshot
}

// redactChannelIdentifiers hides the user and chat IDs configured on
// channel_list entries: allow_from entries and reasoning_channel_id. The "*"
// wildcard stays visible because it is not an identifier and tells the model
// the channel accepts everyone; an empty allow_from stays empty for the same
// reason.
func redactChannelIdentifiers(snapshot map[string]any) {
	channels, _ := snapshot["channel_list"].(map[string]any)
	for _, raw := range channels {
		channel, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if id, _ := channel["reasoning_channel_id"].(string); id != "" {
			channel["reasoning_channel_id"] = redactedConfigValue
		}
		allowFrom, _ := channel["allow_from"].([]any)
		for i, entry := range allowFrom {
			if id, _ := entry.(string); id != "*" {
				allowFrom[i] = redactedConfigValue
			}
		}
	}
}

// redactMessageTargets hides the destination chat IDs of tools.message.targets,
// including the chat part of "<channel>:<chat_id>" entries in from, while
// keeping the alias names and channels visible.
func redactMessageTargets(snapshot map[string]any) {
	tools, _ := snapshot["tools"].(map[string]any)
	message, _ := tools["message"].(map[string]any)
	targets, _ := message["targets"].(map[string]any)
	for _, raw := range targets {
		target, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		target["chat_id"] = redactedConfigValue
		from, _ := target["from"].([]any)
		for i, entry := range from {
			if session, ok := entry.(string); ok {
				if channel, _, found := strings.Cut(session, ":"); found {
					from[i] = channel + ":" + redactedConfigValue
				}
			}
		}
	}
}

func sanitizeConfigValue(key string, value any) any {
	name := sanitizeConfigKey(key)
	if name != "" {
		if isSensitiveConfigKey(name) {
			return redactedConfigValue
		}
		if isCredentialContainerKey(name) {
			return redactCredentialContainer(value)
		}
	}

	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for childKey, childValue := range typed {
			out[childKey] = sanitizeConfigValue(childKey, childValue)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = sanitizeConfigValue(key, item)
		}
		return out
	case string:
		if typed == "[NOT_HERE]" {
			return redactedConfigValue
		}
		if looksLikeCredentialAssignment(typed) {
			return redactedConfigValue
		}
		return redactURLUserinfo(typed)
	default:
		return value
	}
}

// redactCredentialContainer keeps the names in maps such as env and headers
// but hides every value, because those containers routinely hold credentials
// under arbitrary names.
func redactCredentialContainer(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, child := range typed {
			if child == nil || child == "" {
				out[key] = child
				continue
			}
			out[key] = redactedConfigValue
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i := range typed {
			out[i] = redactedConfigValue
		}
		return out
	case string:
		if typed == "" {
			return typed
		}
		return redactedConfigValue
	default:
		return value
	}
}

func sanitizeConfigKey(key string) string {
	key = strings.ToLower(strings.TrimSpace(key))
	key = strings.NewReplacer("-", "_", " ", "_").Replace(key)
	return key
}

func isSensitiveConfigKey(name string) bool {
	switch name {
	case "token", "api_key", "apikey", "secret", "password", "passphrase",
		"credential", "credentials", "private_key", "authorization",
		"proxy_authorization", "cookie", "set_cookie", "bearer":
		return true
	}

	for _, suffix := range []string{
		"_token", "_secret", "_password", "_passphrase", "_credential",
		"_credentials", "_api_key", "_apikey", "_private_key",
		"_authorization", "_cookie",
	} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}

	for _, fragment := range []string{
		"api_key", "apikey", "private_key", "password", "passphrase",
		"secret", "credential",
	} {
		if strings.Contains(name, fragment) {
			return true
		}
	}
	return false
}

func isCredentialContainerKey(name string) bool {
	switch name {
	case "env", "env_set", "environment", "headers", "custom_headers":
		return true
	default:
		return false
	}
}

func looksLikeCredentialAssignment(value string) bool {
	lower := strings.ToLower(value)
	for _, marker := range []string{
		"api_key=", "api-key=", "apikey=", "access_token=", "auth_token=",
		"token=", "secret=", "password=", "passphrase=", "key=", "signature=",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// redactURLUserinfo removes credentials embedded in a URL such as
// postgresql://user:password@host/db while keeping the endpoint readable.
func redactURLUserinfo(value string) string {
	if !strings.Contains(value, "://") || !strings.Contains(value, "@") {
		return value
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.User == nil {
		return value
	}
	parsed.User = url.User(redactedConfigValue)
	return parsed.String()
}
