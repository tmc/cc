package ccotel_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccotel"
	"github.com/tmc/cc/ccusage"
)

var update = flag.Bool("update", false, "rewrite the synthetic export goldens")

type fixture struct {
	name, path, harness string
	mode                ccotel.ContentMode
}

var fixtures = []fixture{
	{"plain", "plain.jsonl", "claude-code", ccotel.None},
	{"snapshots-inline", "snapshots.jsonl", "claude-code", ccotel.Inline},
	{"snapshots-linked", "snapshots.jsonl", "claude-code", ccotel.Linked},
	{"edge", "edge.jsonl", "claude-code", ccotel.Inline},
	{"team", "team.jsonl", "claude-code", ccotel.Linked},
	{"codex", "codex/sessions/rollout-sample.jsonl", "codex", ccotel.None},
	{"gemini", "gemini/chats/session-sample.json", "gemini-cli", ccotel.None},
}

func (f fixture) read(t *testing.T) ([]cc.Entry, ccotel.Options) {
	t.Helper()
	path := filepath.Join("testdata", f.path)
	if f.harness == "gemini-cli" {
		t.Setenv("GEMINI_HOME", t.TempDir())
	}
	entries, err := cc.ReadFile(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	opts := ccotel.Options{Harness: f.harness, Content: f.mode}
	switch f.path {
	case "team.jsonl":
		opts.Subagents, err = cc.Subagents(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
	case "snapshots.jsonl":
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		opts.RawRequests = make(map[int]json.RawMessage)
		for i, line := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
			opts.RawRequests[i] = line
		}
	}
	return entries, opts
}

func export(t *testing.T, entries []cc.Entry, opts ccotel.Options) (spans, items []byte) {
	t.Helper()
	var s, i bytes.Buffer
	if err := ccotel.Export(entries, opts, &s, &i); err != nil {
		t.Fatal(err)
	}
	return s.Bytes(), i.Bytes()
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, got, 0644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("output differs from %s", path)
	}
}

func TestExportGolden(t *testing.T) {
	for _, f := range fixtures {
		t.Run(f.name, func(t *testing.T) {
			entries, opts := f.read(t)
			spans, items := export(t, entries, opts)
			golden(t, f.name+".spans.ndjson", spans)
			if f.mode == ccotel.Linked {
				golden(t, f.name+".items.ndjson", items)
			} else if len(items) != 0 {
				t.Error("unexpected item records")
			}
			again, others := export(t, entries, opts)
			if !bytes.Equal(again, spans) || !bytes.Equal(others, items) {
				t.Error("export is nondeterministic")
			}
		})
	}
}

// Decode only the envelope, IDs and attributes these assertions consume.
type span struct {
	Name, TraceID, SpanID, ParentSpanID string
	Kind                                int
	Status                              struct{ Code int }
	Links                               []struct{ TraceID, SpanID string }
	Attributes                          []struct {
		Key   string
		Value json.RawMessage
	}
}

func readSpans(t *testing.T, data []byte) []span {
	t.Helper()
	var all []span
	ids := make(map[string]bool)
	d := json.NewDecoder(bytes.NewReader(data))
	for {
		var line struct {
			ScopeSpans []struct{ Spans []span }
		}
		err := d.Decode(&line)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(line.ScopeSpans) != 1 || len(line.ScopeSpans[0].Spans) != 1 {
			t.Fatal("want one span per ResourceSpans line")
		}
		s := line.ScopeSpans[0].Spans[0]
		if id, err := hex.DecodeString(s.SpanID); err != nil || len(id) != 8 || ids[s.SpanID] {
			t.Fatalf("invalid or duplicate span ID %q", s.SpanID)
		}
		ids[s.SpanID] = true
		all = append(all, s)
	}
	return all
}

func (s span) attr(key string) json.RawMessage {
	for _, a := range s.Attributes {
		if a.Key == key {
			return a.Value
		}
	}
	return nil
}

func (s span) integer(t *testing.T, key string) int {
	t.Helper()
	var v struct{ IntValue string }
	if err := json.Unmarshal(s.attr(key), &v); err != nil {
		t.Fatalf("%s attribute %s: %v", s.Name, key, err)
	}
	n, err := strconv.Atoi(v.IntValue)
	if err != nil {
		t.Fatalf("%s attribute %s: %v", s.Name, key, err)
	}
	return n
}

