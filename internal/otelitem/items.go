// Package otelitem reads and writes the content-addressed dictionary in a linked cc export.
package otelitem

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tmc/cc/internal/ccmodel"
)

// An Item is a content-addressed record. Its hash is lowercase hex SHA-256 over a UTF-8 JSON object with
// fields role, type, content in that order. There is no whitespace or final
// newline. Inside content, object keys are sorted by UTF-8 bytes, arrays
// retain their order, and numbers retain their source spelling (including
// large integers and -0). Strings use encoding/json's default escapes,
// including HTML escapes, without Unicode normalization. Duplicate object
// keys, invalid UTF-8 and unpaired surrogate escapes are rejected.
//
// For a tool item, content is the entire original block. For a message,
// content is the original object minus role. Each element of its content
// array is wrapped in {"value": original} or, for a tool block, {"item":
// hash}. This distinguishes a literal that looks like a reference from an
// actual reference. String-valued content and other fields are unchanged.
// Entry items use role "cc" and type "entry". The content records the
// accounting harness and the entry JSON as a string to retain raw key order.
type Item struct {
	Hash    string          `json:"hash"`
	Role    string          `json:"role"`
	Type    string          `json:"type"`
	Content json.RawMessage `json:"content"`
}

// Store keeps records in first-use order (blocks before their message).
// The zero value is an empty dictionary.
type Store struct {
	records []Item
	index   map[string]int
	// Growing request snapshots often contain the same message bytes. Avoid
	// repeatedly parsing, canonicalizing and hashing their tool payloads.
	messages map[[sha256.Size]byte]string
}

// Lookup returns the item with the given hash, if present.
func (s *Store) Lookup(hash string) (Item, bool) {
	i, ok := s.index[hash]
	if !ok {
		return Item{}, false
	}
	return s.records[i], true
}

func (s *Store) add(it Item) string {
	if s.index == nil {
		s.index = make(map[string]int)
	}
	if _, ok := s.index[it.Hash]; !ok {
		s.index[it.Hash] = len(s.records)
		s.records = append(s.records, it)
	}
	return it.Hash
}

func newItem(role, typ string, value any) (Item, error) {
	content, err := json.Marshal(value)
	if err != nil {
		return Item{}, err
	}
	preimage, err := json.Marshal(struct {
		Role    string          `json:"role"`
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	}{role, typ, content})
	if err != nil {
		return Item{}, err
	}
	digest := sha256.Sum256(preimage)
	return Item{hex.EncodeToString(digest[:]), role, typ, content}, nil
}

type entryContent struct {
	Harness string `json:"harness"`
	JSON    string `json:"json"`
}

// InternEntry records the JSON encoding of e and its usage convention.
func (s *Store) InternEntry(e ccmodel.Entry) (string, error) {
	raw, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(raw) {
		return "", errors.New("invalid UTF-8 in entry JSON")
	}
	it, err := newItem("cc", "entry", entryContent{e.UsageHarness, string(raw)})
	if err != nil {
		return "", err
	}
	return s.add(it), nil
}

// Entry returns the transcript entry named by hash.
func (s *Store) Entry(hash string) (ccmodel.Entry, error) {
	it, ok := s.Lookup(hash)
	if !ok || it.Type != "entry" {
		return ccmodel.Entry{}, fmt.Errorf("missing entry item %q", hash)
	}
	var content entryContent
	if err := json.Unmarshal(it.Content, &content); err != nil {
		return ccmodel.Entry{}, err
	}
	var e ccmodel.Entry
	if err := json.Unmarshal([]byte(content.JSON), &e); err != nil {
		return ccmodel.Entry{}, fmt.Errorf("entry %s: %w", hash, err)
	}
	e.UsageHarness = content.Harness
	// MarshalJSON emits typed attachments in struct field order and
	// attachments with raw fields in sorted key order. Preserve the former
	// for entries constructed in Go, which have no original raw fields.
	if a := e.Attachment; a != nil {
		typed := *a
		typed.Raw = nil
		b, err := json.Marshal(typed)
		if err != nil {
			return ccmodel.Entry{}, err
		}
		if bytes.Equal(a.Raw, b) {
			a.Raw = nil
		}
	}
	return e, nil
}

