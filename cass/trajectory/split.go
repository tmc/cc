package trajectory

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// A Ref places an item in a call's input or output.
type Ref struct {
	Hash string `json:"hash"`
	Kind Kind   `json:"kind"`

	// Path is the item's location in the body, with "/" separators:
	// "system", "system/0", "tools/3", "messages/5" (a whole message),
	// "messages/5/content" (string content), "messages/5/content/1",
	// or, in a response, "content/0" and "events/0" (a stream event that
	// carries no content block, such as an error). The empty path is the
	// request's remaining top-level fields, or a body that was not split.
	Path string `json:"path"`

	Role  string          `json:"role,omitempty"`  // message role, for message content
	Cache json.RawMessage `json:"cache,omitempty"` // canonical cache_control removed from the item, or nil
}

// A Call is one Messages API call: what it was given and what it produced.
type Call struct {
	ID            string    `json:"id"`             // see [Call.Key]
	APIRequestID  string    `json:"api_request_id"` // cass.APIRequest.ID of the same call
	SessionID     string    `json:"session_id"`
	RequestID     string    `json:"request_id"`
	Time          time.Time `json:"time"`
	Model         string    `json:"model"`
	Purpose       string    `json:"purpose"`
	RequestBytes  int       `json:"request_bytes"`
	ResponseBytes int       `json:"response_bytes"`

	Input  []Ref `json:"input,omitempty"`
	Output []Ref `json:"output,omitempty"`
}

// Key returns an identifier for c derived from its API request ID and its
// input and output lists. The same capture always yields the same key.
func (c *Call) Key() string {
	var b strings.Builder
	b.WriteString(c.APIRequestID)
	for side, refs := range [][]Ref{c.Input, c.Output} {
		fmt.Fprintf(&b, "\n%d", side)
		for _, r := range refs {
			fmt.Fprintf(&b, "\n%s\t%s\t%s\t%s", r.Hash, r.Path, r.Role, r.Cache)
		}
	}
	return Hash([]byte(b.String()))[:32]
}

// Split splits a Messages API request body and its response body into
// items. The response may be a server-sent event stream, a JSON message, or
// empty. A missing tool input stop leaves an incomplete_tool_input event.
// Items are returned once each, in first-use order.
func Split(request, response []byte) (Call, []Item, error) {
	var s splitter
	if err := s.request(request); err != nil {
		return Call{}, nil, err
	}
	in := s.refs
	s.refs = nil
	if err := s.response(response); err != nil {
		return Call{}, nil, err
	}
	c := Call{
		RequestBytes:  len(request),
		ResponseBytes: len(response),
		Input:         in,
		Output:        s.refs,
	}
	return c, s.items, nil
}

type splitter struct {
	refs  []Ref
	items []Item
	seen  map[string]bool
}

// add records v at path, moving a cache_control marker onto the reference
// when strip is set.
func (s *splitter) add(kind Kind, v any, path, role string, strip bool) error {
	var cache []byte
	if m, ok := v.(map[string]any); ok && strip {
		if cc, ok := m["cache_control"]; ok {
			c, err := encode(cc)
			if err != nil {
				return err
			}
			cache = c
			m = cloneMap(m)
			delete(m, "cache_control")
			v = m
		}
	}
	body, err := encode(v)
	if err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	h := Hash(body)
	if s.seen == nil {
		s.seen = make(map[string]bool)
	}
	if !s.seen[h] {
		s.seen[h] = true
		s.items = append(s.items, Item{Hash: h, Kind: kind, Body: body})
	}
	s.refs = append(s.refs, Ref{Hash: h, Kind: kind, Path: path, Role: role, Cache: cache})
	return nil
}

func (s *splitter) request(body []byte) error {
	v, err := decode(body)
	if err != nil {
		return fmt.Errorf("request: %w", err)
	}
	top, ok := v.(map[string]any)
	if !ok {
		return s.add(Other, v, "", "", false)
	}
	rest := cloneMap(top)
	switch top["system"].(type) {
	case string:
		rest["system"] = nil
	case []any:
		rest["system"] = []any{}
	}
	if _, ok := top["tools"].([]any); ok {
		rest["tools"] = []any{}
	}
	if _, ok := top["messages"].([]any); ok {
		rest["messages"] = []any{}
	}
	if err := s.add(Other, rest, "", "", false); err != nil {
		return err
	}

	switch sys := top["system"].(type) {
	case string:
		if err := s.add(System, sys, "system", "", false); err != nil {
			return err
		}
	case []any:
		for i, b := range sys {
			if err := s.add(System, b, "system/"+strconv.Itoa(i), "", true); err != nil {
				return err
			}
		}
	}
	if tools, ok := top["tools"].([]any); ok {
		for i, t := range tools {
			if err := s.add(ToolDef, t, "tools/"+strconv.Itoa(i), "", true); err != nil {
				return err
			}
		}
	}
	if msgs, ok := top["messages"].([]any); ok {
		for i, m := range msgs {
			if err := s.message(i, m); err != nil {
				return err
			}
		}
	}
	return nil
}

