// Package otelread imports OTLP/JSON GenAI traces and cc linked exports.
package otelread

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/tmc/cc/internal/ccmodel"
	"github.com/tmc/cc/internal/otelitem"
	"github.com/tmc/cc/internal/otlpwire"
)

// Session is one conversation, or one trace if the producer omitted a
// conversation ID. NativeID is empty in the latter case.
type Session struct {
	ID       string
	NativeID string
	// InputIDs are the keys reported by Add for the spans in this session.
	// An unlabelled child may arrive before its labelled parent.
	InputIDs  []string
	Entries   []ccmodel.Entry
	StartedAt time.Time
	EndedAt   time.Time
	exportID  string
	positions []int
}

type record struct {
	span     otlpwire.Span
	resource []otlpwire.KeyValue
}

type spanKey struct{ trace, span string }

// Decoder assembles sessions across OTLP batches. Its zero value is ready to use.
type Decoder struct {
	// InputTokens overrides the producer's input token convention for
	// projected spans. The empty string uses the producer convention.
	// Other valid values are "inclusive" and "exclusive".
	InputTokens string

	spans  map[spanKey]record
	items  *otelitem.Store
	linked bool
}

// Add reads OTLP/JSON requests or ResourceSpans records and returns the sorted
// IDs of conversations in r, including repeats. Re-delivery of a span is
// idempotent. An invalid stream leaves all previously added spans intact.
func (d *Decoder) Add(r io.Reader) ([]string, error) {
	in := &io.LimitedReader{R: r, N: otlpwire.MaxRequestBytes + 1}
	dec := json.NewDecoder(in)
	add := make(map[spanKey]record)
	ids := make(map[string]bool)
	linked := false
	for n := 1; ; n++ {
		start := dec.InputOffset()
		var raw json.RawMessage
		err := dec.Decode(&raw)
		if err != nil {
			if in.N == 0 {
				return nil, fmt.Errorf("record %d exceeds %d bytes", n, otlpwire.MaxRequestBytes)
			}
			if err == io.EOF {
				break
			}
			return nil, fmt.Errorf("record %d: %w", n, err)
		}
		// Give the decoder another document's budget, accounting for bytes
		// it already buffered from the next document.
		in.N += dec.InputOffset() - start
		resources, err := otlpwire.UnmarshalTraces(raw)
		if err != nil {
			return nil, fmt.Errorf("record %d: %w", n, err)
		}
		for _, rs := range resources {
			for _, scope := range rs.ScopeSpans {
				for _, s := range scope.Spans {
					s.TraceID = strings.ToLower(s.TraceID)
					s.SpanID = strings.ToLower(s.SpanID)
					s.ParentSpanID = strings.ToLower(s.ParentSpanID)
					rec := record{s, rs.Resource.Attributes}
					id, _ := rec.sessionID()
					ids[id] = true
					linked = linked || rec.isLinked()
					k := spanKey{s.TraceID, s.SpanID}
					prev, ok := d.spans[k]
					if !ok {
						prev, ok = add[k]
					}
					if ok {
						if !reflect.DeepEqual(prev, rec) {
							return nil, fmt.Errorf("record %d: conflicting copies of span %s/%s", n, k.trace, k.span)
						}
						continue
					}
					add[k] = rec
				}
			}
		}
	}
	if d.spans == nil {
		d.spans = add
	} else {
		maps.Copy(d.spans, add)
	}
	d.linked = d.linked || linked
	return slices.Sorted(maps.Keys(ids)), nil
}

func stringAttr(attrs []otlpwire.KeyValue, key string) string {
	for _, a := range attrs {
		if a.Key == key {
			s, _ := a.Value.Value().(string)
			return s
		}
	}
	return ""
}

func (r record) sessionID() (id, native string) {
	for _, key := range []string{"anthropic.session.id", "gen_ai.conversation.id", "session.id"} {
		for _, attrs := range [][]otlpwire.KeyValue{r.span.Attributes, r.resource} {
			if id := stringAttr(attrs, key); id != "" {
				return id, id
			}
		}
	}
	return r.span.TraceID, ""
}

func (r record) isLinked() bool {
	return stringAttr(r.resource, "cc.content.mode") == "linked"
}

// NeedsItems reports whether the decoder has received a linked export.
func (d *Decoder) NeedsItems() bool { return d.linked }

// SetItems supplies the content-addressed item dictionary for a linked export.
func (d *Decoder) SetItems(r io.Reader) error {
	items, err := otelitem.Read(r)
	if err == nil {
		d.items = items
	}
	return err
}

// Sessions returns the conversations sorted by ID with entries in transcript
// order. Spans from other instrumentation contribute no GenAI entries.
func (d *Decoder) Sessions() ([]Session, error) {
	switch d.InputTokens {
	case "", "inclusive", "exclusive":
	default:
		return nil, fmt.Errorf("unknown input token convention %q", d.InputTokens)
	}
	if d.linked && d.items == nil {
		return nil, fmt.Errorf("linked export requires an item stream")
	}
	// An agent can name a conversation once on its root. Resolve descendants
	// after reading all batches: a collector often writes children first.
	native := make(map[spanKey]string)
	children := make(map[spanKey][]spanKey)
	var queue []spanKey
	for k, r := range d.spans {
		if _, id := r.sessionID(); id != "" {
			native[k] = id
			queue = append(queue, k)
		} else if p := r.span.ParentSpanID; p != "" {
			parent := spanKey{k.trace, p}
			children[parent] = append(children[parent], k)
		}
	}
	for i := 0; i < len(queue); i++ {
		parent := queue[i]
		for _, child := range children[parent] {
			native[child] = native[parent]
			queue = append(queue, child)
		}
	}
	groups := make(map[string][]record)
	for k, rec := range d.spans {
		id := native[k]
		if id == "" {
			id = k.trace
		}
		groups[id] = append(groups[id], rec)
	}
	var result []Session
	for _, id := range slices.Sorted(maps.Keys(groups)) {
		spans := groups[id]
		sess := Session{ID: id}
		linked := spans[0].isLinked()
		inputs := make(map[string]bool)
		for _, r := range spans {
			if r.isLinked() != linked {
				return nil, fmt.Errorf("session %q mixes linked and ordinary spans", id)
			}
			raw, explicit := r.sessionID()
			inputs[raw] = true
			if explicit != "" {
				sess.NativeID = explicit
			}
			s := r.span
			if t := spanTime(s.StartTimeUnixNano); !t.IsZero() && (sess.StartedAt.IsZero() || t.Before(sess.StartedAt)) {
				sess.StartedAt = t
			}
			if t := spanTime(max(s.StartTimeUnixNano, s.EndTimeUnixNano)); t.After(sess.EndedAt) {
				sess.EndedAt = t
			}
		}
		sess.InputIDs = slices.Sorted(maps.Keys(inputs))
		var err error
		if linked {
			sess.Entries, err = linkedEntries(&sess, spans, d.items)
		} else {
			sess.Entries, err = project(id, spans, d.InputTokens)
		}
		if err != nil {
			return nil, fmt.Errorf("session %q: %w", id, err)
		}
		if len(sess.Entries) != 0 {
			result = append(result, sess)
		}
	}
	return result, nil
}

func spanTime(n uint64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(int64(n/1e9), int64(n%1e9)).UTC()
}
