package ccotel

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/tmc/cc/internal/otelitem"
	"github.com/tmc/cc/internal/otlpwire"
)

// An Archive indexes the inputs of the calls in a linked export.
type Archive struct {
	items *otelitem.Store
	calls map[string]map[int]archiveCall
}

type archiveCall struct {
	input  []string
	source string
}

// ReadLinked reads the spans and item streams written by [Export] in linked
// mode. It verifies item digests, message references, and call indices before
// returning. Span records may arrive in any order.
func ReadLinked(spans, items io.Reader) (*Archive, error) {
	if spans == nil || items == nil {
		return nil, errors.New("linked export requires spans and items")
	}
	store, err := otelitem.Read(items)
	if err != nil {
		return nil, fmt.Errorf("read items: %w", err)
	}
	a := &Archive{items: store, calls: make(map[string]map[int]archiveCall)}
	s := bufio.NewScanner(spans)
	s.Buffer(make([]byte, 64<<10), otlpwire.MaxRequestBytes+1)
	lines := 0
	for s.Scan() {
		lines++
		var rs otlpwire.ResourceSpans
		if err := json.Unmarshal(s.Bytes(), &rs); err != nil {
			return nil, fmt.Errorf("span record %d: %w", lines, err)
		}
		if err := a.addResource(rs); err != nil {
			return nil, fmt.Errorf("span record %d: %w", lines, err)
		}
	}
	if err := s.Err(); err != nil {
		return nil, fmt.Errorf("read spans: %w", err)
	}
	if lines == 0 {
		return nil, errors.New("empty span stream")
	}
	for session, calls := range a.calls {
		for i := range len(calls) {
			if _, ok := calls[i]; !ok {
				return nil, fmt.Errorf("session %q missing call %d", session, i)
			}
		}
	}
	return a, nil
}

func (a *Archive) addResource(rs otlpwire.ResourceSpans) error {
	attrs, err := archiveAttrs(rs.Resource.Attributes)
	if err != nil {
		return err
	}
	if mode, _ := attrs["cc.content.mode"].Value().(string); mode != "linked" {
		return errors.New("resource requires linked content mode")
	}
	spans := 0
	for _, scope := range rs.ScopeSpans {
		for _, span := range scope.Spans {
			spans++
			if err := a.addSpan(span); err != nil {
				return fmt.Errorf("span %q: %w", span.SpanID, err)
			}
		}
	}
	if spans == 0 {
		return errors.New("resource contains no spans")
	}
	return nil
}

func archiveAttrs(attrs []otlpwire.KeyValue) (map[string]otlpwire.AnyValue, error) {
	m := make(map[string]otlpwire.AnyValue, len(attrs))
	for _, attr := range attrs {
		if _, ok := m[attr.Key]; ok {
			return nil, fmt.Errorf("duplicate attribute %q", attr.Key)
		}
		m[attr.Key] = attr.Value
	}
	return m, nil
}

func (a *Archive) addSpan(span otlpwire.Span) error {
	attrs, err := archiveAttrs(span.Attributes)
	if err != nil {
		return err
	}
	op, _ := attrs["gen_ai.operation.name"].Value().(string)
	if v, ok := attrs["cc.item.hash"]; ok {
		hash, _ := v.Value().(string)
		it, ok := a.items.Lookup(hash)
		kind := "tool_result"
		if op == "execute_tool" {
			kind = "tool_call"
		}
		if !ok || it.Type != kind {
			return fmt.Errorf("cc.item.hash does not reference a %s", kind)
		}
	}
	if op != "chat" {
		for _, key := range []string{"cc.call.index", "cc.input.items", "cc.output.items"} {
			if _, ok := attrs[key]; ok {
				return errors.New("call record missing chat operation")
			}
		}
		return nil
	}
	session, _ := attrs["gen_ai.conversation.id"].Value().(string)
	if session == "" {
		return errors.New("missing conversation id")
	}
	index, ok := attrs["cc.call.index"].Value().(int64)
	if !ok || index < 0 || int64(int(index)) != index {
		return errors.New("invalid cc.call.index")
	}
	source, _ := attrs["cc.input.source"].Value().(string)
	if source == "" {
		return errors.New("missing input source")
	}
	input, err := a.messageRefs(attrs["cc.input.items"])
	if err != nil {
		return fmt.Errorf("cc.input.items: %w", err)
	}
	if _, err := a.messageRefs(attrs["cc.output.items"]); err != nil {
		return fmt.Errorf("cc.output.items: %w", err)
	}
	calls := a.calls[session]
	if calls == nil {
		calls = make(map[int]archiveCall)
		a.calls[session] = calls
	}
	if _, exists := calls[int(index)]; exists {
		return fmt.Errorf("duplicate call %d in session %q", index, session)
	}
	calls[int(index)] = archiveCall{input: input, source: source}
	return nil
}

func (a *Archive) messageRefs(v otlpwire.AnyValue) ([]string, error) {
	values, ok := v.Value().([]any)
	if !ok {
		return nil, errors.New("expected an array of message hashes")
	}
	refs := make([]string, len(values))
	for i, v := range values {
		hash, _ := v.(string)
		it, ok := a.items.Lookup(hash)
		if !ok || it.Type != "message" {
			return nil, fmt.Errorf("element %d does not reference a message", i)
		}
		refs[i] = it.Hash
	}
	return refs, nil
}

// Rebuild returns the ordered input messages of the zero-based callIndex in
// session. It preserves repeated messages, content block boundaries, and edits.
// Use [Archive.InputSource] to check whether the input came from a captured request.
func (a *Archive) Rebuild(session string, callIndex int) ([]json.RawMessage, error) {
	call, err := a.call(session, callIndex)
	if err != nil {
		return nil, err
	}
	return a.items.Rebuild(call.input)
}

// InputSource returns the cc.input.source attribute of the zero-based callIndex
// in session. "captured" identifies a recorded request. "transcript" identifies
// input inferred from available transcript entries. Other labels are returned
// as recorded.
func (a *Archive) InputSource(session string, callIndex int) (string, error) {
	call, err := a.call(session, callIndex)
	return call.source, err
}

func (a *Archive) call(session string, index int) (archiveCall, error) {
	c, ok := a.calls[session][index]
	if !ok {
		return archiveCall{}, fmt.Errorf("session %q has no call %d", session, index)
	}
	return c, nil
}
