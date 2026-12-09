package tools

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// maxOutputSchemaErrors bounds the validator output so a malformed child result
// cannot flood the parent context.
const maxOutputSchemaErrors = 10

// validateOutputSchema checks a child's final text against the lightweight
// schema subset accepted by output_schema. It intentionally does not implement
// the full JSON Schema specification: PicoClaw only needs type, object
// properties/required, array items and enum checks, and avoiding a full
// validator keeps the binary small.
func validateOutputSchema(content string, schema map[string]any) []string {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return []string{"result is empty"}
	}

	var value any
	if err := json.Unmarshal([]byte(trimmed), &value); err != nil {
		return []string{"result is not valid JSON: " + err.Error()}
	}

	var errors []string
	validateSchemaNode(value, schema, "$", &errors)
	if len(errors) > maxOutputSchemaErrors {
		errors = errors[:maxOutputSchemaErrors]
	}
	return errors
}

func validateSchemaNode(value any, schema map[string]any, path string, errors *[]string) {
	if len(schema) == 0 {
		return
	}

	if rawType, ok := schema["type"]; ok {
		if !matchesSchemaType(value, rawType) {
			*errors = append(*errors, fmt.Sprintf(
				"%s: expected %s, got %s",
				path, schemaTypeLabel(rawType), jsonTypeLabel(value),
			))
			return
		}
	}

	if rawEnum, ok := schema["enum"]; ok {
		if !matchesEnum(value, rawEnum) {
			*errors = append(*errors, fmt.Sprintf("%s: value is not one of the allowed enum values", path))
		}
	}

	switch typed := value.(type) {
	case map[string]any:
		validateObjectSchema(typed, schema, path, errors)
	case []any:
		validateArraySchema(typed, schema, path, errors)
	case string:
		validateStringLength(typed, schema, path, errors)
	}
}

func validateObjectSchema(value map[string]any, schema map[string]any, path string, errors *[]string) {
	properties, _ := schema["properties"].(map[string]any)

	if rawRequired, ok := schema["required"]; ok {
		for _, name := range stringSlice(rawRequired) {
			if _, present := value[name]; !present {
				*errors = append(*errors, fmt.Sprintf("%s.%s: required property is missing", path, name))
			}
		}
	}

	keys := make([]string, 0, len(value))
	for key := range value {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, key := range keys {
		childSchema, known := properties[key].(map[string]any)
		if !known {
			if additional, ok := schema["additionalProperties"].(bool); ok && !additional {
				*errors = append(*errors, fmt.Sprintf("%s.%s: additional property is not allowed", path, key))
			}
			continue
		}
		validateSchemaNode(value[key], childSchema, path+"."+key, errors)
	}
}

func validateArraySchema(value []any, schema map[string]any, path string, errors *[]string) {
	if rawMin, ok := schema["minItems"]; ok {
		if wantMin, ok := numberValue(rawMin); ok && float64(len(value)) < wantMin {
			*errors = append(
				*errors,
				fmt.Sprintf("%s: expected at least %d items, got %d", path, int(wantMin), len(value)),
			)
		}
	}
	if rawMax, ok := schema["maxItems"]; ok {
		if wantMax, ok := numberValue(rawMax); ok && float64(len(value)) > wantMax {
			*errors = append(
				*errors,
				fmt.Sprintf("%s: expected at most %d items, got %d", path, int(wantMax), len(value)),
			)
		}
	}
	if items, ok := schema["items"].(map[string]any); ok {
		for i, item := range value {
			validateSchemaNode(item, items, fmt.Sprintf("%s[%d]", path, i), errors)
		}
	}
}

func validateStringLength(value string, schema map[string]any, path string, errors *[]string) {
	runes := len([]rune(value))
	if rawMin, ok := schema["minLength"]; ok {
		if wantMin, ok := numberValue(rawMin); ok && float64(runes) < wantMin {
			*errors = append(*errors, fmt.Sprintf("%s: string is shorter than %d characters", path, int(wantMin)))
		}
	}
	if rawMax, ok := schema["maxLength"]; ok {
		if wantMax, ok := numberValue(rawMax); ok && float64(runes) > wantMax {
			*errors = append(*errors, fmt.Sprintf("%s: string is longer than %d characters", path, int(wantMax)))
		}
	}
}

func matchesSchemaType(value any, rawType any) bool {
	switch typed := rawType.(type) {
	case string:
		return matchesSingleType(value, typed)
	case []any:
		for _, item := range typed {
			if name, ok := item.(string); ok && matchesSingleType(value, name) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func matchesSingleType(value any, want string) bool {
	switch want {
	case "object":
		_, ok := value.(map[string]any)
		return ok
	case "array":
		_, ok := value.([]any)
		return ok
	case "string":
		_, ok := value.(string)
		return ok
	case "number":
		_, ok := value.(float64)
		return ok
	case "integer":
		number, ok := value.(float64)
		return ok && number == float64(int64(number))
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "null":
		return value == nil
	default:
		return false
	}
}

func matchesEnum(value any, rawEnum any) bool {
	values, ok := rawEnum.([]any)
	if !ok {
		return true
	}
	for _, candidate := range values {
		if reflect.DeepEqual(value, candidate) {
			return true
		}
	}
	return false
}

func stringSlice(raw any) []string {
	switch typed := raw.(type) {
	case []string:
		return typed
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if name, ok := item.(string); ok {
				out = append(out, name)
			}
		}
		return out
	default:
		return nil
	}
}

func numberValue(raw any) (float64, bool) {
	switch typed := raw.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	default:
		return 0, false
	}
}

func schemaTypeLabel(raw any) string {
	switch typed := raw.(type) {
	case string:
		return typed
	case []any:
		labels := make([]string, 0, len(typed))
		for _, item := range typed {
			if name, ok := item.(string); ok {
				labels = append(labels, name)
			}
		}
		return strings.Join(labels, "|")
	default:
		return "unknown"
	}
}

func jsonTypeLabel(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	default:
		return fmt.Sprintf("%T", value)
	}
}
