package tools

import (
	"encoding/json"
	"sort"
	"strings"

	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

const (
	// compactSchemaMaxBytes bounds one tool's schema inside a tool_search
	// result. Discovery results are exempt from the artifact spill, so the
	// producer must keep the inline payload bounded.
	compactSchemaMaxBytes = 4096
	// compactDescriptionMaxRunes keeps tool descriptions useful without
	// carrying a vendor's full marketing copy in every search result.
	compactDescriptionMaxRunes = 240
	compactSchemaMaxDepth      = 6
	compactSchemaMaxSummary    = 64
)

// compactSchemaDrop lists JSON-Schema annotation keys that do not change how a
// call is made. Removing them is the largest and safest reduction: vendor
// descriptions, examples and defaults often dwarf the structural schema.
var compactSchemaDrop = map[string]struct{}{
	"$comment": {}, "$id": {}, "$schema": {}, "$anchor": {},
	"default": {}, "deprecated": {}, "description": {}, "example": {},
	"examples": {}, "readOnly": {}, "title": {}, "writeOnly": {},
}

var compactSchemaKeep = map[string]struct{}{
	"$defs": {}, "$ref": {}, "additionalProperties": {},
	"allOf": {}, "anyOf": {}, "const": {}, "definitions": {},
	"enum": {}, "exclusiveMaximum": {}, "exclusiveMinimum": {},
	"format": {}, "items": {}, "maximum": {}, "maxItems": {},
	"maxLength": {}, "minimum": {}, "minItems": {}, "minLength": {},
	"not": {}, "nullable": {}, "oneOf": {}, "pattern": {},
	"properties": {}, "required": {}, "type": {},
}

func compactToolDescription(description string) string {
	description = strings.TrimSpace(description)
	if len([]rune(description)) <= compactDescriptionMaxRunes {
		return description
	}
	return string([]rune(description)[:compactDescriptionMaxRunes-1]) + "…"
}

// compactToolSchema returns a bounded structural view of a JSON schema. It
// keeps the keywords needed to build arguments (types, properties, required,
// items, enums and simple constraints) and drops annotations. If the result is
// still over budget, it degrades to a per-property type summary.
func compactToolSchema(schema map[string]any) map[string]any {
	if len(schema) == 0 {
		return toolshared.EmptyObjectSchema()
	}
	compact, _ := compactSchemaValue(schema, 0).(map[string]any)
	if len(compact) == 0 {
		return toolshared.EmptyObjectSchema()
	}
	if schemaJSONBytes(compact) <= compactSchemaMaxBytes {
		return compact
	}
	summary := summarizeToolSchema(schema, compactSchemaMaxSummary)
	summary["schema_limited"] = true
	if schemaJSONBytes(summary) <= compactSchemaMaxBytes {
		return summary
	}
	minimal := summarizeToolSchema(schema, 16)
	minimal["schema_limited"] = true
	return minimal
}

func compactSchemaValue(node any, depth int) any {
	if depth > compactSchemaMaxDepth {
		if object, ok := node.(map[string]any); ok {
			trimmed := map[string]any{}
			if typ, ok := object["type"]; ok {
				trimmed["type"] = typ
			}
			return trimmed
		}
		return node
	}

	switch typed := node.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, value := range typed {
			if _, drop := compactSchemaDrop[key]; drop {
				continue
			}
			if _, keep := compactSchemaKeep[key]; !keep {
				continue
			}
			switch key {
			case "properties", "$defs", "definitions":
				props, ok := value.(map[string]any)
				if !ok {
					out[key] = value
					continue
				}
				compactProps := make(map[string]any, len(props))
				for name, prop := range props {
					compactProps[name] = compactSchemaValue(prop, depth+1)
				}
				out[key] = compactProps
			case "items", "not", "additionalProperties":
				out[key] = compactSchemaValue(value, depth+1)
			case "oneOf", "anyOf", "allOf":
				out[key] = compactSchemaList(value, depth+1)
			default:
				out[key] = value
			}
		}
		return out
	case []any:
		return compactSchemaList(typed, depth)
	case []map[string]any:
		items := make([]any, len(typed))
		for i := range typed {
			items[i] = compactSchemaValue(typed[i], depth)
		}
		return items
	default:
		return node
	}
}

func compactSchemaList(value any, depth int) any {
	switch typed := value.(type) {
	case []any:
		out := make([]any, len(typed))
		for i := range typed {
			out[i] = compactSchemaValue(typed[i], depth)
		}
		return out
	case []map[string]any:
		out := make([]any, len(typed))
		for i := range typed {
			out[i] = compactSchemaValue(typed[i], depth)
		}
		return out
	default:
		return value
	}
}

// summarizeToolSchema keeps every required property and the first
// maxProperties others, with only their type/enum/items shape. Property names
// are deterministic so the payload is byte-stable across calls.
func summarizeToolSchema(schema map[string]any, maxProperties int) map[string]any {
	out := map[string]any{}
	if typ, ok := schema["type"]; ok {
		out["type"] = typ
	} else {
		out["type"] = "object"
	}
	if required, ok := schema["required"]; ok {
		out["required"] = required
	}
	props, _ := schema["properties"].(map[string]any)
	if len(props) > 0 {
		requiredSet := requiredPropertySet(schema["required"])
		names := make([]string, 0, len(props))
		for name := range props {
			names = append(names, name)
		}
		sort.Strings(names)
		ordered := make([]string, 0, len(names))
		for _, name := range names {
			if requiredSet[name] {
				ordered = append(ordered, name)
			}
		}
		for _, name := range names {
			if !requiredSet[name] {
				ordered = append(ordered, name)
			}
		}
		if maxProperties > 0 && len(ordered) > maxProperties {
			// Required fields are not optional: never drop one to satisfy the
			// summary budget. The compactor still bounds the overall payload by
			// reducing each property to its structural shape.
			if requiredCount := len(requiredSet); requiredCount > maxProperties {
				maxProperties = requiredCount
			}
			ordered = ordered[:maxProperties]
		}
		summary := make(map[string]any, len(ordered))
		for _, name := range ordered {
			prop, _ := props[name].(map[string]any)
			entry := map[string]any{}
			if typ, ok := prop["type"]; ok {
				entry["type"] = typ
			}
			if enum, ok := prop["enum"]; ok && enumSize(enum) <= 16 {
				entry["enum"] = enum
			}
			if items, ok := prop["items"].(map[string]any); ok {
				if typ, ok := items["type"]; ok {
					entry["items"] = map[string]any{"type": typ}
				}
			}
			summary[name] = entry
		}
		out["properties"] = summary
	}
	return out
}

func requiredPropertySet(value any) map[string]bool {
	set := map[string]bool{}
	switch typed := value.(type) {
	case []string:
		for _, name := range typed {
			set[name] = true
		}
	case []any:
		for _, raw := range typed {
			if name, ok := raw.(string); ok {
				set[name] = true
			}
		}
	}
	return set
}

func enumSize(value any) int {
	switch typed := value.(type) {
	case []any:
		return len(typed)
	case []string:
		return len(typed)
	default:
		return 0
	}
}

func schemaJSONBytes(schema map[string]any) int {
	encoded, err := json.Marshal(schema)
	if err != nil {
		return int(^uint(0) >> 1)
	}
	return len(encoded)
}
