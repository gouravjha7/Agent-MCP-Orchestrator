package discovery

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"unicode/utf8"
)

// safeJSON rejects duplicate object members, invalid UTF-8, NUL strings and
// deeply nested documents before typed decoding or storing in PostgreSQL JSONB.
func safeJSON(raw []byte, target any) error {
	if len(raw) == 0 || !utf8.Valid(raw) {
		return failure("invalid_metadata")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := visitJSON(decoder, 0, ""); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return failure("invalid_metadata")
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return failure("invalid_metadata")
	}
	return nil
}

func visitJSON(decoder *json.Decoder, depth int, forbidden string) error {
	if depth > 64 {
		return failure("invalid_metadata")
	}
	token, err := decoder.Token()
	if err != nil {
		return failure("invalid_metadata")
	}
	if text, ok := token.(string); ok && (strings.ContainsRune(text, 0) || (forbidden != "" && strings.Contains(text, forbidden))) {
		return failure("invalid_metadata")
	}
	separator, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch separator {
	case '{':
		seen := make(map[string]bool)
		for decoder.More() {
			key, err := decoder.Token()
			text, ok := key.(string)
			if err != nil || !ok || seen[text] || strings.ContainsRune(text, 0) || (forbidden != "" && strings.Contains(text, forbidden)) {
				return failure("invalid_metadata")
			}
			seen[text] = true
			if err := visitJSON(decoder, depth+1, forbidden); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim('}') {
			return failure("invalid_metadata")
		}
	case '[':
		for decoder.More() {
			if err := visitJSON(decoder, depth+1, forbidden); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim(']') {
			return failure("invalid_metadata")
		}
	default:
		return failure("invalid_metadata")
	}
	return nil
}

func containsString(raw []byte, forbidden string) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	return visitJSON(decoder, 0, forbidden) != nil
}

func canonicalJSON(raw json.RawMessage, required bool, object bool) (json.RawMessage, error) {
	if len(raw) == 0 {
		if required {
			return nil, failure("invalid_metadata")
		}
		return nil, nil
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, failure("invalid_metadata")
	}
	if object {
		if _, ok := value.(map[string]any); !ok {
			return nil, failure("invalid_metadata")
		}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, failure("invalid_metadata")
	}
	return encoded, nil
}

func validText(value string, minimum, maximum int) bool {
	return len(strings.TrimSpace(value)) >= minimum && len(value) <= maximum && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

func validStrings(values []string, minimum, maximum, textLimit int) bool {
	if len(values) < minimum || len(values) > maximum {
		return false
	}
	for _, value := range values {
		if !validText(value, 1, textLimit) {
			return false
		}
	}
	return true
}
