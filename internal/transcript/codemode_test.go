package transcript_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/internal/ccmodel"
	"github.com/tmc/cc/internal/transcript"
)

// The fixture holds two dispatched REPL calls, #100 and #139. The script of
// #100 throws after #139 was dispatched; the error record descends from the
// Poll result that delivered #100's repl-eval error event.
const (
	call100 = "toolu_016C9wvrsLBrxrZdUYReS2Fw"
	call139 = "toolu_01DSsMuNgRbrFtXfk959exuW"
)

func readScriptErrorSession(t *testing.T) []cc.Entry {
	t.Helper()
	entries, err := cc.ReadFile(context.Background(), "../../testdata/repl-error-session.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// results returns the content of each tool_result in entries, by tool-use ID.
func results(entries []cc.Entry) map[string]string {
	m := make(map[string]string)
	for _, e := range entries {
		if e.Message == nil {
			continue
		}
		for _, tr := range e.Message.ToolResults() {
			m[tr.ToolUseID] = tr.Content
		}
	}
	return m
}

func TestFoldScriptErrors(t *testing.T) {
	all := readScriptErrorSession(t)
	withoutDispatch := slices.DeleteFunc(slices.Clone(all), func(e cc.Entry) bool {
		_, ok := results([]cc.Entry{e})[call100]
		return ok
	})
	const shellErr = "ShellError: [still running] The command did not finish"
	tests := []struct {
		name    string
		entries []cc.Entry
		want100 string // prefix of #100's result
		folded  bool   // the error record is gone
	}{
		{"linked to the call that threw", all, "(dispatched #100)\nScript error: " + shellErr, true},
		{"unlinked without the dispatch result", withoutDispatch, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := results(tt.entries)
			got := results(transcript.FoldScriptErrors(tt.entries))
			if !strings.HasPrefix(got[call100], tt.want100) {
				t.Errorf("result of #100 = %q, want prefix %q", got[call100], tt.want100)
			}
			if got[call139] != "(dispatched #139)" {
				t.Errorf("result of #139 = %q, want it unchanged", got[call139])
			}
			var left bool
			for id := range got {
				left = left || transcript.IsScriptError(id)
			}
			if left == tt.folded {
				t.Errorf("error record left = %v, want %v", left, !tt.folded)
			}
			if after := results(tt.entries); after[call100] != before[call100] {
				t.Errorf("FoldScriptErrors modified its input")
			}
		})
	}
}

func TestRenderScriptError(t *testing.T) {
	all := readScriptErrorSession(t)
	withoutDispatch := slices.DeleteFunc(slices.Clone(all), func(e cc.Entry) bool {
		_, ok := results([]cc.Entry{e})[call100]
		return ok
	})
	tests := []struct {
		name    string
		entries []cc.Entry
		want    string
	}{
		{"under its call", all, "  ⎿  (dispatched #100)\n     Script error: ShellError: [still running]"},
		{"unlinked", withoutDispatch, "⏺ REPL script error\n  ⎿  ShellError: [still running]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := transcript.Render(tt.entries, transcript.Options{Width: 200})
			if !strings.Contains(out, tt.want) {
				t.Errorf("Render missing %q in:\n%s", tt.want, out)
			}
			if strings.Contains(out, "REPL({})") {
				t.Errorf("Render shows the error record as an empty REPL call:\n%s", out)
			}
		})
	}
}

