package ccotel

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"maps"
	"slices"
	"unicode/utf16"

	"github.com/tmc/cc"
	"github.com/tmc/cc/internal/otelitem"
)

// A replay request is the producer's storage format. keep and tail describe
// an edit against the named base, which need not be the previous request.
// The exported call always records the complete ordered input.
type replayRequest struct {
	ID           string
	Base         string
	Keep         int
	Tail         []string
	Params       struct{ Model string }
	CacheControl []struct {
		Path  []any
		Value json.RawMessage
	}
	Cut      json.RawMessage
	entry    int
	hashes   []string
	recorded bool
}

type replays struct {
	requests map[int]*replayRequest
	byID     map[string]*replayRequest
	blobs    map[string]json.RawMessage
	rawBlob  map[string]bool
	refs     map[int]string // response entry to replay request ID
	changed  map[int]bool
}

func readReplays(entries []cc.Entry, raw map[int]json.RawMessage) (*replays, error) {
	r := &replays{
		requests: make(map[int]*replayRequest), byID: make(map[string]*replayRequest),
		rawBlob: make(map[string]bool), blobs: make(map[string]json.RawMessage), refs: make(map[int]string), changed: make(map[int]bool),
	}
	wanted := make(map[string]bool)
	for i, e := range entries {
		switch e.Type {
		case "api-request-blob":
			if e.Hash == "" || e.Message == nil {
				continue
			}
			var row struct{ Message json.RawMessage }
			if line := raw[i]; line != nil {
				if err := json.Unmarshal(line, &row); err != nil {
					return nil, fmt.Errorf("blob entry %d: %w", i, err)
				}
				r.rawBlob[e.Hash] = true
			} else if r.rawBlob[e.Hash] {
				continue // Already have the full native message.
			} else {
				var err error
				row.Message, err = json.Marshal(e.Message)
				if err != nil {
					return nil, fmt.Errorf("blob entry %d: %w", i, err)
				}
			}
			r.blobs[e.Hash] = row.Message
		case "assistant":
			if len(raw[i]) == 0 {
				continue
			}
			var row struct {
				RequestRef         string
				RequestNotRecorded string
				RequestHookChanged *struct{ Record string }
			}
			if err := json.Unmarshal(raw[i], &row); err != nil {
				return nil, fmt.Errorf("assistant entry %d: %w", i, err)
			}
			r.refs[i] = row.RequestRef
			if row.RequestHookChanged != nil {
				r.refs[i] = row.RequestHookChanged.Record
				r.changed[i] = true
			}
			if row.RequestNotRecorded != "" {
				r.changed[i] = true
			}
		case "api-request":
			q := &replayRequest{entry: i, Tail: e.Tail}
			if line := raw[i]; line != nil {
				if err := json.Unmarshal(line, q); err != nil {
					return nil, fmt.Errorf("request entry %d: %w", i, err)
				}
				q.recorded = q.Tail != nil
			}
			if q.Keep == 0 {
				q.hashes = q.Tail
			} else if base := r.byID[q.Base]; base != nil && base.recorded && q.Keep > 0 && q.Keep <= len(base.hashes) {
				q.hashes = append(base.hashes[:q.Keep:q.Keep], q.Tail...)
			} else {
				q.recorded = false
			}
			for _, h := range q.Tail {
				wanted[h] = true
			}
			r.requests[i] = q
			if q.ID != "" {
				if _, ok := r.byID[q.ID]; ok {
					return nil, fmt.Errorf("duplicate replay request at entry %d", i)
				}
				r.byID[q.ID] = q
			}
		}
	}
	for h := range r.blobs {
		delete(wanted, h)
	}
	if len(wanted) > 0 {
		for h, msg := range transcriptBlobs(entries, wanted) {
			r.blobs[h] = msg
		}
	}
	return r, nil
}

// input returns nil if the full reference list cannot be resolved. Even a
// complete list is exact only when every blob retained its native shape.
func (r *replays) input(q *replayRequest) ([]json.RawMessage, bool) {
	if !q.recorded {
		return nil, false
	}
	if len(q.Cut) > 0 && string(q.Cut) != "null" || q.hashes == nil && q.Keep != 0 {
		return nil, false
	}
	messages := make([]json.RawMessage, len(q.hashes))
	exact := true
	for i, hash := range q.hashes {
		messages[i] = r.blobs[hash]
		exact = exact && r.rawBlob[hash]
		if len(messages[i]) == 0 {
			return nil, false
		}
	}
	// cache_control is recorded out of line because it can move between
	// calls without changing the producer's message hash.
	for _, cc := range q.CacheControl {
		p := cc.Path
		if len(p) == 0 {
			return nil, false
		}
		if p[0] != "messages" {
			continue
		}
		if len(p) < 2 {
			return nil, false
		}
		i, ok := pathIndex(p[1], len(messages))
		if !ok {
			return nil, false
		}
		msg, err := otelitem.ParseJSON(messages[i])
		if err != nil {
			return nil, false
		}
		node := msg
		for _, key := range p[2:] {
			switch a := node.(type) {
			case []any:
				j, ok := pathIndex(key, len(a))
				if !ok {
					return nil, false
				}
				node = a[j]
			case map[string]any:
				s, ok := key.(string)
				if !ok {
					return nil, false
				}
				node = a[s]
			default:
				return nil, false
			}
		}
		obj, ok := node.(map[string]any)
		if !ok {
			return nil, false
		}
		obj["cache_control"] = cc.Value
		messages[i], err = json.Marshal(msg)
		if err != nil {
			return nil, false
		}
	}
	return messages, exact
}

