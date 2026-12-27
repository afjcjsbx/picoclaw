package tools

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestCompactToolSchemaStripsAnnotations(t *testing.T) {
	schema := map[string]any{
		"type":        "object",
		"title":       "Echo input",
		"description": "Long vendor description that should not reach the model",
		"$comment":    "internal",
		"default":     map[string]any{"text": "hi"},
		"properties": map[string]any{
			"text": map[string]any{
				"type":        "string",
				"description": strings.Repeat("description ", 40),
				"examples":    []any{"hello", "world"},
				"minLength":   1,
			},
			"mode": map[string]any{
				"type": "string",
				"enum": []any{"fast", "safe"},
			},
		},
		"required": []any{"text"},
	}
	compact := compactToolSchema(schema)
	encoded, err := json.Marshal(compact)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"description", "examples", "title", "$comment", "default"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("compact schema retained %q: %s", forbidden, encoded)
		}
	}
	for _, required := range []string{`"type":"object"`, `"required":["text"]`, `"minLength":1`, `"enum":["fast","safe"]`} {
		if !strings.Contains(string(encoded), required) {
			t.Fatalf("compact schema missing %s: %s", required, encoded)
		}
	}
}

func TestCompactToolSchemaBoundsHugeSchema(t *testing.T) {
	props := map[string]any{}
	for i := 0; i < 200; i++ {
		props[fmt.Sprintf("field_%03d", i)] = map[string]any{
			"type":        "string",
			"description": strings.Repeat("vendor detail ", 20),
		}
	}
	schema := map[string]any{
		"type":       "object",
		"properties": props,
		"required":   []string{"field_000"},
	}
	compact := compactToolSchema(schema)
	encoded, err := json.Marshal(compact)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) > compactSchemaMaxBytes {
		t.Fatalf("compact schema = %d bytes, want <= %d", len(encoded), compactSchemaMaxBytes)
	}
	if !strings.Contains(string(encoded), "field_000") {
		t.Fatalf("required property missing from compact schema: %s", encoded)
	}
}

func TestCompactToolSchemaKeepsNestedShape(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"filters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"tags": map[string]any{
						"type":  "array",
						"items": map[string]any{"type": "string", "description": "tag"},
					},
				},
				"required": []string{"tags"},
			},
		},
		"required": []string{"filters"},
	}
	compact := compactToolSchema(schema)
	encoded, err := json.Marshal(compact)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"filters"`, `"tags"`, `"items":{"type":"string"}`} {
		if !strings.Contains(string(encoded), want) {
			t.Fatalf("nested compact schema missing %s: %s", want, encoded)
		}
	}
}

func TestCompactToolSchemaReducesPayload(t *testing.T) {
	props := map[string]any{}
	for i := 0; i < 20; i++ {
		props[fmt.Sprintf("field_%02d", i)] = map[string]any{
			"type":        "string",
			"description": strings.Repeat("vendor explanation ", 8),
			"default":     "value",
			"examples":    []any{"one", "two"},
		}
	}
	schema := map[string]any{
		"type":        "object",
		"title":       "Long title",
		"description": strings.Repeat("tool description ", 50),
		"properties":  props,
		"required":    []string{"field_00", "field_01"},
	}
	full, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	compact, err := json.Marshal(compactToolSchema(schema))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("schema bytes: full=%d compact=%d saved=%d (%.1f%%)",
		len(full), len(compact), len(full)-len(compact),
		100*float64(len(full)-len(compact))/float64(len(full)))
	if len(compact) >= len(full)/2 {
		t.Fatalf("compact schema = %d bytes, want less than half of %d", len(compact), len(full))
	}
}

func TestCompactToolSchemaBoundsAllRequiredSchema(t *testing.T) {
	props := map[string]any{}
	required := make([]string, 0, 500)
	for i := 0; i < 500; i++ {
		name := fmt.Sprintf("required_property_with_a_long_name_%03d", i)
		required = append(required, name)
		props[name] = map[string]any{"type": "string"}
	}
	schema := map[string]any{
		"type":       "object",
		"properties": props,
		"required":   required,
	}
	encoded, err := json.Marshal(compactToolSchema(schema))
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) > compactSchemaMaxBytes {
		t.Fatalf("compact schema = %d bytes, want <= %d", len(encoded), compactSchemaMaxBytes)
	}
	if !strings.Contains(string(encoded), "schema_limited") {
		t.Fatalf("compact schema missing schema_limited: %s", encoded)
	}
	if !strings.Contains(string(encoded), "required_omitted") {
		t.Fatalf("compact schema missing required_omitted: %s", encoded)
	}
}

func TestCompactToolSchemaKeepsAllRequiredFields(t *testing.T) {
	props := map[string]any{}
	required := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		name := fmt.Sprintf("required_%02d", i)
		required = append(required, name)
		props[name] = map[string]any{"type": "string"}
	}
	for i := 0; i < 100; i++ {
		props[fmt.Sprintf("optional_%03d", i)] = map[string]any{"type": "string"}
	}
	schema := map[string]any{
		"type":       "object",
		"properties": props,
		"required":   required,
	}
	encoded, err := json.Marshal(compactToolSchema(schema))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range required {
		if !strings.Contains(string(encoded), name) {
			t.Fatalf("required field %s missing from compact schema", name)
		}
	}
}
