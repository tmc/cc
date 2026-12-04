package ccstore

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/tmc/cc"
)

func TestClaudeResultCut(t *testing.T) {
	for _, tt := range []struct {
		chars, head, removed, tail int
	}{
		{0, 0, 0, 0},
		{2499, 2499, 0, 0},
		{2500, 2500, 0, 0},
		{2501, 1236, 30, 1235},
		{2570, 1236, 99, 1235},
		{2571, 1235, 101, 1235},
		{3470, 1235, 1001, 1234},
		{12500, 1234, 10032, 1234},
	} {
		t.Run(strconv.Itoa(tt.chars), func(t *testing.T) {
			// Both boundaries are multibyte, and each character in the
			// middle is distinguishable from those at either end.
			head, tail := strings.Repeat("🪴", tt.head), strings.Repeat("終", tt.tail)
			text := head + strings.Repeat("ø", tt.removed) + tail
			raw, err := json.Marshal(text)
			if err != nil {
				t.Fatal(err)
			}
			got, size, err := claudeResult(raw)
			if err != nil {
				t.Fatal(err)
			}
			want := text
			if tt.removed != 0 {
				want = head + "\n… [truncated, " + strconv.Itoa(tt.removed) + " more chars]" + tail
			}
			if got != want || size == nil || size.Chars != tt.chars || size.Bytes != nil {
				t.Errorf("got %d code points, size %+v, want exact cut and size %d", utf8.RuneCountInString(got), size, tt.chars)
			}
		})
	}
}

func TestClaudeBlocks(t *testing.T) {
	for _, tt := range []struct {
		name, role, content, want string
	}{
		{
			"mixed assistant", "assistant",
			`[{"type":"text","text":"before"},{"type":"thinking","thinking":"reason","signature":"private"},
			  {"type":"tool_use","id":"one","name":"Read","input":{"z": 3, "a": 9007199254740993}},
			  {"type":"text","text":"after"}]`,
			`[{"role":"assistant","content":"before","timestamp":"t","llm_call":"r"},
			  {"role":"reasoning","content":"reason","timestamp":"t","llm_call":"r"},
			  {"role":"assistant","content":null,"timestamp":"t","llm_call":"r","tool_calls":[{"id":"one","name":"Read","args":"{\"z\":3,\"a\":9007199254740993}"}]},
			  {"role":"assistant","content":"after","timestamp":"t","llm_call":"r"}]`,
		}, {
			"mixed user", "user",
			`[{"type":"text","text":"before"},{"type":"image","source":{"type":"base64","data":"QUJD"}},
			  {"type":"tool_result","tool_use_id":"one","is_error":false,"content":[
				{"type":"text","text":"seen"},{"type":"tool_reference","tool_name":"fetch"},
				{"type":"image","source":{"type":"base64","data":"QU\nJD"}},
				{"type":"document","source":{"type":"base64","data":"ZA=="}},
				{"type":"unknown","payload":"never in transcript"}]},
			  {"type":"text","text":"after"}]`,
			`[{"role":"tool","tool_call_id":"one","ok":true,"content":"seen\ntool_reference: fetch\n[image]","size":{"chars":34,"bytes":4},"timestamp":"t","duration_ms":17},
			  {"role":"user","content":"before\n[image]\nafter","timestamp":"t"}]`,
		}, {
			"parallel results", "user",
			`[{"type":"tool_result","tool_use_id":"two","is_error":true,"content":"é"},
			  {"type":"tool_result","tool_use_id":"one","content":""}]`,
			`[{"role":"tool","tool_call_id":"two","ok":false,"content":"é","size":{"chars":1},"timestamp":"t"},
			  {"role":"tool","tool_call_id":"one","content":"","size":{"chars":0},"timestamp":"t"}]`,
		}, {
			"withheld", "user",
			`[{"type":"tool_result","tool_use_id":"one","content":"[redacted:withheld]"}]`,
			`[{"role":"tool","tool_call_id":"one","content":"[redacted:withheld]","timestamp":"t","duration_ms":17}]`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := cc.Entry{
				Type: tt.role, Message: &cc.Message{Role: tt.role, Content: json.RawMessage(tt.content)},
				ToolUseResult: &cc.ToolUseResult{DurationMs: 17},
			}
			records, err := claudeMessageRecords(e, "t", "r")
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(records)
			if err != nil {
				t.Fatal(err)
			}
			var got, want []map[string]any
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tt.want), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("records = %s\nwant %s", data, tt.want)
			}
		})
	}
}

// A tool may return a mix of Anthropic and MCP content blocks. Only the
// recognized text fields and placeholders contribute to the result.
func TestClaudeResultParts(t *testing.T) {
	const raw = `[
		{"type":"image_url","image_url":{"url":"https://example.invalid/private"}},
		{"type":"image","source":{"type":"base64","data":"iVBO\uFEFFRw=="}},
		{"type":"document","source":{"type":"base64","data":"UERGIA=="},"title":"private document"},
		{"type":"resource","resource":{"text":"private embedded resource"}},
		{"type":"audio","source":{"type":"url","url":"https://example.invalid/private"}},
		{"type":"tool_reference","tool_name":"lookup","descriptor":{"text":"private metadata"}},
		{"type":"input_text","text":"input"},{"type":"output_text","text":"output"},
		{"text":"plain"},{"type":"text","text":""}
	]`
	const want = "[image]\n[image]\ntool_reference: lookup\ninput\noutput\nplain"
	got, size, err := claudeResult(json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	if got != want || size == nil || size.Chars != len(want) || size.Bytes == nil || *size.Bytes != 8 {
		t.Errorf("content = %q, size = %+v, want %q with %d chars, 8 bytes", got, size, want, len(want))
	}
}

func TestClaudeUserWrappers(t *testing.T) {
	for _, tt := range []struct {
		role, text, wantRole string
	}{
		{"user", "<local-command-caveat>locally generated", ""},
		{"user", " \n\t<command-name>/clear", ""},
		{"user", "\uFEFF<command-message>clear", ""},
		{"user", "<local-command-stdout>contents", ""},
		{"user", "<local-command-stderr>failure", ""},
		{"user", "Asked about <command-name>/clear", "user"},
		{"assistant", "<local-command-stdout>assistant text", "assistant"},
		{"user", "\u0085<command-name>not a JS whitespace prefix", "user"},
		{"user", " \uFEFF\n", ""},
		{"assistant", "\u0085", "assistant"},
		{"user", " \uFEFF<task-notification>complete", "observation"},
	} {
		t.Run(tt.role+" "+strconv.Quote(tt.text), func(t *testing.T) {
			raw, err := json.Marshal(tt.text)
			if err != nil {
				t.Fatal(err)
			}
			e := cc.Entry{Type: tt.role, Message: &cc.Message{Role: tt.role, Content: raw}}
			records, err := claudeMessageRecords(e, "t", "")
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantRole == "" {
				if len(records) != 0 {
					t.Fatalf("got %v, want no records", records)
				}
				return
			}
			if len(records) != 1 || records[0].Role != tt.wantRole ||
				records[0].Content == nil || *records[0].Content != tt.text {
				t.Errorf("got %v, want one %s record with original content", records, tt.wantRole)
			}
		})
	}
}
