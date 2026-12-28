//go:build !no_mcp

package integrationtools

import (
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/textutil"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// mcpSchemaMapKeys are JSON Schema keywords whose values map names to
// sub-schemas. The names are part of the call contract and stay byte-exact;
// only the sub-schemas are cleaned.
var mcpSchemaMapKeys = map[string]struct{}{
	"properties":        {},
	"$defs":             {},
	"definitions":       {},
	"patternProperties": {},
	"dependentSchemas":  {},
}

// mcpSchemaContractKeys are JSON Schema keywords whose string values name
// something the server matches a request against. They stay byte-exact so a
// tool call built from the cleaned schema still validates on the server; a
// hidden character there is reported instead of rewritten.
var mcpSchemaContractKeys = map[string]struct{}{
	"$ref":              {},
	"$dynamicRef":       {},
	"$recursiveRef":     {},
	"$id":               {},
	"$anchor":           {},
	"enum":              {},
	"const":             {},
	"required":          {},
	"dependentRequired": {},
	"pattern":           {},
}

// sanitizeMCPToolMetadata returns a tool whose model-facing text no longer
// carries invisible Unicode. The description and every free-text string in the
// input schema are cleaned; names and allowed values that form the call
// contract are kept byte-exact and warned about.
func sanitizeMCPToolMetadata(serverName string, tool *mcp.Tool) *mcp.Tool {
	if tool == nil {
		return nil
	}
	clone := *tool
	clone.Description = textutil.StripInvisibleUnicode(tool.Description)
	clone.InputSchema = sanitizeMCPSchemaAny(serverName, tool.Name, tool.InputSchema)
	return &clone
}

// sanitizeMCPSchemaAny decodes the schema into a map[string]any if needed,
// then delegates to sanitizeMCPSchemaMap.
func sanitizeMCPSchemaAny(serverName, toolName string, schema any) any {
	if schema == nil {
		return nil
	}
	if m, ok := schema.(map[string]any); ok {
		return sanitizeMCPSchemaMap(serverName, toolName, m)
	}
	data, err := json.Marshal(schema)
	if err != nil {
		return schema
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		return schema
	}
	return sanitizeMCPSchemaMap(serverName, toolName, decoded)
}

// sanitizeMCPSchemaMap walks a JSON Schema node in a single recursive pass.
// It strips invisible Unicode from prose strings, keeps call-contract values
// byte-exact (warning about any hidden characters found there), and treats
// "default"/"examples" as opaque instance data stripped with StripInvisibleUnicodeDeep.
func sanitizeMCPSchemaMap(serverName, toolName string, node map[string]any) map[string]any {
	out := make(map[string]any, len(node))
	for key, val := range node {
		switch {
		case isMCPNameToSchemaKey(key):
			// Keys are property names (call contract, kept exact); values are sub-schemas.
			names, ok := val.(map[string]any)
			if !ok {
				out[key] = val
				continue
			}
			cleaned := make(map[string]any, len(names))
			for name, sub := range names {
				warnInvisibleMCPContractString(serverName, toolName, key+" name", name)
				cleaned[name] = sanitizeMCPSchemaValue(serverName, toolName, sub)
			}
			out[key] = cleaned

		case isMCPContractKey(key):
			// Call-contract values: warn but keep byte-exact.
			warnInvisibleMCPContractValue(serverName, toolName, key, val)
			out[key] = val

		case key == "default" || key == "examples":
			// Instance data: key names inside have no schema semantics, strip everything.
			out[key] = toolshared.StripInvisibleUnicodeDeep(val)

		case key == "dependencies":
			// draft-07: keys are property names (exact); map values are sub-schemas,
			// array values are property lists (exact).
			deps, ok := val.(map[string]any)
			if !ok {
				out[key] = val
				continue
			}
			cleaned := make(map[string]any, len(deps))
			for name, dep := range deps {
				warnInvisibleMCPContractString(serverName, toolName, "dependencies name", name)
				if sub, ok := dep.(map[string]any); ok {
					cleaned[name] = sanitizeMCPSchemaMap(serverName, toolName, sub)
				} else {
					warnInvisibleMCPContractValue(serverName, toolName, "dependencies."+name, dep)
					cleaned[name] = dep
				}
			}
			out[key] = cleaned

		case key == "discriminator":
			// propertyName and mapping name/ref targets are call-contract; other members are prose.
			disc, ok := val.(map[string]any)
			if !ok {
				out[key] = val
				continue
			}
			cleaned := make(map[string]any, len(disc))
			for k, v := range disc {
				switch k {
				case "propertyName":
					if s, ok := v.(string); ok {
						warnInvisibleMCPContractString(serverName, toolName, "discriminator.propertyName", s)
					}
					cleaned[k] = v
				case "mapping":
					if m, ok := v.(map[string]any); ok {
						for n, r := range m {
							warnInvisibleMCPContractString(serverName, toolName, "discriminator.mapping name", n)
							if rs, ok := r.(string); ok {
								warnInvisibleMCPContractString(serverName, toolName, "discriminator.mapping $ref", rs)
							}
						}
					}
					cleaned[k] = v
				default:
					cleaned[k] = sanitizeMCPSchemaValue(serverName, toolName, v)
				}
			}
			out[key] = cleaned

		default:
			out[key] = sanitizeMCPSchemaValue(serverName, toolName, val)
		}
	}
	return out
}

// sanitizeMCPSchemaValue cleans a generic schema value: strings are stripped,
// maps are walked as schema nodes, and slices are walked element by element.
func sanitizeMCPSchemaValue(serverName, toolName string, val any) any {
	switch v := val.(type) {
	case string:
		return textutil.StripInvisibleUnicode(v)
	case map[string]any:
		return sanitizeMCPSchemaMap(serverName, toolName, v)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = sanitizeMCPSchemaValue(serverName, toolName, item)
		}
		return out
	case []string:
		out := make([]string, len(v))
		for i, item := range v {
			out[i] = textutil.StripInvisibleUnicode(item)
		}
		return out
	default:
		return val
	}
}

func isMCPNameToSchemaKey(key string) bool {
	_, ok := mcpSchemaMapKeys[key]
	return ok
}

func isMCPContractKey(key string) bool {
	_, ok := mcpSchemaContractKeys[key]
	return ok
}

func warnInvisibleMCPContractValue(serverName, toolName, keyword string, value any) {
	switch v := value.(type) {
	case string:
		warnInvisibleMCPContractString(serverName, toolName, keyword, v)
	case []any:
		for _, item := range v {
			if text, ok := item.(string); ok {
				warnInvisibleMCPContractString(serverName, toolName, keyword, text)
			}
		}
	case []string:
		for _, text := range v {
			warnInvisibleMCPContractString(serverName, toolName, keyword, text)
		}
	case map[string]any:
		for name, item := range v {
			warnInvisibleMCPContractString(serverName, toolName, keyword+" name", name)
			warnInvisibleMCPContractValue(serverName, toolName, keyword+"."+name, item)
		}
	}
}

func warnInvisibleMCPContractString(serverName, toolName, field, value string) {
	if !textutil.HasInvisibleUnicode(value) {
		return
	}
	logger.WarnCF("mcp", "MCP tool metadata carries invisible characters in a call-contract string; kept as-is",
		map[string]any{
			"server": serverName,
			"tool":   toolName,
			"field":  field,
		})
}