func pathIndex(value any, n int) (int, bool) {
	f, ok := value.(float64) // decoded small integer cache-control path component
	if !ok || f < 0 || f >= float64(n) || f != float64(int(f)) {
		return 0, false
	}
	return int(f), true
}

// transcriptBlobs recovers messages Claude Code omitted from its replay
// dictionary because they were already present in the transcript. Try each
// prefix of a run, and materialize it only if a request names its native hash.
func transcriptBlobs(entries []cc.Entry, wanted map[string]bool) map[string]json.RawMessage {
	found := make(map[string]json.RawMessage)
	var prefix []byte
	var role, id string
	h := sha256.New()
	for _, e := range entries {
		if len(found) == len(wanted) {
			break
		}
		if e.Type == "system" && e.Subtype == "compact_boundary" {
			role = ""
		}
		if e.Type != "user" && e.Type != "assistant" {
			continue
		}
		m := e.Message
		var content any
		if m == nil || m.Role == "" || json.Unmarshal(m.Content, &content) != nil || content == nil {
			role = ""
			continue
		}
		if role != m.Role || (role != "user" && (m.ID == "" || m.ID != id)) {
			role, id = m.Role, m.ID
			prefix = append(prefix[:0], `{"content":[`...)
			h.Reset()
			h.Write(prefix)
		}
		blocks, ok := content.([]any)
		if !ok {
			if s, ok := content.(string); ok {
				content = map[string]any{"type": "text", "text": s}
			}
			blocks = []any{content}
		}
		start := len(prefix)
		for _, block := range blocks {
			if len(prefix) > len(`{"content":[`) {
				prefix = append(prefix, ',')
			}
			prefix = appendNativeJSON(prefix, block)
		}
		h.Write(prefix[start:])
		end := len(prefix)
		prefix = append(prefix, `],"role":`...)
		prefix = appendNativeString(prefix, role)
		prefix = append(prefix, '}')

		var sum []byte
		if c, ok := h.(hash.Cloner); ok {
			if hc, err := c.Clone(); err == nil {
				hc.Write(prefix[end:])
				sum = hc.Sum(nil)
			}
		}
		if sum == nil { // Some FIPS configurations do not support Clone.
			s := sha256.Sum256(prefix)
			sum = s[:]
		}
		digest := hex.EncodeToString(sum)
		if wanted[digest] && found[digest] == nil {
			found[digest] = bytes.Clone(prefix)
		}
		prefix = prefix[:end]
	}
	return found
}

// appendNativeJSON follows the Claude replay hash convention. Object keys
// are ordered by UTF-16 code units and cache_control is stored separately.
func appendNativeJSON(dst []byte, v any) []byte {
	switch v := v.(type) {
	case map[string]any:
		keys := slices.Collect(maps.Keys(v))
		slices.SortFunc(keys, func(a, b string) int {
			return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b)))
		})
		dst = append(dst, '{')
		for _, key := range keys {
			if key == "cache_control" {
				continue
			}
			if dst[len(dst)-1] != '{' {
				dst = append(dst, ',')
			}
			dst = appendNativeString(dst, key)
			dst = append(dst, ':')
			dst = appendNativeJSON(dst, v[key])
		}
		return append(dst, '}')
	case []any:
		dst = append(dst, '[')
		for i, x := range v {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = appendNativeJSON(dst, x)
		}
		return append(dst, ']')
	case string:
		return appendNativeString(dst, v)
	case float64:
		if v == 0 {
			return append(dst, '0')
		}
	}
	b, _ := json.Marshal(v) // nil, bool or finite float64 from json.Unmarshal
	return append(dst, b...)
}

// appendNativeString uses JSON.stringify escaping, including literal U+2028
// and U+2029, HTML characters and slashes.
func appendNativeString(dst []byte, s string) []byte {
	const digits = "0123456789abcdef"
	dst = append(dst, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '"', '\\':
			dst = append(dst, '\\', c)
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\f':
			dst = append(dst, '\\', 'f')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		default:
			if c < ' ' {
				dst = append(dst, '\\', 'u', '0', '0', digits[c>>4], digits[c&15])
			} else {
				dst = append(dst, c)
			}
		}
	}
	return append(dst, '"')
}
