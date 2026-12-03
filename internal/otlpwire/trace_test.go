package otlpwire

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestCollectorGolden(t *testing.T) {
	golden, err := os.ReadFile("testdata/request.json")
	if err != nil {
		t.Fatal(err)
	}
	req, err := DecodeRequest(bytes.NewReader(golden))
	if err != nil {
		t.Fatal(err)
	}
	span := req.ResourceSpans[0].ScopeSpans[0].Spans[0]
	if got := span.Attributes[0].Value.Value(); got != int64(9007199254740993) {
		t.Errorf("count = %v", got)
	}
	want := []any{map[string]any{"role": "user", "parts": []any{map[string]any{"type": "text", "content": "hello"}}}}
	if got := span.Attributes[3].Value.Value(); !reflect.DeepEqual(got, want) {
		t.Errorf("input = %#v", got)
	}
	encoded, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(encoded, bytes.TrimSpace(golden)) {
		t.Errorf("re-encoding differs from Collector JSON:\n%s", encoded)
	}
}

func TestValues(t *testing.T) {
	for _, tt := range []struct {
		name  string
		input any
		json  string
		want  any
	}{
		{"unset", nil, `{}`, nil},
		{"empty text", "", `{"stringValue":""}`, ""},
		{"integer", json.Number("9223372036854775807"), `{"intValue":"9223372036854775807"}`, int64(math.MaxInt64)},
		{"false", false, `{"boolValue":false}`, false},
		{"double", 1.25, `{"doubleValue":1.25}`, 1.25},
		{"infinity", math.Inf(1), `{"doubleValue":"Infinity"}`, math.Inf(1)},
		{"empty bytes", []byte{}, `{"bytesValue":""}`, []byte{}},
		{"bytes", []byte{0xab}, `{"bytesValue":"qw=="}`, []byte{0xab}},
		{"empty array", []string{}, `{"arrayValue":{}}`, []any{}},
		{"empty object", map[string]any{}, `{"kvlistValue":{}}`, map[string]any{}},
		{"typed strings", []string{"", "x"}, `{"arrayValue":{"values":[{"stringValue":""},{"stringValue":"x"}]}}`, []any{"", "x"}},
		{"raw", json.RawMessage(`{"z":[null],"a":-19}`), `{"kvlistValue":{"values":[{"key":"a","value":{"intValue":"-19"}},{"key":"z","value":{"arrayValue":{"values":[{}]}}}]}}`, map[string]any{"a": int64(-19), "z": []any{nil}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := Attr("a", tt.input).Value
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != tt.json {
				t.Errorf("encoded = %s, want %s", b, tt.json)
			}
			var read AnyValue
			if err := json.Unmarshal(b, &read); err != nil {
				t.Fatal(err)
			}
			if got := read.Value(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("decoded = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestInvalidValue(t *testing.T) {
	for _, input := range []any{json.RawMessage(`}`), uint64(math.MaxUint64), make(chan int)} {
		if _, err := json.Marshal(Attr("a", input)); err == nil {
			t.Errorf("accepted %T", input)
		}
	}
	for _, input := range []string{
		`{"intValue":"9223372036854775808"}`,
		`{"arrayValue":{"values":[{"intValue":"1","boolValue":false}]}}`,
		`{"bytesValue":"???"}`,
	} {
		var v AnyValue
		if err := json.Unmarshal([]byte(input), &v); err == nil {
			t.Errorf("decoded %s", input)
		}
	}
}

func TestDecodeRequest(t *testing.T) {
	const span = `{"traceId":"12345678123456781234567812345678","spanId":"1234567812345678","startTimeUnixNano":18446744073709551615,"endTimeUnixNano":"18446744073709551615","events":[{"timeUnixNano":123}],"attributes":[{"key":"x","value":{"intValue":-5}}],"future":"ignored"}`
	req, err := DecodeRequest(strings.NewReader(`{"resourceSpans":[{"scopeSpans":[{"spans":[` + span + `]}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	got := req.ResourceSpans[0].ScopeSpans[0].Spans[0]
	if got.StartTimeUnixNano != math.MaxUint64 || got.EndTimeUnixNano != math.MaxUint64 || got.Events[0].TimeUnixNano != 123 || got.Attributes[0].Value.Value() != int64(-5) {
		t.Errorf("decoded %+v", got)
	}
	for _, input := range []string{
		"null", "[]", "{}{}", strings.Repeat(`{"v":`, 260) + `0` + strings.Repeat("}", 260),
		`{"resourceSpans":[{"scopeSpans":[{"spans":[{}]}]}]}`,
	} {
		if _, err := DecodeRequest(strings.NewReader(input)); err == nil {
			t.Errorf("accepted %.40s", input)
		}
	}
}

func TestAlternativeEncodings(t *testing.T) {
	for _, tt := range []struct {
		input string
		want  any
	}{
		{`{"intValue":"90.07199254740993e14"}`, int64(9007199254740993)},
		{`{"intValue":-10e-1}`, int64(-1)},
		{`{"bytesValue":"-_8"}`, []byte{0xfb, 0xff}},
	} {
		var v AnyValue
		if err := json.Unmarshal([]byte(tt.input), &v); err != nil {
			t.Fatal(err)
		}
		if got := v.Value(); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s = %v, want %v", tt.input, got, tt.want)
		}
	}
}

func TestDecodeResponse(t *testing.T) {
	for _, input := range []string{
		`{"partialSuccess":{"rejectedSpans":9007199254740993,"errorMessage":"ignored field","future":true}}`,
		`{"partialSuccess":{"rejectedSpans":"9007199254740993","errorMessage":"ignored field"}}`,
	} {
		r, err := DecodeResponse(strings.NewReader(input))
		if err != nil {
			t.Fatal(err)
		}
		want := PartialSuccess{RejectedSpans: 9007199254740993, ErrorMessage: "ignored field"}
		if r.PartialSuccess == nil || *r.PartialSuccess != want {
			t.Errorf("partial success = %+v", r.PartialSuccess)
		}
	}
	r, err := DecodeResponse(strings.NewReader(`{}`))
	if err != nil || r.PartialSuccess != nil {
		t.Errorf("full success = %v, %v", r, err)
	}
}

func TestDecodeLimit(t *testing.T) {
	// Exercise the same bounded reader as the 64 MiB production check.
	r := strings.NewReader(`{"future":"0123456789"}`)
	var req Request
	if err := decode(r, &req, 8); err == nil {
		t.Fatal("accepted oversized document")
	}
	if r.Size()-int64(r.Len()) != 9 {
		t.Fatal("read beyond limit + 1")
	}
}

func FuzzDecodeRequest(f *testing.F) {
	golden, err := os.ReadFile("testdata/request.json")
	if err != nil {
		f.Fatal(err)
	}
	f.Add(golden)
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		req, err := DecodeRequest(bytes.NewReader(b))
		if err != nil {
			return
		}
		if err := json.NewEncoder(io.Discard).Encode(req); err != nil {
			t.Fatalf("decoded request cannot be encoded: %v", err)
		}
	})
}