func toolItemType(block any) string {
	obj, _ := block.(map[string]any)
	typ, _ := obj["type"].(string)
	switch {
	case typ == "tool_use", typ == "tool_call", typ == "server_tool_call", strings.HasSuffix(typ, "_tool_use"):
		return "tool_call"
	case typ == "tool_result", typ == "tool_call_response", strings.HasSuffix(typ, "_tool_result"):
		return "tool_result"
	}
	return ""
}

// InternBlock records a single tool call or tool result and returns its hash.
func (s *Store) InternBlock(role string, block json.RawMessage) (string, error) {
	value, err := ParseJSON(block)
	if err != nil {
		return "", err
	}
	typ := toolItemType(value)
	if typ == "" || role == "" {
		return "", errors.New("invalid tool item")
	}
	it, err := newItem(role, typ, value)
	if err != nil {
		return "", err
	}
	return s.add(it), nil
}

// Intern records provider messages and returns their hashes in order.
func (s *Store) Intern(messages []json.RawMessage) ([]string, error) {
	hashes := make([]string, 0, len(messages))
	for i, raw := range messages {
		key := sha256.Sum256(raw)
		hash, ok := s.messages[key]
		if !ok {
			var err error
			hash, err = s.internMessage(raw)
			if err != nil {
				return nil, fmt.Errorf("message %d: %w", i, err)
			}
			if s.messages == nil {
				s.messages = make(map[[sha256.Size]byte]string)
			}
			s.messages[key] = hash
		}
		hashes = append(hashes, hash)
	}
	return hashes, nil
}

func (s *Store) internMessage(raw json.RawMessage) (string, error) {
	value, err := ParseJSON(raw)
	if err != nil {
		return "", err
	}
	msg, _ := value.(map[string]any)
	role, _ := msg["role"].(string)
	if role == "" {
		return "", errors.New("missing message role")
	}
	delete(msg, "role")
	blocks, _ := msg["content"].([]any)
	for i, block := range blocks {
		if typ := toolItemType(block); typ != "" {
			it, err := newItem(role, typ, block)
			if err != nil {
				return "", err
			}
			blocks[i] = map[string]any{"item": s.add(it)}
		} else {
			blocks[i] = map[string]any{"value": block}
		}
	}
	it, err := newItem(role, "message", msg)
	if err != nil {
		return "", err
	}
	return s.add(it), nil
}

// Rebuild returns the provider messages referenced by hashes, in order.
func (s *Store) Rebuild(hashes []string) ([]json.RawMessage, error) {
	msgs := make([]json.RawMessage, 0, len(hashes))
	for _, hash := range hashes {
		it, ok := s.Lookup(hash)
		if !ok || it.Type != "message" {
			return nil, fmt.Errorf("missing message item %q", hash)
		}
		msg, err := s.expand(it)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(msg)
		if err != nil {
			return nil, err
		}
		msgs = append(msgs, raw)
	}
	return msgs, nil
}

func (s *Store) expand(it Item) (map[string]any, error) {
	// Item content was already validated by Intern or Read.
	dec := json.NewDecoder(bytes.NewReader(it.Content))
	dec.UseNumber()
	var msg map[string]any
	if err := dec.Decode(&msg); err != nil || msg == nil {
		return nil, errors.New("invalid message item content")
	}
	if _, ok := msg["role"]; ok {
		return nil, errors.New("redundant message item role")
	}
	msg["role"] = it.Role
	blocks, _ := msg["content"].([]any)
	for i, block := range blocks {
		wrapper, _ := block.(map[string]any)
		if len(wrapper) != 1 {
			return nil, errors.New("invalid message item block")
		}
		if v, ok := wrapper["value"]; ok {
			if toolItemType(v) != "" {
				return nil, errors.New("tool block requires an item reference")
			}
			blocks[i] = v
			continue
		}
		hash, _ := wrapper["item"].(string)
		child, ok := s.Lookup(hash)
		if !ok || (child.Type != "tool_call" && child.Type != "tool_result") || child.Role != it.Role {
			return nil, fmt.Errorf("invalid tool item reference %q", hash)
		}
		blocks[i] = child.Content
	}
	return msg, nil
}

// Limit both ends of the file format so every written item can be read back.
const maxItemBytes = 64 << 20

