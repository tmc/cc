package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccotel"
	"github.com/tmc/cc/ccusage"
	"github.com/tmc/cc/internal/otlpwire"
)

// These records have no corresponding GenAI messages. In particular a queue can
// contain exactly the same operation twice, and both occurrences must survive.
const metadataSession = `{"type":"attachment","uuid":"a","sessionId":"metadata","attachment":{"type":"sample","details":{"z":9007199254740993,"a":2}}}
{"type":"file-history-snapshot","uuid":"s","sessionId":"metadata","snapshot":{"version":2,"files":["sample.go"]},"isSnapshotUpdate":true}
{"type":"progress","uuid":"p","sessionId":"metadata","data":{"z":"last","a":"first"}}
{"type":"queue-operation","sessionId":"metadata","operation":"enqueue","content":"synthetic event"}
{"type":"queue-operation","sessionId":"metadata","operation":"enqueue","content":"synthetic event"}
`

func TestLinkedImportRoundTrip(t *testing.T) {
	t.Setenv("GEMINI_HOME", t.TempDir())
	fixtures := filepath.Join("..", "..", "ccotel", "testdata")
	metadata := filepath.Join(t.TempDir(), "metadata.jsonl")
	if err := os.WriteFile(metadata, []byte(metadataSession), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, path string }{
		{"plain", filepath.Join(fixtures, "plain.jsonl")},
		{"snapshots", filepath.Join(fixtures, "snapshots.jsonl")},
		{"fork-and-virtual-tools", filepath.Join(fixtures, "edge.jsonl")},
		{"subagent", filepath.Join(fixtures, "team.jsonl")},
		{"codex", filepath.Join(fixtures, "codex", "sessions", "rollout-sample.jsonl")},
		{"gemini", filepath.Join(fixtures, "gemini", "chats", "session-sample.json")},
		{"metadata", metadata},
	} {
		t.Run(tt.name, func(t *testing.T) {
			want, err := cc.ReadFile(t.Context(), tt.path)
			if err != nil || len(want) == 0 {
				t.Fatalf("read transcript: %d entries, err %v", len(want), err)
			}
			if tt.name == "subagent" {
				children, err := cc.Subagents(t.Context(), tt.path)
				if err != nil || len(children) != 1 || len(children[0].Entries) == 0 {
					t.Fatalf("read subagents: %d children, err %v", len(children), err)
				}
				want = append(want, children[0].Entries...)
			}
			dir := filepath.Join(t.TempDir(), "export")
			if err := run([]string{"-content", "linked", "-o", dir, tt.path}, io.Discard); err != nil {
				t.Fatal(err)
			}
			got, err := cc.ReadFile(t.Context(), filepath.Join(dir, "spans.ndjson"))
			if err != nil {
				t.Fatal(err)
			}
			checkEntries(t, got, want)
		})
	}
}

func TestLinkedImportDamagedItems(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "metadata.jsonl")
	if err := os.WriteFile(path, []byte(metadataSession), 0600); err != nil {
		t.Fatal(err)
	}
	for _, damage := range []string{"remove-row", "wrong-hash", "malformed-json", "missing-file"} {
		t.Run(damage, func(t *testing.T) {
			out := filepath.Join(dir, damage)
			if err := run([]string{"-content", "linked", "-o", out, path}, io.Discard); err != nil {
				t.Fatal(err)
			}
			items := filepath.Join(out, "items.ndjson")
			data := readPrivateFile(t, items)
			switch damage {
			case "remove-row":
				_, tail, ok := bytes.Cut(data, []byte("\n"))
				if !ok {
					t.Fatal("no item to remove")
				}
				if err := os.WriteFile(items, tail, 0600); err != nil {
					t.Fatal(err)
				}
			case "wrong-hash":
				data = bytes.Replace(data, []byte("synthetic event"), []byte("changed event"), 1)
				if !bytes.Contains(data, []byte("changed event")) {
					t.Fatal("no queue item to change")
				}
				if err := os.WriteFile(items, data, 0600); err != nil {
					t.Fatal(err)
				}
			case "malformed-json":
				if err := os.WriteFile(items, append(data, '{'), 0600); err != nil {
					t.Fatal(err)
				}
			case "missing-file":
				if err := os.Remove(items); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := cc.ReadFile(t.Context(), filepath.Join(out, "spans.ndjson")); err == nil || len(got) != 0 {
				t.Fatalf("damaged items: read %d entries, err %v", len(got), err)
			}
		})
	}
}

