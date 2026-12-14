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
	// compactSchemaMaxCandidates bounds how many properties the summary tries
	// to include, keeping the size checks bounded even for a hostile schema.
	compactSchemaMaxCandidates = 256
	// compactSchemaMarkerReserve leaves room for schema_limited and the
	// truncation markers added after the property selection.
	compactSchemaMarkerReserve = 128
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
// still over budget, it degrades to a summary that is guaranteed to serialize
// within compactSchemaMaxBytes.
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
	return boundedToolSchemaSummary(schema)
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

// boundedToolSchemaSummary returns a deterministic structural summary that is
// guaranteed to serialize within compactSchemaMaxBytes. Required properties are
// considered first; each one is added only while the encoded summary fits the
// budget. Omitted properties are reported with truncation markers instead of
// silently growing the payload past the cap.
func boundedToolSchemaSummary(schema map[string]any) map[string]any {
	summary := map[string]any{
		"type":           schemaType(schema),
		"schema_limited": true,
	}
	props, _ := schema["properties"].(map[string]any)
	requiredSet := requiredPropertySet(schema["required"])
	names := sortedPropertyNames(props, requiredSet)
	totalNames := len(names)
	totalRequired := 0
	for _, name := range names {
		if requiredSet[name] {
			totalRequired++
		}
	}
	if len(names) > compactSchemaMaxCandidates {
		names = names[:compactSchemaMaxCandidates]
	}

	// Reserve room for the truncation markers added after property selection.
	budget := compactSchemaMaxBytes - compactSchemaMarkerReserve
	included := make(map[string]any, len(names))
	includedOrder := make([]string, 0, len(names))
	includedRequired := make([]string, 0, len(requiredSet))
	for _, name := range names {
		prop, _ := props[name].(map[string]any)
		included[name] = compactSchemaSummaryEntry(prop)
		if requiredSet[name] {
			includedRequired = append(includedRequired, name)
		}
		summary["properties"] = included
		if len(includedRequired) > 0 {
			summary["required"] = includedRequired
		}
		if schemaJSONBytes(summary) <= budget {
			includedOrder = append(includedOrder, name)
			continue
		}
		delete(included, name)
		if requiredSet[name] {
			includedRequired = includedRequired[:len(includedRequired)-1]
		}
	}

	if len(included) == 0 {
		delete(summary, "properties")
	} else {
		summary["properties"] = included
	}
	if len(includedRequired) == 0 {
		delete(summary, "required")
	} else {
		summary["required"] = includedRequired
	}
	omittedRequired := totalRequired - len(includedRequired)
	if len(included) < totalNames {
		summary["properties_truncated"] = true
	}
	if omittedRequired > 0 {
		summary["required_omitted"] = omittedRequired
	}

	// The reserve covers the markers above; this loop is the final hard guard.
	for schemaJSONBytes(summary) > compactSchemaMaxBytes && len(includedOrder) > 0 {
		last := includedOrder[len(includedOrder)-1]
		includedOrder = includedOrder[:len(includedOrder)-1]
		delete(included, last)
		includedRequired = removeString(includedRequired, last)
		if len(included) == 0 {
			delete(summary, "properties")
		}
		if len(includedRequired) == 0 {
			delete(summary, "required")
		}
		if requiredSet[last] {
			omittedRequired++
			summary["required_omitted"] = omittedRequired
		}
		summary["properties_truncated"] = true
	}
	return summary
}

func schemaType(schema map[string]any) any {
	if typ, ok := schema["type"]; ok {
		return typ
	}
	return "object"
}

// sortedPropertyNames orders required properties first, then optional ones,
// alphabetically within each group so the payload is byte-stable across calls.
func sortedPropertyNames(props map[string]any, required map[string]bool) []string {
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	sort.Strings(names)
	ordered := make([]string, 0, len(names))
	for _, name := range names {
		if required[name] {
			ordered = append(ordered, name)
		}
	}
	for _, name := range names {
		if !required[name] {
			ordered = append(ordered, name)
		}
	}
	return ordered
}

func compactSchemaSummaryEntry(prop map[string]any) map[string]any {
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
	return entry
}

func removeString(values []string, target string) []string {
	for i, value := range values {
		if value == target {
			return append(values[:i], values[i+1:]...)
		}
	}
	return values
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