func TestFoldScriptErrorsEdgeCases(t *testing.T) {
	t.Run("parent cycle terminates", func(t *testing.T) {
		entries := []ccmodel.Entry{
			{
				UUID:       "v1",
				ParentUUID: "v2",
				IsVirtual:  true,
				Message: &ccmodel.Message{
					Role:    "user",
					Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"repl-error-1","content":"boom"}]`),
				},
			},
			{
				UUID:       "v2",
				ParentUUID: "v1",
				IsVirtual:  true,
			},
		}
		got := transcript.FoldScriptErrors(entries)
		if len(got) != len(entries) {
			t.Fatalf("len = %d, want %d", len(got), len(entries))
		}
	})

	t.Run("array-form tool_result content", func(t *testing.T) {
		entries := []ccmodel.Entry{
			{
				SessionID: "s1",
				UUID:      "u1",
				Message: &ccmodel.Message{
					Role:    "assistant",
					Content: json.RawMessage(`[{"type":"tool_use","id":"call1","name":"REPL","input":{}}]`),
				},
			},
			{
				SessionID: "s1",
				UUID:      "u2",
				Message: &ccmodel.Message{
					Role:    "user",
					Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"call1","content":[{"type":"text","text":"(dispatched #7)"}]}]`),
				},
			},
			{
				SessionID: "s1",
				UUID:      "u3",
				Message: &ccmodel.Message{
					Role:    "user",
					Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"poll1","content":"<event kind=\"repl-eval\" eval=\"7\"><error>boom</error></event>"}]`),
				},
			},
			{
				SessionID:  "s1",
				UUID:       "v1",
				ParentUUID: "u3",
				IsVirtual:  true,
				Message: &ccmodel.Message{
					Role:    "user",
					Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"repl-error-7","content":"boom"}]`),
				},
			},
		}
		got := results(transcript.FoldScriptErrors(entries))
		if !strings.Contains(got["call1"], "(dispatched #7)") || !strings.Contains(got["call1"], "Script error: boom") {
			t.Errorf("call1 result = %q, want dispatched + script error", got["call1"])
		}
		if _, left := got["repl-error-7"]; left {
			t.Errorf("repl-error-7 should have been folded")
		}
	})

	t.Run("cross-session eval numbers stay isolated", func(t *testing.T) {
		entries := []ccmodel.Entry{
			{
				SessionID: "s1",
				UUID:      "s1-u1",
				Message: &ccmodel.Message{
					Role:    "assistant",
					Content: json.RawMessage(`[{"type":"tool_use","id":"s1-call","name":"REPL","input":{}}]`),
				},
			},
			{
				SessionID: "s1",
				UUID:      "s1-u2",
				Message: &ccmodel.Message{
					Role:    "user",
					Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"s1-call","content":"(dispatched #1)"}]`),
				},
			},
			{
				SessionID: "s1",
				UUID:      "s1-u3",
				Message: &ccmodel.Message{
					Role:    "user",
					Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"s1-poll","content":"<event kind=\"repl-eval\" eval=\"1\"><error>err-from-s1</error></event>"}]`),
				},
			},
			{
				SessionID:  "s1",
				UUID:       "s1-v1",
				ParentUUID: "s1-u3",
				IsVirtual:  true,
				Message: &ccmodel.Message{
					Role:    "user",
					Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"repl-error-s1","content":"err-from-s1"}]`),
				},
			},
			{
				SessionID: "s2",
				UUID:      "s2-u1",
				Message: &ccmodel.Message{
					Role:    "assistant",
					Content: json.RawMessage(`[{"type":"tool_use","id":"s2-call","name":"REPL","input":{}}]`),
				},
			},
			{
				SessionID: "s2",
				UUID:      "s2-u2",
				Message: &ccmodel.Message{
					Role:    "user",
					Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"s2-call","content":"(dispatched #1)"}]`),
				},
			},
		}
		got := results(transcript.FoldScriptErrors(entries))
		if !strings.Contains(got["s1-call"], "err-from-s1") {
			t.Errorf("s1-call = %q, want err-from-s1", got["s1-call"])
		}
		if got["s2-call"] != "(dispatched #1)" {
			t.Errorf("s2-call = %q, want unchanged", got["s2-call"])
		}
	})

	t.Run("multi-event disambiguation", func(t *testing.T) {
		entries := []ccmodel.Entry{
			{
				SessionID: "s1",
				UUID:      "u1",
				Message: &ccmodel.Message{
					Role:    "assistant",
					Content: json.RawMessage(`[{"type":"tool_use","id":"c1","name":"REPL","input":{}},{"type":"tool_use","id":"c2","name":"REPL","input":{}}]`),
				},
			},
			{
				SessionID: "s1",
				UUID:      "u2",
				Message: &ccmodel.Message{
					Role:    "user",
					Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"c1","content":"(dispatched #1)"},{"type":"tool_result","tool_use_id":"c2","content":"(dispatched #2)"}]`),
				},
			},
			{
				SessionID: "s1",
				UUID:      "u3",
				Message: &ccmodel.Message{
					Role:    "user",
					Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"poll","content":"<event kind=\"repl-eval\" eval=\"1\"><error>first error\ndetail</error></event><event kind=\"repl-eval\" eval=\"2\"><error>second error\ndetail</error></event>"}]`),
				},
			},
			{
				SessionID:  "s1",
				UUID:       "v2",
				ParentUUID: "u3",
				IsVirtual:  true,
				Message: &ccmodel.Message{
					Role:    "user",
					Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"repl-error-2","content":"second error\nstack"}]`),
				},
			},
		}
		got := results(transcript.FoldScriptErrors(entries))
		if got["c1"] != "(dispatched #1)" {
			t.Errorf("c1 = %q, want unchanged", got["c1"])
		}
		if !strings.Contains(got["c2"], "Script error: second error") {
			t.Errorf("c2 = %q, want second error", got["c2"])
		}
	})
}
