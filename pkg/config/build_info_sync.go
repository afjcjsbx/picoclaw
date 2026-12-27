package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"

	"github.com/afjcjsbx/picoclaw/pkg/fileutil"
)

// SyncBuildInfo refreshes the top-level build_info block in an existing config
// file from the running binary, without rewriting the rest of the file. It is
// meant for core-binary startup paths so upgrading the binary refreshes the
// persisted metadata even when the user never edits or re-saves the config.
func SyncBuildInfo(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return syncPersistedBuildInfo(path, data)
}

// syncPersistedBuildInfo updates only the top-level build_info block in a
// config file when it differs from the running binary. The rest of the file is
// preserved verbatim so loading a config does not persist env overrides or
// other runtime-only transformations.
func syncPersistedBuildInfo(path string, data []byte) error {
	current := CurrentBuildInfo()

	var existing struct {
		BuildInfo *BuildInfo `json:"build_info"`
	}
	if err := json.Unmarshal(data, &existing); err == nil &&
		existing.BuildInfo != nil &&
		*existing.BuildInfo == current {
		return nil
	}

	updated, err := replaceTopLevelJSONField(data, "build_info", current)
	if err != nil {
		return err
	}
	return fileutil.WriteFileAtomic(path, updated, 0o600)
}

func replaceTopLevelJSONField(data []byte, key string, value any) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(data))

	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, fmt.Errorf("config root is not a JSON object")
	}

	var (
		found     bool
		valueFrom int64
		valueTo   int64
		keyIndent = "  "
	)

	for dec.More() {
		beforeKey := dec.InputOffset()
		tok, err = dec.Token()
		if err != nil {
			return nil, err
		}
		name, ok := tok.(string)
		if !ok {
			return nil, fmt.Errorf("expected object key")
		}
		afterKey := dec.InputOffset()

		colon := int64(bytes.IndexByte(data[afterKey:], ':'))
		if colon < 0 {
			return nil, fmt.Errorf("expected colon after field %q", name)
		}
		colon += afterKey
		valueStart := colon + 1
		for valueStart < int64(len(data)) && isJSONSpace(data[valueStart]) {
			valueStart++
		}

		var raw json.RawMessage
		if decodeErr := dec.Decode(&raw); decodeErr != nil {
			return nil, decodeErr
		}
		valueEnd := dec.InputOffset()

		if name == key {
			found = true
			valueFrom = valueStart
			valueTo = valueEnd

			keyStart := beforeKey
			if idx := bytes.IndexByte(data[beforeKey:afterKey], '"'); idx >= 0 {
				keyStart = beforeKey + int64(idx)
			}
			lineStart := int64(bytes.LastIndexByte(data[:keyStart], '\n')) + 1
			if indent := leadingJSONIndent(data[lineStart:keyStart]); indent != "" {
				keyIndent = indent
			}
			break
		}
	}

	if found {
		formatted, marshalErr := json.MarshalIndent(value, keyIndent, "  ")
		if marshalErr != nil {
			return nil, marshalErr
		}
		out := make([]byte, 0, len(data)+len(formatted))
		out = append(out, data[:valueFrom]...)
		out = append(out, formatted...)
		out = append(out, data[valueTo:]...)
		return out, nil
	}

	closeIdx := bytes.LastIndexByte(data, '}')
	if closeIdx < 0 {
		return nil, fmt.Errorf("config object is not closed")
	}

	lineStart := bytes.LastIndexByte(data[:closeIdx], '\n') + 1
	closeIndent := leadingJSONIndent(data[lineStart:closeIdx])
	keyIndent = closeIndent + "  "

	lastValue := closeIdx - 1
	for lastValue >= 0 && isJSONSpace(data[lastValue]) {
		lastValue--
	}

	formatted, marshalErr := json.MarshalIndent(value, keyIndent, "  ")
	if marshalErr != nil {
		return nil, marshalErr
	}

	insertAt := lastValue + 1
	comma := ""
	if lastValue >= 0 && data[lastValue] != '{' {
		comma = ","
	}

	var out bytes.Buffer
	out.Grow(len(data) + len(formatted) + len(keyIndent) + 16)
	out.Write(data[:insertAt])
	out.WriteString(comma)
	out.WriteByte('\n')
	out.WriteString(keyIndent)
	out.WriteString(`"`)
	out.WriteString(key)
	out.WriteString(`": `)
	out.Write(formatted)
	out.Write(data[insertAt:])
	return out.Bytes(), nil
}

func isJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func leadingJSONIndent(data []byte) string {
	i := 0
	for i < len(data) && (data[i] == ' ' || data[i] == '\t') {
		i++
	}
	return string(data[:i])
}
