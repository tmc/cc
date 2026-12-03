package otlpwire_test

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tmc/cc/internal/otlpwire"
)

func Example() {
	v := otlpwire.Attr("gen_ai.response.finish_reasons", []string{"stop"})
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
	// Output: {"key":"gen_ai.response.finish_reasons","value":{"arrayValue":{"values":[{"stringValue":"stop"}]}}}
}

func ExampleDecodeRequest() {
	r, err := otlpwire.DecodeRequest(strings.NewReader(`{"resourceSpans":[]}`))
	fmt.Println(len(r.ResourceSpans), err)
	// Output: 0 <nil>
}

func ExampleDecodeResponse() {
	r, err := otlpwire.DecodeResponse(strings.NewReader(`{"partialSuccess":{"rejectedSpans":"2"}}`))
	fmt.Println(r.PartialSuccess.RejectedSpans, err)
	// Output: 2 <nil>
}

func ExampleAttr() {
	a := otlpwire.Attr("gen_ai.usage.input_tokens", 27)
	b, _ := json.Marshal(a)
	fmt.Println(string(b))
	// Output: {"key":"gen_ai.usage.input_tokens","value":{"intValue":"27"}}
}

func ExampleAnyValue_Value() {
	a := otlpwire.Attr("response", map[string]any{"ok": true})
	fmt.Println(a.Value.Value().(map[string]any)["ok"])
	// Output: true
}
