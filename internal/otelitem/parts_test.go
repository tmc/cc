package otelitem

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func TestGenAIMessages(t *testing.T) {
	for _, tc := range []struct {
		name, message, finish, want string
	}{
		{"plain", `{"role":"user","name":"Pat","content":"Hello"}`, "",
			`[{"role":"user","name":"Pat","parts":[{"type":"text","content":"Hello"}]}]`},
		{"assistant", `{"role":"assistant","content":[{"type":"thinking","thinking":"plan","signature":"sig"},{"type":"redacted_thinking","data":"secret"},{"type":"text","text":"done"},{"type":"tool_use","id":"a","name":"lookup","input":{"key":9007199254740993}}]}`, "tool_use",
			`[{"role":"assistant","finish_reason":"tool_call","parts":[{"type":"reasoning","content":"plan"},{"type":"text","content":"done"},{"type":"tool_call","name":"lookup","id":"a","arguments":{"key":9007199254740993}}]}]`},
		{"toolResult", `{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":[{"type":"tool_reference","tool_name":"lookup"}]}]}`, "",
			`[{"role":"user","parts":[{"type":"tool_call_response","id":"a","response":[{"type":"tool_reference","tool_name":"lookup"}]}]}]`},
		{"openaiCall", `{"role":"assistant","content":null,"tool_calls":[{"id":"x","type":"function","function":{"name":"lookup","arguments":"{\"x\":9007199254740993}"}}]}`, "tool_calls",
			`[{"role":"assistant","finish_reason":"tool_call","parts":[{"type":"tool_call","id":"x","name":"lookup","arguments":{"x":9007199254740993}}]}]`},
		{"openaiResult", `{"role":"tool","tool_call_id":"x","content":"found"}`, "",
			`[{"role":"tool","parts":[{"type":"tool_call_response","id":"x","response":"found"}]}]`},
		{"serverTool", `{"role":"assistant","content":[{"type":"server_tool_use","id":"s","name":"web_search","input":{"query":"rain"}},{"type":"web_search_tool_result","tool_use_id":"s","content":"found"}]}`, "",
			`[{"role":"assistant","parts":[{"type":"server_tool_call","name":"web_search","id":"s","server_tool_call":{"type":"server_tool_use","id":"s","name":"web_search","input":{"query":"rain"}}},{"type":"server_tool_call_response","id":"s","server_tool_call_response":{"type":"web_search_tool_result","tool_use_id":"s","content":"found"}}]}]`},
		{"media", `{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"YQ==","media_type":"image/png"}},{"type":"document","source":{"type":"file","file_id":"doc"}},{"type":"image_url","image_url":{"url":"https://example.com/pic"}},{"type":"image","source":{"type":"url","url":"https://example.com/other"}}]}`, "",
			`[{"role":"user","parts":[{"type":"blob","modality":"image","mime_type":"image/png","content":"YQ=="},{"type":"file","file_id":"doc","modality":"document"},{"type":"uri","modality":"image","uri":"https://example.com/pic"},{"type":"uri","modality":"image","uri":"https://example.com/other"}]}]`},
		{"compaction", `{"role":"user","content":[{"type":"compaction","content":"summary","id":"c"},{"type":"future_part","extra":"value"}]}`, "",
			`[{"role":"user","parts":[{"type":"compaction","content":"summary","id":"c"},{"type":"future_part","extra":"value"}]}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := GenAIMessages([]json.RawMessage{json.RawMessage(tc.message)}, tc.finish, "")
			if err != nil {
				t.Fatal(err)
			}
			b, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			var gotValue, wantValue any
			for _, x := range []struct {
				raw []byte
				dst *any
			}{{b, &gotValue}, {[]byte(tc.want), &wantValue}} {
				dec := json.NewDecoder(bytes.NewReader(x.raw))
				dec.UseNumber()
				if err := dec.Decode(x.dst); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(gotValue, wantValue) {
				t.Errorf("got %s\nwant %s", b, tc.want)
			}
		})
	}
}

func TestGenAIMessageErrors(t *testing.T) {
	for _, input := range []string{`{"role":"assistant"`, `{"content":"no role"}`} {
		if _, err := GenAIMessages([]json.RawMessage{json.RawMessage(input)}, "", ""); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
}

func TestFinishReason(t *testing.T) {
	for reason, want := range map[string]string{
		"end_turn": "stop", "tool_use": "tool_call", "max_tokens": "length", "refusal": "content_filter",
		"compaction": "compaction", "error": "error", "future": "future", "": "",
	} {
		if got := FinishReason(reason); got != want {
			t.Errorf("FinishReason(%q) = %q, want %q", reason, got, want)
		}
	}
}