// Write writes one item per line.
func (s *Store) Write(w io.Writer) error {
	for _, it := range s.records {
		raw, err := json.Marshal(it)
		if err != nil {
			return err
		}
		if len(raw) > maxItemBytes {
			return fmt.Errorf("item %s exceeds %d bytes", it.Hash, maxItemBytes)
		}
		if _, err := w.Write(append(raw, '\n')); err != nil {
			return err
		}
	}
	return nil
}

// Read reads an item dictionary, checking hashes and message references.
func Read(r io.Reader) (*Store, error) {
	var s Store
	scan := bufio.NewScanner(r)
	scan.Buffer(nil, maxItemBytes+1)
	for line := 1; scan.Scan(); line++ {
		value, err := ParseJSON(scan.Bytes())
		if err != nil {
			return nil, fmt.Errorf("item line %d: %w", line, err)
		}
		record, _ := value.(map[string]any)
		hash, _ := record["hash"].(string)
		role, _ := record["role"].(string)
		typ, _ := record["type"].(string)
		content, ok := record["content"]
		if !ok || role == "" {
			return nil, fmt.Errorf("invalid item at line %d", line)
		}
		switch typ {
		case "entry":
			obj, _ := content.(map[string]any)
			raw, ok := obj["json"].(string)
			_, hasHarness := obj["harness"].(string)
			if !ok || !hasHarness || role != "cc" || !json.Valid([]byte(raw)) || !strings.HasPrefix(raw, "{") {
				return nil, fmt.Errorf("invalid entry item at line %d", line)
			}
		case "message":
			// expand checks the message after all its blocks have been read.
		default:
			if typ == "" || typ != toolItemType(content) {
				return nil, fmt.Errorf("invalid tool item at line %d", line)
			}
		}
		it, err := newItem(role, typ, content)
		if err != nil {
			return nil, fmt.Errorf("item line %d: %w", line, err)
		}
		if hash != it.Hash {
			return nil, fmt.Errorf("item hash mismatch at line %d", line)
		}
		if _, ok := s.Lookup(hash); ok {
			return nil, fmt.Errorf("duplicate item at line %d", line)
		}
		s.add(it)
	}
	if err := scan.Err(); err != nil {
		return nil, err
	}
	for _, it := range s.records {
		if it.Type == "message" {
			if _, err := s.expand(it); err != nil {
				return nil, fmt.Errorf("item %s: %w", it.Hash, err)
			}
		}
	}
	return &s, nil
}

// ParseJSON decodes an item value, retaining numeric spellings and rejecting
// ambiguous or invalid text. Token lets us detect duplicate keys
// before encoding/json's ordinary map decoder would discard them.
func ParseJSON(raw []byte) (any, error) {
	if !json.Valid(raw) || !utf8.Valid(raw) {
		return nil, errors.New("invalid item JSON")
	}
	if !validSurrogates(raw) {
		return nil, errors.New("unpaired surrogate in item JSON")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return itemValue(d)
}

func itemValue(d *json.Decoder) (any, error) {
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('{'):
		obj := make(map[string]any)
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return nil, err
			}
			name := key.(string) // ParseJSON validated object syntax.
			if _, ok := obj[name]; ok {
				return nil, errors.New("duplicate item object key")
			}
			obj[name], err = itemValue(d)
			if err != nil {
				return nil, err
			}
		}
		_, err := d.Token()
		return obj, err
	case json.Delim('['):
		a := []any{}
		for d.More() {
			v, err := itemValue(d)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		_, err := d.Token()
		return a, err
	}
	return t, nil
}

// raw is syntactically valid JSON. Each backslash begins a string escape.
func validSurrogates(raw []byte) bool {
	for {
		i := bytes.IndexByte(raw, '\\')
		if i < 0 {
			return true
		}
		escape := raw[i+1]
		raw = raw[i+2:]
		if escape != 'u' {
			continue
		}
		n, _ := strconv.ParseUint(string(raw[:4]), 16, 16)
		raw = raw[4:]
		if n < 0xd800 || n > 0xdfff {
			continue
		}
		if n >= 0xdc00 || len(raw) < 6 || raw[0] != '\\' || raw[1] != 'u' {
			return false
		}
		low, _ := strconv.ParseUint(string(raw[2:6]), 16, 16)
		if low < 0xdc00 || low > 0xdfff {
			return false
		}
		raw = raw[6:]
	}
}
