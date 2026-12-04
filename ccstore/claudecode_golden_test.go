package ccstore_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccstore"
)

// The native pairs were published by seshi for its Claude Code adapter. Its
// expected.json files include the output of its redaction stage. Only the
// basic transcript contains credentials, both invented for that fixture.
func TestFromClaudeCodeGoldens(t *testing.T) {
	const dir = "testdata/claudecode/"
	for _, name := range []string{"basic", "compaction", "queued-input", "task-notification", "usage"} {
		t.Run(name, func(t *testing.T) {
			base := "claude-" + name
			data, err := os.ReadFile(dir + "transcripts/" + base + ".claude-code.jsonl")
			if err != nil {
				t.Fatal(err)
			}
			if name == "basic" {
				// The golden describes a redacted transcript. Supply the
				// same text to the normalizer on the cc side.
				data = bytes.ReplaceAll(data, []byte("hunter2secretvalue42"), []byte("[redacted:credential]"))
				data = bytes.ReplaceAll(data, []byte("ghp_abcdefghijklmnopqrstuvwxyz012345"), []byte("[redacted:github-token]"))
			}
			entries, err := cc.ReadAll(t.Context(), bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			trace, err := ccstore.FromClaudeCode(entries)
			if err != nil {
				t.Fatal(err)
			}
			wire, err := json.Marshal(trace)
			if err != nil {
				t.Fatal(err)
			}
			if err := ccstore.Check(wire); err != nil {
				t.Fatal(err)
			}

			var records []any
			var want ccstore.Trace
			readFixtureJSON(t, dir+"goldens/"+base+".records.json", &records)
			readFixtureJSON(t, dir+"goldens/"+base+".expected.json", &want)
			compareClaudeJSON(t, "records", trace.Records, records)
			compareClaudeJSON(t, "events", trace.Events, want.Events)
			compareClaudeJSON(t, "llm_calls", trace.LLMCalls, want.LLMCalls)
			compareClaudeJSON(t, "started_at", trace.StartedAt, want.StartedAt)
			compareClaudeJSON(t, "ended_at", trace.EndedAt, want.EndedAt)
			metadata := maps.Clone(trace.Metadata)
			delete(metadata, "cc")
			delete(metadata, "normalizer")
			compareClaudeJSON(t, "metadata", metadata, want.Metadata)
			if trace.Source != want.Source || trace.Format != "claude-code" {
				t.Errorf("source = %q, format = %q", trace.Source, trace.Format)
			}
			if trace.ContentHash != want.ContentHash {
				t.Errorf("content_hash = %s, want %s", trace.ContentHash, want.ContentHash)
			}
			if name == "basic" {
				var object ccstore.Trace
				readFixtureJSON(t, "testdata/objects/trace.claude-code.json", &object)
				if trace.ContentHash != object.ContentHash {
					t.Errorf("content_hash = %s, want published trace hash %s", trace.ContentHash, object.ContentHash)
				}
			}
		})
	}
}

func compareClaudeJSON(t *testing.T, field string, got, want any) {
	t.Helper()
	value := func(v any) any {
		t.Helper()
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var decoded any
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatal(err)
		}
		return decoded
	}
	if g, w := value(got), value(want); !reflect.DeepEqual(g, w) {
		t.Errorf("%s = %v, want %v", field, g, w)
	}
}

// Seshi's generic text records can also be expressed as native Claude Code
// messages. Only a Claude Code source can reproduce a source-dependent hash.
func TestFromClaudeCodeTextGoldens(t *testing.T) {
	for _, name := range []string{"edge-unicode", "edge-whitespace"} {
		t.Run(name, func(t *testing.T) {
			base := "testdata/goldens/" + name
			var records []struct {
				Role      string
				Content   json.RawMessage
				Timestamp time.Time
			}
			var want ccstore.Trace
			readFixtureJSON(t, base+".records.json", &records)
			readFixtureJSON(t, base+".expected.json", &want)
			var entries []cc.Entry
			for _, r := range records[1:] {
				entries = append(entries, cc.Entry{
					Type: r.Role, SessionID: "synthetic", Timestamp: r.Timestamp,
					Message: &cc.Message{Role: r.Role, Content: r.Content},
				})
			}
			trace, err := ccstore.FromClaudeCode(entries)
			if err != nil {
				t.Fatal(err)
			}
			compareClaudeJSON(t, "events", trace.Events, want.Events)
			if want.Source == trace.Source && trace.ContentHash != want.ContentHash {
				t.Errorf("content_hash = %s, want %s", trace.ContentHash, want.ContentHash)
			}
		})
	}
}

// The first seven events of this records-only golden have native Claude Code
// counterparts. The native adapter also measures its three tool results.
func TestFromClaudeCodeAssistantShapes(t *testing.T) {
	var want ccstore.Trace
	readFixtureJSON(t, "testdata/goldens/edge-assistant-shapes.expected.json", &want)
	ts := time.Date(2026, 9, 1, 0, 0, 1, 0, time.UTC)
	var entries []cc.Entry
	for _, row := range []struct {
		role, content string
	}{
		{"user", `"go"`},
		{"assistant", `[]`},
		{"assistant", `[{"type":"text","text":"answer after empty calls"}]`},
		{"assistant", `[{"type":"text","text":""}]`},
		{"assistant", `[{"type":"tool_use","id":"c1","name":"Bash","input":{"command":"ls -la"}},{"type":"tool_use","id":"c2","name":"Read","input":{"file_path":"/a/b.ts"}}]`},
		{"user", `[{"type":"tool_result","tool_use_id":"c2","content":"second first","is_error":false}]`},
		{"user", `[{"type":"tool_result","tool_use_id":"c1","content":"total 0","is_error":true}]`},
		{"user", `[{"type":"tool_result","tool_use_id":"unknown","content":"orphan"}]`},
	} {
		entries = append(entries, cc.Entry{Type: row.role, SessionID: "shapes", Timestamp: ts,
			Message: &cc.Message{Role: row.role, Content: json.RawMessage(row.content)}})
		ts = ts.Add(time.Second)
	}
	trace, err := ccstore.FromClaudeCode(entries)
	if err != nil {
		t.Fatal(err)
	}
	events := want.Events[:7]
	for i, chars := range []int{12, 7, 6} {
		events[4+i].Size = &ccstore.ToolResultSize{Chars: chars}
	}
	compareClaudeJSON(t, "events", trace.Events, events)
}
