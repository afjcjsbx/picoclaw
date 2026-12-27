package config

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

func decodeJSONWithDiagnostics(data []byte, target any, label string) error {
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return wrapJSONError(data, err, label)
	}

	unknownFields := collectUnknownJSONFields(raw, reflect.TypeOf(target), "")
	if len(unknownFields) > 0 {
		sort.Strings(unknownFields)
		return fmt.Errorf(
			"%s contains unknown field(s): %s",
			label,
			strings.Join(unknownFields, ", "),
		)
	}

	if err := json.Unmarshal(data, target); err != nil {
		return wrapJSONError(data, err, label)
	}
	return nil
}

// removedJSONFields lists keys that older versions accepted and newer versions
// deliberately dropped. Decoding tolerates them so an existing config keeps
// loading after the upgrade; their values no longer have any effect. Keep the
// list small and remove an entry once configs that used it are unsupported.
var removedJSONFields = map[string]struct{}{
	"tools.max_inline_result_chars": {},
	// MCP discovery now always exposes the BM25-backed tool_search bridge, so
	// the per-engine switches are gone. Configs written before the
	// consolidation still carry them and must keep loading.
	"tools.mcp.discovery.use_bm25":  {},
	"tools.mcp.discovery.use_regex": {},
	// The keyless Sogou and DuckDuckGo scrapers were replaced by Keenable and
	// Firecrawl; existing configs may still carry their blocks.
	"tools.web.sogou":      {},
	"tools.web.duckduckgo": {},
}

func wrapJSONError(data []byte, err error, label string) error {
	switch e := err.(type) {
	case *json.SyntaxError:
		line, col := lineAndColumnForOffset(data, e.Offset)
		return fmt.Errorf("%s: syntax error at line %d, column %d: %w", label, line, col, err)
	case *json.UnmarshalTypeError:
		line, col := lineAndColumnForOffset(data, e.Offset)
		field := strings.TrimSpace(e.Field)
		if field != "" {
			return fmt.Errorf(
				"%s: type error at line %d, column %d for field %q: expected %s but got %s",
				label, line, col, field, e.Type.String(), e.Value,
			)
		}
		return fmt.Errorf(
			"%s: type error at line %d, column %d: expected %s but got %s",
			label, line, col, e.Type.String(), e.Value,
		)
	default:
		return fmt.Errorf("failed to parse %s: %w", label, err)
	}
}

func lineAndColumnForOffset(data []byte, offset int64) (int, int) {
	if offset <= 0 {
		return 1, 1
	}
	if offset > int64(len(data)) {
		offset = int64(len(data))
	}

	line := 1
	column := 1
	for i := int64(0); i < offset-1; i++ {
		if data[i] == '\n' {
			line++
			column = 1
			continue
		}
		column++
	}
	return line, column
}

func collectUnknownJSONFields(raw any, targetType reflect.Type, path string) []string {
	targetType = derefType(targetType)
	if targetType == nil {
		return nil
	}

	switch targetType.Kind() {
	case reflect.Struct:
		obj, ok := raw.(map[string]any)
		if !ok {
			return nil
		}
		fieldMap := jsonFieldTypeMap(targetType)
		var issues []string
		for key, value := range obj {
			fieldType, exists := fieldMap[key]
			fieldPath := appendJSONPath(path, key)
			if !exists {
				if _, removed := removedJSONFields[fieldPath]; !removed {
					issues = append(issues, fieldPath)
				}
				continue
			}
			issues = append(issues, collectUnknownJSONFields(value, fieldType, fieldPath)...)
		}
		return issues
	case reflect.Slice, reflect.Array:
		items, ok := raw.([]any)
		if !ok {
			return nil
		}
		var issues []string
		elemType := targetType.Elem()
		for i, item := range items {
			itemPath := fmt.Sprintf("%s[%d]", path, i)
			issues = append(issues, collectUnknownJSONFields(item, elemType, itemPath)...)
		}
		return issues
	case reflect.Map:
		obj, ok := raw.(map[string]any)
		if !ok {
			return nil
		}
		var issues []string
		elemType := targetType.Elem()
		for key, value := range obj {
			fieldPath := appendJSONPath(path, key)
			issues = append(issues, collectUnknownJSONFields(value, elemType, fieldPath)...)
		}
		return issues
	default:
		return nil
	}
}

func jsonFieldTypeMap(t reflect.Type) map[string]reflect.Type {
	result := make(map[string]reflect.Type)
	populateJSONFieldTypeMap(result, derefType(t))
	return result
}

func populateJSONFieldTypeMap(result map[string]reflect.Type, t reflect.Type) {
	if t == nil || t.Kind() != reflect.Struct {
		return
	}

	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}

		tag := field.Tag.Get("json")
		name := strings.Split(tag, ",")[0]
		if name == "-" {
			continue
		}

		if field.Anonymous && name == "" {
			populateJSONFieldTypeMap(result, derefType(field.Type))
			continue
		}

		if name == "" {
			name = field.Name
		}
		result[name] = field.Type
	}
}

func derefType(t reflect.Type) reflect.Type {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

func appendJSONPath(path, segment string) string {
	if path == "" {
		return segment
	}
	return path + "." + segment
}
