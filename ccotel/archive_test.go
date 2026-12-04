package ccotel

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tmc/cc/internal/otelitem"
	"github.com/tmc/cc/internal/otlpwire"
)

func TestReadLinkedCallOrder(t *testing.T) {
	items, hashes := archiveMessages(t)
	var spans bytes.Buffer
	for _, call := range []struct {
		session string
		index   int
		input   []string
	}{
		{"s", 1, []string{hashes[1], hashes[0], hashes[1]}},
		{"t", 0, hashes[1:]},
		{"s", 0, hashes[:1]},
	} {
		rs := archiveResource(call.session, call.index, call.input)
		if err := json.NewEncoder(&spans).Encode(rs); err != nil {
			t.Fatal(err)
		}
	}
	a, err := ReadLinked(&spans, &items)
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.Rebuild("s", 1)
	if err != nil {
		t.Fatal(err)
	}
	var contents []string
	for _, raw := range got {
		var m struct{ Content string }
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		contents = append(contents, m.Content)
	}
	if got := strings.Join(contents, " "); got != "b a b" {
		t.Errorf("call input = %s, want b a b", got)
	}
	for _, session := range []string{"s", "t"} {
		if _, err := a.Rebuild(session, 0); err != nil {
			t.Error(err)
		}
	}
	if _, err := a.Rebuild("t", 1); err == nil {
		t.Error("rebuilt absent call")
	}
	if _, err := a.Rebuild("other", 0); err == nil {
		t.Error("rebuilt absent session")
	}
}

func TestArchiveInputSource(t *testing.T) {
	items, hashes := archiveMessages(t)
	var spans bytes.Buffer
	sources := []string{"transcript", "captured", "other-source"}
	for i, source := range sources {
		rs := archiveResource("s", i, hashes)
		rs.ScopeSpans[0].Spans[0].Attributes[5] = otlpwire.Attr("cc.input.source", source)
		if err := json.NewEncoder(&spans).Encode(rs); err != nil {
			t.Fatal(err)
		}
	}
	a, err := ReadLinked(&spans, &items)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range sources {
		if got, err := a.InputSource("s", i); err != nil || got != want {
			t.Errorf("InputSource(s, %d) = %q, %v; want %q", i, got, err, want)
		}
	}
	if _, err := a.InputSource("s", len(sources)); err == nil {
		t.Error("found source for absent call")
	}
	if _, err := a.InputSource("other", 0); err == nil {
		t.Error("found source for absent session")
	}
}

func TestReadLinkedErrors(t *testing.T) {
	items, hashes := archiveMessages(t)
	for _, tt := range []struct {
		name   string
		edit   func(*otlpwire.ResourceSpans, *otlpwire.Span)
		repeat bool
	}{
		{name: "missing mode", edit: func(r *otlpwire.ResourceSpans, _ *otlpwire.Span) { r.Resource.Attributes = nil }},
		{name: "inline", edit: func(r *otlpwire.ResourceSpans, _ *otlpwire.Span) {
			r.Resource.Attributes[0] = otlpwire.Attr("cc.content.mode", "inline")
		}},
		{name: "missing source", edit: func(_ *otlpwire.ResourceSpans, s *otlpwire.Span) {
			s.Attributes = s.Attributes[:5]
		}},
		{name: "missing session", edit: func(_ *otlpwire.ResourceSpans, s *otlpwire.Span) {
			s.Attributes[1] = otlpwire.Attr("gen_ai.conversation.id", "")
		}},
		{name: "negative index", edit: func(_ *otlpwire.ResourceSpans, s *otlpwire.Span) {
			s.Attributes[2] = otlpwire.Attr("cc.call.index", -1)
		}},
		{name: "index gap", edit: func(_ *otlpwire.ResourceSpans, s *otlpwire.Span) {
			s.Attributes[2] = otlpwire.Attr("cc.call.index", 20)
		}},
		{name: "missing input item", edit: func(_ *otlpwire.ResourceSpans, s *otlpwire.Span) {
			s.Attributes[3] = otlpwire.Attr("cc.input.items", []string{"absent"})
		}},
		{name: "missing output item", edit: func(_ *otlpwire.ResourceSpans, s *otlpwire.Span) {
			s.Attributes[4] = otlpwire.Attr("cc.output.items", []string{"absent"})
		}},
		{name: "missing output attribute", edit: func(_ *otlpwire.ResourceSpans, s *otlpwire.Span) { s.Attributes = s.Attributes[:4] }},
		{name: "duplicate attribute", edit: func(_ *otlpwire.ResourceSpans, s *otlpwire.Span) {
			s.Attributes = append(s.Attributes, s.Attributes[3])
		}},
		{name: "missing operation", edit: func(_ *otlpwire.ResourceSpans, s *otlpwire.Span) {
			s.Attributes = s.Attributes[1:]
		}},
		{name: "result points to message", edit: func(_ *otlpwire.ResourceSpans, s *otlpwire.Span) {
			s.Attributes = []otlpwire.KeyValue{otlpwire.Attr("cc.item.hash", hashes[0])}
		}},
		{name: "duplicate call", repeat: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rs := archiveResource("s", 0, hashes)
			if tt.edit != nil {
				tt.edit(&rs, &rs.ScopeSpans[0].Spans[0])
			}
			var spans bytes.Buffer
			enc := json.NewEncoder(&spans)
			if err := enc.Encode(rs); err != nil {
				t.Fatal(err)
			}
			if tt.repeat {
				if err := enc.Encode(rs); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := ReadLinked(&spans, bytes.NewReader(items.Bytes())); err == nil {
				t.Fatal("accepted invalid linked export")
			}
		})
	}
	for _, span := range []string{"", "{", "{}", "null"} {
		if _, err := ReadLinked(strings.NewReader(span), bytes.NewReader(items.Bytes())); err == nil {
			t.Errorf("accepted invalid spans %q", span)
		}
	}
}

func archiveMessages(t *testing.T) (bytes.Buffer, []string) {
	t.Helper()
	var store otelitem.Store
	hashes, err := store.Intern([]json.RawMessage{
		json.RawMessage(`{"role":"user","content":"a"}`),
		json.RawMessage(`{"role":"assistant","content":"b"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var items bytes.Buffer
	if err := store.Write(&items); err != nil {
		t.Fatal(err)
	}
	return items, hashes
}

func archiveResource(session string, index int, input []string) otlpwire.ResourceSpans {
	span := otlpwire.Span{
		SpanID:  "0102030405060708",
		TraceID: "000102030405060708090a0b0c0d0e0f",
		Attributes: []otlpwire.KeyValue{
			otlpwire.Attr("gen_ai.operation.name", "chat"),
			otlpwire.Attr("gen_ai.conversation.id", session),
			otlpwire.Attr("cc.call.index", index),
			otlpwire.Attr("cc.input.items", input),
			otlpwire.Attr("cc.output.items", []string{}),
			otlpwire.Attr("cc.input.source", "captured"),
		},
	}
	return otlpwire.ResourceSpans{
		Resource:   otlpwire.Resource{Attributes: []otlpwire.KeyValue{otlpwire.Attr("cc.content.mode", "linked")}},
		ScopeSpans: []otlpwire.ScopeSpans{{Spans: []otlpwire.Span{span}}},
	}
}
