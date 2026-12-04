package ccstore_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tmc/cc/ccstore"
)

func readFixtureJSON(t *testing.T, path string, dst any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, dst); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func TestEventGoldens(t *testing.T) {
	files, err := filepath.Glob("testdata/goldens/*.records.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("list golden records: %d files, %v", len(files), err)
	}
	for _, file := range files {
		name := strings.TrimSuffix(file, ".records.json")
		t.Run(filepath.Base(name), func(t *testing.T) {
			var records []json.RawMessage
			var want struct {
				Rejected bool
				Source   string
				Events   any
				Hash     string `json:"content_hash"`
			}
			readFixtureJSON(t, file, &records)
			readFixtureJSON(t, name+".expected.json", &want)
			source, events, err := ccstore.Events(records, nil)
			if want.Rejected {
				if err == nil {
					t.Fatal("invalid records accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if source != want.Source {
				t.Errorf("source = %q, want %q", source, want.Source)
			}
			// Compare the JSON values: absent properties and null timestamps
			// are observable by other readers.
			b, err := json.Marshal(events)
			if err != nil {
				t.Fatal(err)
			}
			var got any
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want.Events) {
				t.Errorf("events = %s, want %v", b, want.Events)
			}
			if h := ccstore.ContentHash(source, events, nil); h != want.Hash {
				t.Errorf("hash = %s, want %s", h, want.Hash)
			}
		})
	}
}

func TestTraceEvents(t *testing.T) {
	var tr ccstore.Trace
	readFixtureJSON(t, "testdata/objects/trace.claude-code.json", &tr)
	source, events, err := ccstore.Events(tr.Records, nil)
	if err != nil {
		t.Fatal(err)
	}
	if source != tr.Source || !reflect.DeepEqual(events, tr.Events) {
		t.Errorf("derived source or events differ from the published trace")
	}
	if h := ccstore.ContentHash(source, events, nil); h != tr.ContentHash {
		t.Errorf("hash = %s, want %s", h, tr.ContentHash)
	}
}

func TestContinuationEvents(t *testing.T) {
	records := []json.RawMessage{
		json.RawMessage(`{"role":"meta","source":"codex"}`),
		json.RawMessage(`{"role":"tool","tool_call_id":"t","content":"done","timestamp":"","size":{"chars":4,"bytes":0}}`),
	}
	for _, tt := range []struct {
		from int
		hash string
	}{
		{0, "2318c7f36b9ffac9082315f5aa0622e1738307c78dd770da45984d7cbed70b52"},
		{6, "0e2fddbd52b9356df6c3b9e4f170b15edbc90ab4fe8e07707927c2b53fc4d3e6"},
	} {
		t.Run(fmt.Sprint(tt.from), func(t *testing.T) {
			c := &ccstore.Continuation{FromRecord: tt.from}
			source, events, err := ccstore.Events(records, c)
			if err != nil {
				t.Fatal(err)
			}
			if len(events) != 1 {
				t.Fatalf("got %d events, want one", len(events))
			}
			s := events[0].Size
			if s == nil || s.Chars != 4 || s.Bytes == nil || *s.Bytes != 0 {
				t.Fatalf("size = %#v, want chars 4, bytes 0", s)
			}
			if h := ccstore.ContentHash(source, events, c); h != tt.hash {
				t.Errorf("hash = %s, want %s", h, tt.hash)
			}
		})
	}
}

func TestEventNUL(t *testing.T) {
	for _, tt := range []struct {
		name, meta, user string
		ok               bool
	}{
		{"NUL in role and source", `{"role":"m\u0000eta","source":"chat:\u0000test"}`, `{"role":"user","content":"a\u0000b\\u0000","timestamp":"2026-01-02"}`, true},
		{"NUL-only source", `{"role":"meta","source":"\u0000"}`, `{"role":"user","content":"","timestamp":""}`, false},
		{"scope with newline", `{"role":"meta","source":"chat:a\nb"}`, `{"role":"user","content":"","timestamp":""}`, false},
		{"NUL-only call ID", `{"role":"meta","source":"chat:test"}`, `{"role":"tool","tool_call_id":"\u0000","content":"x","timestamp":""}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source, events, err := ccstore.Events([]json.RawMessage{json.RawMessage(tt.meta), json.RawMessage(tt.user)}, &ccstore.Continuation{})
			if (err == nil) != tt.ok {
				t.Fatalf("Events error = %v, want success %v", err, tt.ok)
			}
			if tt.ok && (source != "chat:test" || len(events) != 1 || events[0].Text != `ab\u0000` || events[0].Timestamp == nil || *events[0].Timestamp != "2026-01-02") {
				t.Fatalf("source = %q, events = %+v", source, events)
			}
		})
	}
}

func ExampleEvents() {
	records := []json.RawMessage{
		json.RawMessage(`{"role":"meta","source":"chat:example"}`),
		json.RawMessage(`{"role":"user","content":"hello","timestamp":""}`),
	}
	source, events, err := ccstore.Events(records, nil)
	fmt.Println(source, events[0].Text, err)
	// Output: chat:example hello <nil>
}

func ExampleContentHash() {
	events := []ccstore.Event{{Role: "user", Text: "hi"}, {Role: "assistant", Text: "hello"}}
	fmt.Println(ccstore.ContentHash("synthetic", events, nil))
	// Output: e0f9a9f825174daf76abd3471b16908f88ea7b1a0b5adbde20ab9f713e938529
}

func TestEventTimestamp(t *testing.T) {
	for _, tt := range []struct {
		s     string
		valid bool
	}{
		{"2026-01-01T00:00:00+0000", true},
		{"2026-01-01T24:00:00.000Z", true},
		{"2026-01-01t00:00:00z", true},
		{"2026-01-01 00:00:00+00:00", true},
		{"Thu, 01 Jan 2026 00:00:00 GMT", true},
		{"2026-01-01T24:00:00.001Z", false},
		{"2026-01-01T1:00:00Z", false},
		{"2026-01-01T12:00:00+24:00", false},
		{"2026-01-01T12:00:00,000Z", false},
	} {
		t.Run(tt.s, func(t *testing.T) {
			user, err := json.Marshal(map[string]string{"role": "user", "content": "hi", "timestamp": tt.s})
			if err != nil {
				t.Fatal(err)
			}
			_, events, err := ccstore.Events([]json.RawMessage{json.RawMessage(`{"role":"meta","source":"chat:test"}`), user}, nil)
			if err != nil {
				t.Fatal(err)
			}
			stamp := events[0].Timestamp
			if (stamp != nil) != tt.valid || stamp != nil && *stamp != tt.s {
				t.Errorf("timestamp = %v, want original spelling if valid (%v)", stamp, tt.valid)
			}
		})
	}
}
