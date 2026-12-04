package ccstore

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Events derives the source and events of a stored trajectory from its records.
// The meta record comes first. A whole trace must have a user event and, except
// for chat sources, an assistant or tool-call event. A continuation can contain
// just the new records following its meta record.
//
// Timestamps keep their spelling when they use an ISO date with a four-digit
// year, optionally followed by a time and UTC offset, or an RFC 1123 date.
// Other timestamps yield a null event timestamp. Timestamps do not affect
// ContentHash.
func Events(records []json.RawMessage, continuation *Continuation) (string, []Event, error) {
	if len(records) == 0 {
		return "", nil, errors.New("missing meta record")
	}
	var source string
	events := make([]Event, 0, len(records)-1)
	toolNames := make(map[string]string)
	var user, assistant bool
	for i, raw := range records {
		r, err := readRecord(raw)
		if err != nil {
			return "", nil, fmt.Errorf("record %d: %w", i, err)
		}
		if i == 0 {
			if r.Role != "meta" {
				return "", nil, errors.New("first record must be the meta record")
			}
			if !scopeCoordinate(r.Source) || !scopeCoordinate(r.GitBranch) {
				return "", nil, errors.New("invalid source or git branch in meta record")
			}
			source = r.Source
			continue
		}
		e := Event{
			Index: len(events), Role: r.Role, Text: canonicalText(r.Content),
			Timestamp: eventTimestamp(r.Timestamp),
		}
		switch r.Role {
		case "meta":
			return "", nil, fmt.Errorf("record %d: unexpected meta record", i)
		case "user":
			user = true
		case "assistant":
			if len(r.ToolCalls) > 0 {
				assistant = true
				for _, c := range r.ToolCalls {
					toolNames[c.ID] = c.Name
					events = append(events, Event{
						Index: len(events), Role: "tool_call",
						Text: canonicalText(c.Name + " " + c.Args), Timestamp: e.Timestamp,
						ToolCallID: &c.ID, ToolName: &c.Name,
					})
				}
				continue
			}
			if r.Content == "" {
				continue
			}
			assistant = true
		case "tool":
			e.Role = "tool_result"
			e.ToolCallID = &r.ToolCallID
			if name, ok := toolNames[r.ToolCallID]; ok {
				e.ToolName = &name
			}
			e.OK, e.Size = r.OK, r.Size
		}
		events = append(events, e)
	}
	if continuation == nil {
		if !user {
			return "", nil, errors.New("trajectory has no user records")
		}
		if !assistant && !strings.HasPrefix(source, "chat:") {
			return "", nil, errors.New("trajectory has no assistant records")
		}
	}
	return source, events, nil
}

// eventRecord is the projection of a checked record that contributes to events.
type eventRecord struct {
	Role       string
	Source     string
	GitBranch  string `json:"git_branch"`
	Content    string
	Timestamp  string
	ToolCalls  []struct{ ID, Name, Args string } `json:"tool_calls"`
	ToolCallID string                            `json:"tool_call_id"`
	OK         *bool
	Size       *ToolResultSize
}

func readRecord(raw json.RawMessage) (eventRecord, error) {
	var r eventRecord
	raw, err := cleanRecord(raw)
	if err != nil {
		return r, err
	}
	if err := checkRecord(raw); err != nil {
		return r, err
	}
	err = json.Unmarshal(raw, &r)
	return r, err
}

// cleanRecord removes NUL from string values before storage, validation and
// hashing. Decode escapes so a literal backslash followed by u0000 survives.
func cleanRecord(raw json.RawMessage) (json.RawMessage, error) {
	if !bytes.Contains(raw, []byte(`\u0000`)) {
		return raw, nil
	}
	v, err := decodeValue(raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(stripNUL(v))
}

func stripNUL(v any) any {
	switch v := v.(type) {
	case string:
		return strings.ReplaceAll(v, "\x00", "")
	case []any:
		for i, x := range v {
			v[i] = stripNUL(x)
		}
	case map[string]any:
		for k, x := range v {
			v[k] = stripNUL(x)
		}
	}
	return v
}

func scopeCoordinate(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool {
		return r < 0x20 || r == 0x7f || r == 0x85 || r == '\u2028' || r == '\u2029'
	})
}

func canonicalText(text string) string {
	// Splitting on LF and stripping each line also removes the CR in CRLF.
	// Python's rstrip, used by the format, includes the ASCII separators.
	lines := strings.Split(text, "\n")
	for i, s := range lines {
		lines[i] = strings.TrimRightFunc(s, func(r rune) bool {
			return unicode.IsSpace(r) || 0x1c <= r && r <= 0x1f
		})
	}
	return strings.Join(lines, "\n")
}

// Date.parse accepts a partial date, lowercase T and Z, and an offset with
// or without a colon. The special time 24:00 means the end of the given day.
const (
	datePart = `[0-9]{4}(?:-(?:0[1-9]|1[0-2])(?:-(?:0[1-9]|[12][0-9]|3[01]))?)?`
	hourPart = `(?:[01][0-9]|2[0-3])`
	timePart = `(?:` + hourPart + `:[0-5][0-9](?::[0-5][0-9](?:\.[0-9]+)?)?|24:00(?::00(?:\.0+)?)?)`
	zonePart = `(?:[Zz]|[+-]` + hourPart + `:?[0-5][0-9])`
)

var eventISOTime = regexp.MustCompile(`^` + datePart + `(?:[Tt ]` + timePart + zonePart + `?)?$`)

func eventTimestamp(s string) *string {
	if eventISOTime.MatchString(s) {
		return &s
	}
	for _, layout := range [...]string{time.RFC1123, time.RFC1123Z} {
		if _, err := time.Parse(layout, s); err == nil {
			return &s
		}
	}
	return nil
}

// ContentHash returns the lowercase SHA-256 of the source and the events'
// roles and canonical texts, in order. For a continuation, its starting record
// index is part of the source prefix.
func ContentHash(source string, events []Event, continuation *Continuation) string {
	h := sha256.New()
	io.WriteString(h, source)
	if continuation != nil {
		io.WriteString(h, "@"+strconv.Itoa(continuation.FromRecord))
	}
	io.WriteString(h, "\n")
	for i, e := range events {
		if i > 0 {
			io.WriteString(h, "\x1e")
		}
		io.WriteString(h, e.Role)
		io.WriteString(h, "\x1f")
		io.WriteString(h, e.Text)
	}
	return hex.EncodeToString(h.Sum(nil))
}
