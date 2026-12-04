package otelread

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/tmc/cc/internal/ccmodel"
	"github.com/tmc/cc/internal/otelitem"
	"github.com/tmc/cc/internal/otlpwire"
)

// linkedEntries follows the transcript's ordered references. The projected
// spans need not cover every entry and may arrive out of transcript order.
func linkedEntries(session *Session, spans []record, items *otelitem.Store) ([]ccmodel.Entry, error) {
	if items == nil {
		return nil, errors.New("linked export requires an item stream")
	}
	id := session.ID
	var manifest []string
	versioned := false
	for _, r := range spans {
		for _, kv := range r.resource {
			if kv.Key == "cc.entry.version" {
				if v, ok := kv.Value.Value().(int64); !ok || v != 1 {
					return nil, errors.New("unsupported cc.entry.version")
				}
				versioned = true
			}
		}
		for _, kv := range r.span.Attributes {
			switch kv.Key {
			case "cc.entry.export":
				if session.exportID != "" {
					return nil, errors.New("duplicate cc.entry.export")
				}
				session.exportID = str(kv.Value.Value())
				if session.exportID == "" {
					return nil, errors.New("invalid cc.entry.export")
				}
				continue
			case "cc.entry.order":
				values, ok := kv.Value.Value().([]any)
				if !ok || session.positions != nil {
					return nil, errors.New("invalid cc.entry.order")
				}
				session.positions = make([]int, len(values))
				for i, v := range values {
					n, ok := v.(int64)
					if !ok || n < 0 || int64(int(n)) != n {
						return nil, fmt.Errorf("invalid cc.entry.order at index %d", i)
					}
					session.positions[i] = int(n)
				}
				continue
			case "cc.entry.items":
			default:
				continue
			}
			if manifest != nil {
				return nil, fmt.Errorf("session %q has multiple cc.entry.items lists", id)
			}
			var err error
			manifest, err = itemRefs(kv.Value.Value())
			if err != nil {
				return nil, fmt.Errorf("cc.entry.items: %w", err)
			}
		}
	}
	if (session.exportID == "") != (session.positions == nil) ||
		(session.positions != nil && len(session.positions) != len(manifest)) {
		return nil, errors.New("incomplete cc.entry.order")
	}
	if manifest == nil {
		if versioned {
			return nil, errors.New("missing cc.entry.items")
		}
		return projectLinked(id, spans, items)
	}
	entries := make([]ccmodel.Entry, len(manifest))
	for i, hash := range manifest {
		e, err := items.Entry(hash)
		if err != nil {
			return nil, fmt.Errorf("session %q entry %d: %w", id, i, err)
		}
		if e.SessionID != "" && e.SessionID != id {
			return nil, fmt.Errorf("session %q entry %d belongs to %q", id, i, e.SessionID)
		}
		entries[i] = e
	}
	return entries, nil
}

func itemRefs(v any) ([]string, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, errors.New("expected an array of item hashes")
	}
	refs := make([]string, len(list))
	for i, x := range list {
		h, ok := x.(string)
		if !ok || h == "" {
			return nil, fmt.Errorf("missing item hash at index %d", i)
		}
		refs[i] = h
	}
	return refs, nil
}

