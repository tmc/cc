package trajectory

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Kind classifies an item.
type Kind string

const (
	System     Kind = "system"      // a system prompt block, or the whole system string
	ToolDef    Kind = "tool_def"    // one entry of the request's tools array
	Message    Kind = "message"     // a text, image, thinking or similar content block, or a whole message
	ToolUse    Kind = "tool_use"    // a tool_use or server_tool_use block
	ToolResult Kind = "tool_result" // a tool_result block, or a server tool's result block
	Other      Kind = "other"       // request parameters and anything not recognized
)

// An Item is one distinct piece of a call's input or output.
type Item struct {
	Hash string // lowercase hex SHA-256 of Body
	Kind Kind
	Body []byte // canonical JSON
}

// NewItem canonicalizes raw and returns it as an item of the given kind.
func NewItem(kind Kind, raw []byte) (Item, error) {
	body, err := Canonical(raw)
	if err != nil {
		return Item{}, err
	}
	return Item{Hash: Hash(body), Kind: kind, Body: body}, nil
}

// Hash returns the lowercase hex SHA-256 of b.
func Hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Canonical returns the canonical form of a JSON value, described in the
// package documentation.
func Canonical(raw []byte) ([]byte, error) {
	v, err := decode(raw)
	if err != nil {
		return nil, fmt.Errorf("canonical: %w", err)
	}
	return encode(v)
}

// encode marshals v without HTML escaping. Maps encode with sorted keys.
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// Text returns the string values of an item's body, one per line, for
// full-text search and previews. It skips opaque fields: signatures, base64
// data, and identifiers.
func Text(body []byte) string {
	v, err := decode(body)
	if err != nil {
		return ""
	}
	var parts []string
	var walk func(key string, v any)
	walk = func(key string, v any) {
		switch v := v.(type) {
		case string:
			switch key {
			case "signature", "data", "id", "tool_use_id", "type", "media_type":
				return
			}
			if v != "" {
				parts = append(parts, v)
			}
		case []any:
			for _, x := range v {
				walk(key, x)
			}
		case map[string]any:
			keys := make([]string, 0, len(v))
			for k := range v {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				walk(k, v[k])
			}
		}
	}
	walk("", v)
	return strings.Join(parts, "\n")
}
