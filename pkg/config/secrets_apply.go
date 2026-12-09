package config

import (
	"reflect"
	"strings"
)

// ApplySecretsFromMap applies secrets from a raw JSON configuration payload
// (as received by the Web API) to the decoded channel settings and to the
// skills credentials.
//
// Security-managed values are loaded separately by SecurityCopyFrom, so the
// HTTP layer uses this method to let an explicit request value override the
// stored one, while omitted or redacted fields keep the existing secret.
func (c *Config) ApplySecretsFromMap(raw map[string]any) {
	if c == nil {
		return
	}

	channelsMap, hasChannels := rawMapField(raw, "channel_list")
	if !hasChannels {
		return
	}

	for chName, chData := range channelsMap {
		chMap, ok := chData.(map[string]any)
		if !ok {
			continue
		}
		bc := c.Channels.Get(chName)
		if bc == nil {
			continue
		}
		decoded, err := bc.GetDecoded()
		if err != nil || decoded == nil {
			continue
		}
		rv := reflect.ValueOf(decoded)
		if rv.Kind() == reflect.Pointer {
			rv = rv.Elem()
		}
		if rv.Kind() != reflect.Struct {
			continue
		}
		// Channel-specific settings live under the "settings" key in the raw map.
		settingsMap := chMap
		if sm, hasSettings := rawMapField(chMap, "settings"); hasSettings {
			settingsMap = sm
		}
		applySecureStringsToStruct(rv, settingsMap)
	}

	c.applySkillsSecrets(raw)
}

func (c *Config) applySkillsSecrets(raw map[string]any) {
	tools, hasTools := rawMapField(raw, "tools")
	if !hasTools {
		return
	}
	skills, hasSkills := rawMapField(tools, "skills")
	if !hasSkills {
		return
	}
	if github, hasGithub := rawMapField(skills, "github"); hasGithub {
		if token, hasToken := rawSecretString(github, "token"); hasToken {
			c.Tools.Skills.Github.Token.Set(token)
		}
	}
	if registries, hasRegistries := rawMapField(skills, "registries"); hasRegistries {
		for registryName, rawRegistry := range registries {
			registryMap, ok := rawRegistry.(map[string]any)
			if !ok {
				continue
			}
			if authToken, hasAuthToken := rawSecretString(registryMap, "auth_token"); hasAuthToken {
				registryCfg, _ := c.Tools.Skills.Registries.Get(registryName)
				registryCfg.AuthToken.Set(authToken)
				c.Tools.Skills.Registries.Set(registryName, registryCfg)
			}
		}
		return
	}

	registriesList, hasRegistries := skills["registries"].([]any)
	if !hasRegistries {
		return
	}
	for _, rawRegistry := range registriesList {
		registryMap, ok := rawRegistry.(map[string]any)
		if !ok {
			continue
		}
		name, _ := registryMap["name"].(string)
		if name == "" {
			continue
		}
		if authToken, hasAuthToken := rawSecretString(registryMap, "auth_token"); hasAuthToken {
			registryCfg, _ := c.Tools.Skills.Registries.Get(name)
			registryCfg.AuthToken.Set(authToken)
			c.Tools.Skills.Registries.Set(name, registryCfg)
		}
	}
}

var (
	secureStringType     = reflect.TypeOf(SecureString{})
	secureStringPtrType  = reflect.TypeOf(&SecureString{})
	secureStringsType    = reflect.TypeOf(SecureStrings{})
	secureStringsPtrType = reflect.TypeOf(&SecureStrings{})
)

// applySecureStringsToStruct copies secure values from rawMap into the matching
// fields of the decoded settings struct. Plain fields are intentionally left
// untouched because they are already merged by the normal config load path.
func applySecureStringsToStruct(rv reflect.Value, rawMap map[string]any) {
	if rv.Kind() != reflect.Struct || len(rawMap) == 0 {
		return
	}
	rt := rv.Type()
	for i := range rt.NumField() {
		field := rt.Field(i)
		if !field.IsExported() {
			continue
		}
		rawVal, ok := rawMap[jsonFieldName(field)]
		if !ok {
			continue
		}
		target := rv.Field(i)
		if !target.CanSet() {
			continue
		}

		switch field.Type {
		case secureStringType:
			if value, ok := rawVal.(string); ok {
				target.Set(reflect.ValueOf(*NewSecureString(value)))
			}
		case secureStringPtrType:
			if value, ok := rawVal.(string); ok {
				target.Set(reflect.ValueOf(NewSecureString(value)))
			}
		case secureStringsType:
			if values, ok := rawVal.([]any); ok {
				target.Set(reflect.ValueOf(secureStringsFromRaw(values)))
			}
		default:
			applyNestedSecureStrings(target, rawVal)
		}
	}
}

func applyNestedSecureStrings(target reflect.Value, rawVal any) {
	switch target.Kind() {
	case reflect.Struct:
		if nested, ok := rawVal.(map[string]any); ok {
			applySecureStringsToStruct(target, nested)
		}
	case reflect.Map:
		applyMapSecureStrings(target, rawVal)
	case reflect.Slice:
		applySliceSecureStrings(target, rawVal)
	}
}

func applyMapSecureStrings(target reflect.Value, rawVal any) {
	if target.Type().Key().Kind() != reflect.String || target.Type().Elem().Kind() != reflect.Struct {
		return
	}
	nestedMap, ok := rawVal.(map[string]any)
	if !ok {
		return
	}
	for key, rawEntry := range nestedMap {
		entry, ok := rawEntry.(map[string]any)
		if !ok {
			continue
		}
		keyValue := reflect.ValueOf(key).Convert(target.Type().Key())
		elem := reflect.New(target.Type().Elem()).Elem()
		if existing := target.MapIndex(keyValue); existing.IsValid() {
			elem.Set(existing)
		}
		applySecureStringsToStruct(elem, entry)
		target.SetMapIndex(keyValue, elem)
	}
}

func applySliceSecureStrings(target reflect.Value, rawVal any) {
	if target.Type().Elem().Kind() != reflect.Struct {
		return
	}
	items, ok := rawVal.([]any)
	if !ok {
		return
	}
	for idx, rawEntry := range items {
		if idx >= target.Len() {
			break
		}
		entry, ok := rawEntry.(map[string]any)
		if !ok {
			continue
		}
		applySecureStringsToStruct(target.Index(idx), entry)
	}
}

func secureStringsFromRaw(items []any) SecureStrings {
	values := make([]string, 0, len(items))
	for _, item := range items {
		if value, ok := item.(string); ok {
			values = append(values, value)
		}
	}
	return SimpleSecureStrings(values...)
}

func rawMapField(value map[string]any, key string) (map[string]any, bool) {
	raw, exists := value[key]
	if !exists {
		return nil, false
	}
	m, isMap := raw.(map[string]any)
	return m, isMap
}

func rawSecretString(m map[string]any, key string) (string, bool) {
	if raw, exists := m[key]; exists {
		if s, ok := raw.(string); ok {
			return s, true
		}
	}
	if raw, exists := m["_"+key]; exists {
		if s, ok := raw.(string); ok {
			return s, true
		}
	}
	return "", false
}

func jsonFieldName(field reflect.StructField) string {
	name := strings.Split(field.Tag.Get("json"), ",")[0]
	switch name {
	case "-":
		return ""
	case "":
		return field.Name
	default:
		return name
	}
}