// Older cc exports retain the provider's message bodies and tool blocks but
// do not identify the original transcript rows. Expand the available content
// before applying the same projection used for inline spans.
func projectLinked(id string, spans []record, items *otelitem.Store) ([]ccmodel.Entry, error) {
	rows := slices.Clone(spans)
	// A later request can contain a revised tool result. Select the original
	// result for the tool span independent of NDJSON and map iteration order.
	slices.SortFunc(rows, func(a, b record) int {
		return cmp.Or(cmp.Compare(a.span.EndTimeUnixNano, b.span.EndTimeUnixNano),
			cmp.Compare(a.span.TraceID, b.span.TraceID), cmp.Compare(a.span.SpanID, b.span.SpanID))
	})
	results := make(map[spanKey]json.RawMessage)
	for i := range rows {
		r := &rows[i]
		s := &r.span
		a := spanAttrs(*s)
		s.Attributes = slices.Clip(s.Attributes)
		if hash, ok := a["cc.item.hash"]; ok {
			it, ok := items.Lookup(str(hash))
			if !ok {
				return nil, fmt.Errorf("span %s: missing cc.item.hash", s.SpanID)
			}
			var block struct {
				Input, Arguments, Content, Response json.RawMessage
			}
			if err := json.Unmarshal(it.Content, &block); err != nil {
				return nil, err
			}
			switch {
			case it.Type == "tool_call" && a["gen_ai.operation.name"] == "execute_tool":
				args := block.Input
				if args == nil {
					args = block.Arguments
				}
				if args != nil {
					s.Attributes = append(s.Attributes, otlpwire.Attr("gen_ai.tool.call.arguments", args))
				}
			case it.Type == "tool_result" && s.Name == "tool_result":
				result := block.Content
				if result == nil {
					result = block.Response
				}
				for _, l := range s.Links {
					k := spanKey{l.TraceID, l.SpanID}
					if results[k] == nil {
						results[k] = result
					}
				}
			default:
				return nil, fmt.Errorf("span %s: wrong cc.item.hash type %q", s.SpanID, it.Type)
			}
		}
		if a["gen_ai.operation.name"] == "chat" {
			for _, side := range []string{"input", "output"} {
				name := "cc." + side + ".items"
				refs, err := itemRefs(a[name])
				if err != nil {
					return nil, fmt.Errorf("span %s %s: %w", s.SpanID, name, err)
				}
				raw, err := items.Rebuild(refs)
				if err != nil {
					return nil, fmt.Errorf("span %s %s: %w", s.SpanID, name, err)
				}
				messages, err := otelitem.GenAIMessages(raw, "", "")
				if err != nil {
					return nil, err
				}
				s.Attributes = append(s.Attributes, otlpwire.Attr("gen_ai."+side+".messages", messages))
			}
		}
	}
	for i := range rows {
		s := &rows[i].span
		if result := results[spanKey{s.TraceID, s.SpanID}]; result != nil {
			s.Attributes = append(s.Attributes, otlpwire.Attr("gen_ai.tool.call.result", result))
		}
	}
	return project(id, rows, "")
}

// Entries returns all entries, retaining the input order across conversations
// that were exported together. Independent sessions appear in session ID order.
func (d *Decoder) Entries() ([]ccmodel.Entry, error) {
	sessions, err := d.Sessions()
	if err != nil {
		return nil, err
	}
	if len(sessions) == 1 && sessions[0].exportID == "" {
		return sessions[0].Entries, nil
	}
	// A Codex sidecar can have its own session ID. Its entries can be
	// interleaved with the parent's, even if all timestamps are the same.
	sizes := make(map[string]int)
	for _, s := range sessions {
		if s.exportID != "" {
			sizes[s.exportID] += len(s.Entries)
		}
	}
	var entries []ccmodel.Entry
	offsets := make(map[string]int)
	occupied := make(map[string][]bool)
	for _, s := range sessions {
		if s.exportID == "" {
			entries = append(entries, s.Entries...)
			continue
		}
		n := sizes[s.exportID]
		off, seen := offsets[s.exportID]
		if !seen {
			off = len(entries)
			offsets[s.exportID] = off
			occupied[s.exportID] = make([]bool, n)
			entries = append(entries, make([]ccmodel.Entry, n)...)
		}
		for i, pos := range s.positions {
			if pos >= n || occupied[s.exportID][pos] {
				return nil, fmt.Errorf("export %q: invalid or duplicate entry position %d", s.exportID, pos)
			}
			occupied[s.exportID][pos] = true
			entries[off+pos] = s.Entries[i]
		}
	}
	return entries, nil
}