func (s span) strings(t *testing.T, key string) []string {
	t.Helper()
	var v struct {
		ArrayValue struct {
			Values []struct{ StringValue string }
		}
	}
	if err := json.Unmarshal(s.attr(key), &v); err != nil {
		t.Fatalf("%s attribute %s: %v", s.Name, key, err)
	}
	var values []string
	for _, x := range v.ArrayValue.Values {
		values = append(values, x.StringValue)
	}
	return values
}

func chats(t *testing.T, all []span) []span {
	t.Helper()
	var calls []span
	for _, s := range all {
		if strings.HasPrefix(s.Name, "chat") {
			calls = append(calls, s)
		}
	}
	sort.Slice(calls, func(i, j int) bool {
		return calls[i].integer(t, "cc.call.index") < calls[j].integer(t, "cc.call.index")
	})
	return calls
}

func (s span) linksTo(other span) bool {
	for _, l := range s.Links {
		if l.SpanID == other.SpanID && l.TraceID == other.TraceID {
			return true
		}
	}
	return false
}

func named(t *testing.T, all []span, name string) span {
	t.Helper()
	for _, s := range all {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("missing span %q", name)
	return span{}
}

func TestExportUsage(t *testing.T) {
	for _, f := range fixtures {
		if f.name == "edge" || f.name == "team" {
			// These fixtures have an abandoned branch and a separate child transcript.
			continue
		}
		t.Run(f.name, func(t *testing.T) {
			entries, opts := f.read(t)
			spans, _ := export(t, entries, opts)
			got := chats(t, readSpans(t, spans))
			want := ccusage.FromEntries(f.harness, entries)
			if len(got) != len(want) || len(want) == 0 {
				t.Fatalf("chat spans %d, usage records %d", len(got), len(want))
			}
			for i, s := range got {
				r := want[i]
				in := s.integer(t, "gen_ai.usage.input_tokens")
				cr, cw := 0, 0
				if s.attr("gen_ai.usage.cache_read.input_tokens") != nil {
					cr = s.integer(t, "gen_ai.usage.cache_read.input_tokens")
				}
				if s.attr("gen_ai.usage.cache_write.input_tokens") != nil {
					cw = s.integer(t, "gen_ai.usage.cache_write.input_tokens")
				}
				out := s.integer(t, "gen_ai.usage.output_tokens")
				if in-cr-cw != r.Input || cr != r.CacheRead || cw != r.CacheCreate || out != r.Output {
					t.Errorf("call %d input/cache read/cache write/output = %d/%d/%d/%d; want %d/%d/%d/%d", i, in-cr-cw, cr, cw, out, r.Input, r.CacheRead, r.CacheCreate, r.Output)
				}
			}
		})
	}
}

func parsedJSON(t *testing.T, data []byte) any {
	t.Helper()
	var v any
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestRebuildEveryRequest(t *testing.T) {
	f := fixture{path: "snapshots.jsonl", harness: "claude-code", mode: ccotel.Linked}
	entries, opts := f.read(t)
	spans, items := export(t, entries, opts)
	archive, err := ccotel.ReadLinked(bytes.NewReader(spans), bytes.NewReader(items))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("testdata/snapshots.requests.json")
	if err != nil {
		t.Fatal(err)
	}
	var expected []json.RawMessage
	if err := json.Unmarshal(data, &expected); err != nil {
		t.Fatal(err)
	}
	all := readSpans(t, spans)
	calls := chats(t, all)
	if len(calls) != len(expected) {
		t.Fatalf("%d chat spans, want %d", len(calls), len(expected))
	}
	trace := sha256.Sum256([]byte("synthetic-snapshots"))
	byID := make(map[string]span)
	for _, s := range all {
		if s.TraceID != hex.EncodeToString(trace[:16]) {
			t.Errorf("incorrect trace ID %s", s.TraceID)
		}
		byID[s.SpanID] = s
	}
	for i, want := range expected {
		got, err := archive.Rebuild("synthetic-snapshots", i)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(parsedJSON(t, b), parsedJSON(t, want)) {
			t.Errorf("rebuilt input for call %d = %s, want %s", i, b, want)
		}
		s := calls[i]
		if !bytes.Contains(s.attr("cc.input.source"), []byte(`"captured"`)) {
			t.Errorf("call %d input source = %s, want captured", i, s.attr("cc.input.source"))
		}
		parent := byID[s.ParentSpanID]
		root := byID[parent.ParentSpanID]
		if s.Kind != 3 || parent.Name == "" || root.ParentSpanID != "" || !strings.HasPrefix(root.Name, "invoke_agent ") {
			t.Errorf("call %d hierarchy = %q -> %q -> %q", i, s.Name, parent.Name, root.Name)
		}
		if i > 0 && !s.linksTo(calls[i-1]) {
			t.Errorf("call %d lacks link to call %d", i, i-1)
		}
	}
	output := calls[0].strings(t, "cc.output.items")
	next := calls[1].strings(t, "cc.input.items")
	if len(output) != 1 || len(next) != 3 || output[0] != next[1] {
		t.Error("the first call's output was not reused in the next request")
	}
	if _, err := archive.Rebuild("synthetic-snapshots", len(expected)); err == nil {
		t.Error("missing call accepted")
	}
	if _, err := archive.Rebuild("absent", 0); err == nil {
		t.Error("missing session accepted")
	}

	// The edited request retains its first message, repeats an assistant message,
	// and includes a user message with exactly the same content as the assistant.
	hashes := calls[2].strings(t, "cc.input.items")
	if len(hashes) != 5 {
		t.Fatalf("edited request has %d references, want 5", len(hashes))
	}
	if hashes[0] != calls[0].strings(t, "cc.input.items")[0] || hashes[1] != hashes[3] || hashes[1] == hashes[2] {
		t.Error("message identity did not preserve roles, repeats and prefix")
	}
	if !bytes.Contains(calls[3].attr("gen_ai.conversation.compacted"), []byte("true")) {
		t.Error("first post-compaction call lacks marker")
	}
	// A captured request can differ from its transcript. Check that request
	// items remain shared across calls, independent of the entry stream.
	var requestItems bytes.Buffer
	for _, row := range bytes.Split(bytes.TrimSpace(items), []byte("\n")) {
		var item struct{ Type string }
		if err := json.Unmarshal(row, &item); err != nil {
			t.Fatal(err)
		}
		if item.Type != "entry" {
			requestItems.Write(row)
		}
	}
	if got := bytes.Count(requestItems.Bytes(), []byte("private result")); got != 1 {
		t.Errorf("tool result payload appears %d times, want once", got)
	}
	if got := bytes.Count(requestItems.Bytes(), []byte("private token")); got != 1 {
		t.Errorf("tool arguments appear %d times, want once", got)
	}
	if got := bytes.Count(requestItems.Bytes(), []byte("private amber")); got != 1 {
		t.Errorf("shared prompt appears %d times, want once", got)
	}
	tool := named(t, all, "execute_tool Lookup")
	result := named(t, all, "tool_result")
	if tool.ParentSpanID != calls[0].SpanID || !result.linksTo(tool) || result.attr("cc.item.hash") == nil {
		t.Error("missing call, tool or tool-result edge")
	}
}

func TestContentModes(t *testing.T) {
	f := fixture{path: "snapshots.jsonl", harness: "claude-code"}
	entries, opts := f.read(t)
	for _, mode := range []ccotel.ContentMode{"", ccotel.Inline, ccotel.Linked} {
		opts.Content = mode
		spans, items := export(t, entries, opts)
		switch mode {
		case "":
			for _, word := range []string{"private ", "gen_ai.input.messages", "gen_ai.output.messages", "gen_ai.tool.call.arguments", "gen_ai.tool.call.result", "cc.input.items", "cc.output.items"} {
				if bytes.Contains(spans, []byte(word)) {
					t.Errorf("default spans leak %q", word)
				}
			}
			if len(items) != 0 {
				t.Error("default emitted items")
			}
		case ccotel.Linked:
			if bytes.Contains(spans, []byte("private ")) || bytes.Contains(spans, []byte("gen_ai.input.messages")) {
				t.Error("linked spans copied content")
			}
			if !bytes.Contains(items, []byte("private ")) {
				t.Error("linked item stream lacks content")
			}
		case ccotel.Inline:
			for _, s := range chats(t, readSpans(t, spans)) {
				if !bytes.Contains(s.attr("gen_ai.input.messages"), []byte("arrayValue")) || !bytes.Contains(s.attr("gen_ai.output.messages"), []byte("kvlistValue")) {
					t.Error("inline messages lack structured OTLP attributes")
				}
			}
		}
	}
}

func TestSubagentLinks(t *testing.T) {
	f := fixture{path: "team.jsonl", harness: "claude-code", mode: ccotel.Linked}
	entries, opts := f.read(t)
	spans, _ := export(t, entries, opts)
	all := readSpans(t, spans)
	task := named(t, all, "execute_tool Task")
	child := named(t, all, "invoke_agent counter")
	if child.ParentSpanID != task.SpanID || !child.linksTo(task) {
		t.Error("child lacks verified Task parent and link")
	}
	calls := chats(t, all)
	if len(calls) != 3 {
		t.Fatalf("%d calls in shared session, want 3", len(calls))
	}
	for i, call := range calls {
		if !bytes.Contains(call.attr("cc.input.source"), []byte(`"transcript"`)) {
			t.Errorf("call %d lacks transcript provenance", i)
		}
		if i > 0 && !call.linksTo(calls[i-1]) {
			t.Errorf("call %d lacks link to previous call in shared session", i)
		}
	}
}

func TestActiveForkAndREPL(t *testing.T) {
	f := fixture{path: "edge.jsonl", harness: "claude-code", mode: ccotel.Inline}
	entries, opts := f.read(t)
	spans, _ := export(t, entries, opts)
	all := readSpans(t, spans)
	outer := named(t, all, "execute_tool REPL")
	inner := named(t, all, "execute_tool InspectPixel")
	if inner.ParentSpanID != outer.SpanID {
		t.Error("virtual call lacks REPL parent")
	}
	if bytes.Contains(spans, []byte("An abandoned answer")) {
		t.Error("abandoned branch was exported")
	}
	if !bytes.Contains(spans, []byte("image/png")) {
		t.Error("missing inline image")
	}
	for _, s := range chats(t, all) {
		if s.Status.Code == 2 {
			return
		}
	}
	t.Error("missing API error span")
}

func TestUnansweredPrompt(t *testing.T) {
	opts := ccotel.Options{Content: ccotel.Linked}
	entries := []cc.Entry{{Type: "user", SessionID: "incomplete", Message: &cc.Message{Role: "user", Content: json.RawMessage(`"unanswered"`)}}}
	spans, items := export(t, entries, opts)
	if got := len(chats(t, readSpans(t, spans))); got != 0 {
		t.Fatalf("unanswered prompt produced %d calls", got)
	}
	var item struct {
		Role, Type string
		Content    struct{ Content string }
	}
	if err := json.NewDecoder(bytes.NewReader(items)).Decode(&item); err != nil {
		t.Fatal(err)
	}
	if item.Type != "message" || item.Role != "user" || item.Content.Content != "unanswered" {
		t.Fatalf("wrong unanswered item: %+v", item)
	}
}

func TestCollidingEntryIDs(t *testing.T) {
	entries := []cc.Entry{
		{Type: "assistant", SessionID: "collision", UUID: "entry#1", Message: &cc.Message{Role: "assistant", ID: "response-one", Content: json.RawMessage(`"a"`)}},
		{Type: "assistant", SessionID: "collision", Message: &cc.Message{Role: "assistant", ID: "response-two", Content: json.RawMessage(`"b"`)}},
	}
	data, _ := export(t, entries, ccotel.Options{})
	calls := chats(t, readSpans(t, data))
	if len(calls) != 2 || calls[1].SpanID == calls[0].SpanID || !calls[1].linksTo(calls[0]) {
		t.Fatal("colliding transcript IDs lost a request or predecessor")
	}
}