func checkEntries(t *testing.T, got, want []cc.Entry) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("read %d entries, want %d", len(got), len(want))
	}
	for i := range want {
		w, err := json.Marshal(want[i])
		if err != nil {
			t.Fatal(err)
		}
		g, err := json.Marshal(got[i])
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(g, w) {
			t.Errorf("entry %d\n got %s\nwant %s", i, g, w)
		}
	}
}

func TestLinkedImportInterleavedAgents(t *testing.T) {
	entries := []cc.Entry{
		{Type: "progress", SessionID: "ordered", UUID: "a"},
		{Type: "progress", SessionID: "ordered", UUID: "b", AgentID: "side", IsSidechain: true},
		{Type: "attachment", SessionID: "ordered", UUID: "c", Attachment: &cc.Attachment{Type: "goal_status", Condition: "fixture"}},
		{Type: "progress", SessionID: "ordered", UUID: "d", AgentID: "side", IsSidechain: true},
	}
	for _, childID := range []string{"ordered", "another-conversation"} {
		t.Run(childID, func(t *testing.T) {
			rows := slices.Clone(entries)
			rows[1].SessionID, rows[3].SessionID = childID, childID
			var spans, items bytes.Buffer
			if err := ccotel.Export(rows, ccotel.Options{Content: ccotel.Linked}, &spans, &items); err != nil {
				t.Fatal(err)
			}
			checkEntries(t, importStreams(t, spans.Bytes(), items.Bytes()), rows)
		})
	}
}

func TestLinkedImportLegacy(t *testing.T) {
	// Earlier linked exports have message and tool items for each call, with
	// no transcript entries. Their prompt, response and usage are recoverable.
	var spans, items, oldSpans, oldItems bytes.Buffer
	path := filepath.Join("..", "..", "ccotel", "testdata", "plain.jsonl")
	if err := ccotel.ExportFile(t.Context(), path, ccotel.Linked, &spans, &items); err != nil {
		t.Fatal(err)
	}
	entryAttr := func(kv otlpwire.KeyValue) bool {
		return kv.Key == "cc.entry.version" || kv.Key == "cc.entry.items"
	}
	for line := range bytes.Lines(spans.Bytes()) {
		var rs otlpwire.ResourceSpans
		if err := json.Unmarshal(line, &rs); err != nil {
			t.Fatal(err)
		}
		rs.Resource.Attributes = slices.DeleteFunc(rs.Resource.Attributes, entryAttr)
		for _, scope := range rs.ScopeSpans {
			for i := range scope.Spans {
				span := &scope.Spans[i]
				span.Attributes = slices.DeleteFunc(span.Attributes, entryAttr)
			}
		}
		if err := json.NewEncoder(&oldSpans).Encode(rs); err != nil {
			t.Fatal(err)
		}
	}
	for line := range bytes.Lines(items.Bytes()) {
		var item struct{ Type string }
		if err := json.Unmarshal(line, &item); err != nil {
			t.Fatal(err)
		}
		if item.Type != "entry" {
			oldItems.Write(line)
		}
	}
	entries := importStreams(t, oldSpans.Bytes(), oldItems.Bytes())
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want prompt and response", len(entries))
	}
	in, out := entries[0].Message, entries[1].Message
	if in == nil || in.Role != "user" || in.TextContent() != "private question" {
		t.Errorf("prompt = %+v", in)
	}
	if out == nil || out.Role != "assistant" || out.TextContent() != "private answer" || out.ID != "plain-reply" {
		t.Fatalf("response = %+v", out)
	}
	if u := out.Usage; u == nil || u.InputTokens != 5 || u.CacheReadInputTokens != 3 || u.CacheCreationInputTokens != 2 || u.OutputTokens != 4 {
		t.Errorf("response usage = %+v", u)
	}
}

