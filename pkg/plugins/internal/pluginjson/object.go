package pluginjson

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

// Object rejects JSON null as well as arrays/scalars. Go's ordinary Unmarshal
// accepts null for many fields, which is not sufficient for this specification.
func Object(data []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, fmt.Errorf("expected JSON object")
	}
	return fields, nil
}

func DecodeField(data json.RawMessage, dest any) error {
	if string(data) == "null" {
		return fmt.Errorf("null is not allowed")
	}
	return json.Unmarshal(data, dest)
}

func SortedKeys[T any](m map[string]T) []string {
	return slices.Sorted(maps.Keys(m))
}
