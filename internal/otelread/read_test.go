package otelread

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc/internal/otlpwire"
)

const exampleBatch = `{"resourceSpans":[{"scopeSpans":[{"spans":[{
	"traceId":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee","spanId":"0000000000000001",
	"name":"chat","attributes":[{"key":"gen_ai.operation.name","value":{"stringValue":"chat"}},
	{"key":"gen_ai.conversation.id","value":{"stringValue":"example"}}]
}]}]}]}`

func ExampleDecoder() {
	var d Decoder
	if _, err := d.Add(strings.NewReader(exampleBatch)); err != nil {
		fmt.Println(err)
		return
	}
	sessions, err := d.Sessions()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(sessions[0].ID, len(sessions[0].Entries))
	// Output: example 1
}

func TestGroupBatches(t *testing.T) {
	const trace = "abcdef0123456789abcdef0123456789"
	const start = uint64(1e9)
	attr := otlpwire.Attr
	for _, tt := range []struct {
		name, id, native string
		span, resource   []otlpwire.KeyValue
	}{
		{"trace", trace, "", nil, nil},
		{"session", "resource", "resource", nil, []otlpwire.KeyValue{attr("session.id", "resource")}},
		{"conversation", "chat", "chat", []otlpwire.KeyValue{attr("session.id", "less-specific"), attr("gen_ai.conversation.id", "chat")}, nil},
		{"anthropic", "managed", "managed", []otlpwire.KeyValue{attr("gen_ai.conversation.id", "chat")}, []otlpwire.KeyValue{attr("anthropic.session.id", "managed")}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			span := otlpwire.Span{
				Name: "chat", TraceID: strings.ToUpper(trace), SpanID: "0000000000000001",
				StartTimeUnixNano: start, EndTimeUnixNano: start + 100,
				Attributes: append(slices.Clone(tt.span), attr("gen_ai.operation.name", "chat")),
			}
			batch := otlpwire.ResourceSpans{
				Resource:   otlpwire.Resource{Attributes: tt.resource},
				ScopeSpans: []otlpwire.ScopeSpans{{Spans: []otlpwire.Span{span}}},
			}
			var stream bytes.Buffer
			if err := json.NewEncoder(&stream).Encode(batch); err != nil {
				t.Fatal(err)
			}
			span.SpanID = "0000000000000002"
			span.EndTimeUnixNano += 100
			batch.ScopeSpans[0].Spans[0] = span
			if err := json.NewEncoder(&stream).Encode(otlpwire.Request{ResourceSpans: []otlpwire.ResourceSpans{batch}}); err != nil {
				t.Fatal(err)
			}
			var d Decoder
			for range 2 {
				ids, err := d.Add(bytes.NewReader(stream.Bytes()))
				if err != nil || !slices.Equal(ids, []string{tt.id}) {
					t.Fatalf("Add = %v, %v", ids, err)
				}
			}
			got, err := d.Sessions()
			if err != nil || len(got) != 1 {
				t.Fatalf("Sessions = %v, %v", got, err)
			}
			s := got[0]
			if s.ID != tt.id || s.NativeID != tt.native || len(s.Entries) != 2 ||
				!s.StartedAt.Equal(time.Unix(1, 0)) || !s.EndedAt.Equal(time.Unix(1, 200)) {
				t.Fatalf("wrong conversation or time interval: %+v", s)
			}
		})
	}
}

func TestAddAtomic(t *testing.T) {
	var d Decoder
	add := func(batch string) error {
		_, err := d.Add(strings.NewReader(batch))
		return err
	}
	if err := add(exampleBatch); err != nil {
		t.Fatal(err)
	}
	want, err := d.Sessions()
	if err != nil {
		t.Fatal(err)
	}
	newSpan := strings.ReplaceAll(exampleBatch, "0000000000000001", "0000000000000002")
	for _, invalid := range []string{
		newSpan + "\n{",
		newSpan + "\n" + strings.ReplaceAll(exampleBatch, `"name":"chat"`, `"name":"different"`),
		`{"resourceLogs":[]}`,
		`{"resourceSpans":[],"scopeSpans":[]}`,
	} {
		if err := add(invalid); err == nil {
			t.Fatal("accepted invalid batch")
		}
		got, err := d.Sessions()
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("after invalid batch, got %v, %v; want %v", got, err, want)
		}
	}
}

func TestInputTokenOverride(t *testing.T) {
	batch := strings.Replace(exampleBatch, `"attributes":[`, `"attributes":[
		{"key":"gen_ai.usage.input_tokens","value":{"intValue":"21"}},
		{"key":"gen_ai.usage.cache_read.input_tokens","value":{"intValue":"8"}},`, 1)
	var d Decoder
	if _, err := d.Add(strings.NewReader(batch)); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		mode string
		want int
	}{
		{"", 13}, {"inclusive", 13}, {"exclusive", 21}, {"auto-detect", -1},
	} {
		d.InputTokens = tt.mode
		got, err := d.Sessions()
		if tt.want < 0 {
			if err == nil {
				t.Errorf("accepted invalid mode %q", tt.mode)
			}
			continue
		}
		if err != nil || len(got) != 1 {
			t.Fatalf("%s: %v, %v", tt.mode, got, err)
		}
		if n := got[0].Entries[0].Message.Usage.InputTokens; n != tt.want {
			t.Errorf("%s: got %d uncached tokens, want %d", tt.mode, n, tt.want)
		}
	}
}