// message splits a {role, content} message into its content blocks. Any
// other shape is kept whole.
func (s *splitter) message(i int, v any) error {
	path := "messages/" + strconv.Itoa(i)
	m, ok := v.(map[string]any)
	if !ok {
		return s.add(Other, v, path, "", false)
	}
	role, ok := m["role"].(string)
	plain := ok && len(m) == 2
	if _, ok := m["content"]; !ok {
		plain = false
	}
	if !plain {
		return s.add(Message, v, path, role, false)
	}
	switch content := m["content"].(type) {
	case string:
		return s.add(Message, content, path+"/content", role, false)
	case []any:
		if len(content) == 0 {
			break
		}
		for j, b := range content {
			if err := s.add(blockKind(b), b, path+"/content/"+strconv.Itoa(j), role, true); err != nil {
				return err
			}
		}
		return nil
	}
	return s.add(Message, v, path, role, false)
}

func blockKind(v any) Kind {
	m, ok := v.(map[string]any)
	if !ok {
		return Other
	}
	t, _ := m["type"].(string)
	switch {
	case t == "tool_use" || t == "server_tool_use" || t == "mcp_tool_use":
		return ToolUse
	case t == "tool_result" || strings.HasSuffix(t, "_tool_result"):
		return ToolResult
	case t == "text" || t == "image" || t == "document" || t == "thinking" || t == "redacted_thinking":
		return Message
	}
	return Other
}

func (s *splitter) response(body []byte) error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '{' {
		v, err := decode(trimmed)
		if err != nil {
			return s.add(Other, string(body), "", "", false)
		}
		if m, ok := v.(map[string]any); ok {
			if content, ok := m["content"].([]any); ok && m["type"] == "message" {
				for i, b := range content {
					if err := s.add(blockKind(b), b, "content/"+strconv.Itoa(i), "assistant", false); err != nil {
						return err
					}
				}
				return nil
			}
		}
		return s.add(Other, v, "", "", false)
	}
	blocks, rest, err := assemble(body)
	if err != nil || (len(blocks) == 0 && len(rest) == 0) {
		return s.add(Other, string(body), "", "", false)
	}
	for i, b := range blocks {
		if err := s.add(blockKind(b), b, "content/"+strconv.Itoa(i), "assistant", false); err != nil {
			return err
		}
	}
	for i, ev := range rest {
		if err := s.add(Other, ev, "events/"+strconv.Itoa(i), "", false); err != nil {
			return err
		}
	}
	return nil
}

// assemble rebuilds the content blocks of a streamed response. It returns
// error events, and any events with content it does not understand, as rest.
func assemble(body []byte) (blocks []any, rest []any, err error) {
	byIndex := make(map[int]map[string]any)
	var order []int
	partial := make(map[int]*strings.Builder)
	flush := func(idx int) {
		if p := partial[idx]; p != nil && byIndex[idx] != nil {
			if in, err := decode([]byte(p.String())); err == nil {
				byIndex[idx]["input"] = in
			} else {
				byIndex[idx]["input"] = p.String()
			}
			delete(partial, idx)
		}
	}
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 64*1024), len(body)+1)
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		v, err := decode([]byte(strings.TrimSpace(line)))
		if err != nil {
			continue
		}
		ev, ok := v.(map[string]any)
		if !ok {
			continue
		}
		idx := -1
		if n, ok := ev["index"].(json.Number); ok {
			if i, err := strconv.Atoi(n.String()); err == nil {
				idx = i
			}
		}
		switch ev["type"] {
		case "content_block_start":
			cb, ok := ev["content_block"].(map[string]any)
			if !ok || idx < 0 {
				rest = append(rest, ev)
				continue
			}
			if _, dup := byIndex[idx]; !dup {
				order = append(order, idx)
			}
			byIndex[idx] = cb
		case "content_block_delta":
			cb := byIndex[idx]
			d, ok := ev["delta"].(map[string]any)
			if cb == nil || !ok {
				rest = append(rest, ev)
				continue
			}
			switch d["type"] {
			case "text_delta":
				cb["text"] = str(cb["text"]) + str(d["text"])
			case "thinking_delta":
				cb["thinking"] = str(cb["thinking"]) + str(d["thinking"])
			case "signature_delta":
				cb["signature"] = str(cb["signature"]) + str(d["signature"])
			case "input_json_delta":
				if partial[idx] == nil {
					partial[idx] = new(strings.Builder)
				}
				partial[idx].WriteString(str(d["partial_json"]))
			case "citations_delta":
				list, _ := cb["citations"].([]any)
				cb["citations"] = append(list, d["citation"])
			default:
				rest = append(rest, ev)
			}
		case "content_block_stop":
			flush(idx)
		case "error":
			rest = append(rest, ev)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, nil, err
	}
	for _, i := range order {
		if partial[i] != nil {
			// A capture can end after the last argument but before its stop.
			flush(i)
			rest = append(rest, map[string]any{"type": "incomplete_tool_input", "index": i})
		}
		blocks = append(blocks, byIndex[i])
	}
	return blocks, rest, nil
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func decode(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing data")
	}
	return v, nil
}

func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
