package trigger

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"agent-wake/internal/wake/config"
)

// MaxPayloadBytes bounds both script output and webhook delivery bodies.
const MaxPayloadBytes = 64 << 10

// ParsePayload reads the shared script and webhook delivery format.
func ParsePayload(raw []byte) (string, json.RawMessage, error) {
	var id string
	var data json.RawMessage
	if !utf8.Valid(raw) || len(raw) > MaxPayloadBytes {
		return "", nil, fmt.Errorf("trigger must be UTF-8 JSON of at most 64 KiB")
	}
	if err := config.DecodeObject(raw, map[string]any{"source_id": &id, "context": &data}); err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(id) == "" || strings.ContainsRune(id, 0) {
		return "", nil, fmt.Errorf("source_id must be a nonempty string without NUL")
	}
	if len(data) > 0 && bytes.TrimSpace(data)[0] != '{' {
		return "", nil, fmt.Errorf("context must be a JSON object")
	}
	return id, data, nil
}