func importStreams(t *testing.T, spans, items []byte) []cc.Entry {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "spans.ndjson")
	if err := os.WriteFile(path, spans, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "items.ndjson"), items, 0600); err != nil {
		t.Fatal(err)
	}
	entries, err := cc.ReadFile(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// Linked archives keep each native entry as JSON, including the provider's
// convention for input counts. Both the spans and the entries used by ccusage
// must describe the same prompt after each export.
func TestLinkedImportUsage(t *testing.T) {
	t.Setenv("GEMINI_HOME", t.TempDir())
	fixtures := filepath.Join("..", "..", "ccotel", "testdata")
	type counts struct{ input, read, write, output int }
	for _, tt := range []struct {
		name, path string
		want       []counts // input includes cache tokens, as on a GenAI span.
	}{
		{"codex", filepath.Join(fixtures, "codex/sessions/rollout-sample.jsonl"), []counts{{51, 27, 12, 7}}},
		{"gemini", filepath.Join(fixtures, "gemini/chats/session-sample.json"), []counts{{60, 32, 0, 9}, {69, 44, 0, 4}}},
		{"measured-completions", measuredCompletions(t), []counts{{3, 0, 0, 0}, {3, 0, 0, 1}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := tt.path
			for i, mode := range []string{"linked", "linked", "none"} {
				dir := filepath.Join(t.TempDir(), "export")
				if err := run([]string{"-content", mode, "-o", dir, path}, io.Discard); err != nil {
					t.Fatalf("export %d: %v", i+1, err)
				}
				path = filepath.Join(dir, "spans.ndjson")
				var reported []counts
				for line := range bytes.Lines(readPrivateFile(t, path)) {
					var rs otlpwire.ResourceSpans
					if err := json.Unmarshal(line, &rs); err != nil {
						t.Fatal(err)
					}
					if len(rs.ScopeSpans) != 1 || len(rs.ScopeSpans[0].Spans) != 1 {
						t.Fatal("expected one span per export row")
					}
					attrs := make(map[string]any)
					for _, kv := range rs.ScopeSpans[0].Spans[0].Attributes {
						attrs[kv.Key] = kv.Value.Value()
					}
					if attrs["gen_ai.operation.name"] != "chat" {
						continue
					}
					tokenCount := func(name string) int {
						n, ok := attrs["gen_ai.usage."+name].(int64)
						if !ok {
							t.Fatalf("export %d: missing count %s", i+1, name)
						}
						return int(n)
					}
					reported = append(reported, counts{
						tokenCount("input_tokens"), tokenCount("cache_read.input_tokens"),
						tokenCount("cache_write.input_tokens"), tokenCount("output_tokens"),
					})
				}
				if !slices.Equal(reported, tt.want) {
					t.Errorf("export %d: span counts %+v, want %+v", i+1, reported, tt.want)
				}
				entries, err := cc.ReadFile(t.Context(), path)
				if err != nil {
					t.Fatal(err)
				}
				var imported []counts
				for _, r := range ccusage.FromEntries("otlp", entries) {
					if r.OutputEstimated {
						t.Errorf("export %d: output count marked as estimated", i+1)
					}
					imported = append(imported, counts{r.Context(), r.CacheRead, r.CacheCreate, r.Output})
				}
				if !slices.Equal(imported, tt.want) {
					t.Errorf("export %d: imported counts %+v, want %+v", i+1, imported, tt.want)
				}
			}
		})
	}
}

func measuredCompletions(t *testing.T) string {
	t.Helper()
	var data bytes.Buffer
	for i, output := range []int{0, 1} {
		span := otlpwire.Span{
			Name: "chat meter", TraceID: "abcdef00000000000000000000000000",
			SpanID: fmt.Sprintf("%016x", i+1), EndTimeUnixNano: uint64(i + 1),
			Attributes: []otlpwire.KeyValue{
				otlpwire.Attr("gen_ai.operation.name", "chat"),
				otlpwire.Attr("gen_ai.request.model", "meter"),
				otlpwire.Attr("gen_ai.conversation.id", "measured"),
				otlpwire.Attr("gen_ai.response.id", fmt.Sprintf("answer-%d", i)),
				otlpwire.Attr("gen_ai.usage.input_tokens", 3),
				otlpwire.Attr("gen_ai.usage.output_tokens", output),
				otlpwire.Attr("gen_ai.output.messages", []any{map[string]any{
					"role": "assistant", "parts": []any{map[string]any{"type": "text", "content": "Synthetic response with multiple tokens."}},
				}}),
			},
		}
		row := otlpwire.ResourceSpans{ScopeSpans: []otlpwire.ScopeSpans{{Spans: []otlpwire.Span{span}}}}
		if err := json.NewEncoder(&data).Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "small.otlp.json")
	if err := os.WriteFile(path, data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
