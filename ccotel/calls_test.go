package ccotel

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"testing"

	"github.com/tmc/cc"
)

func TestTranscriptBlobs(t *testing.T) {
	entry := func(role, id, content string) cc.Entry {
		return cc.Entry{Type: role, Message: &cc.Message{Role: role, ID: id, Content: json.RawMessage(content)}}
	}
	entries := []cc.Entry{
		entry("user", "", `"<go>&\u2028"`),
		{Type: "api-request"},
		entry("user", "", `[{"type":"tool_result","content":{"\ue000":1,"\ud800\udc00":2,"text":"abc\n"},"tool_use_id":"x","cache_control":{"type":"ephemeral"}}]`),
		entry("assistant", "a", `"one"`),
		entry("assistant", "a", `"two"`),
	}
	// Native digests independently calculated with Node crypto/JSON.stringify.
	want := map[string]bool{
		"7dd904637b6b4736b9d94f1387ab34613b4738fe68ea073a85a1f37e865c4317": true,
		"499e58ef68cdb74acf84bbcd32c72c1eba88912d820e9f2943330325553383f4": true,
		"7ab27db91d6fc7098101049fbc04f0dcb386df7bf1c213a8b894ba3bdadc44c8": true,
		"6361f8ddb436f75c9e258568b55191e5a8ec0ed6713b2b8373bb2256f2aabd5c": true,
	}
	found := transcriptBlobs(entries, want)
	for digest := range want {
		msg := found[digest]
		sum := sha256.Sum256(msg)
		if !json.Valid(msg) || hex.EncodeToString(sum[:]) != digest {
			t.Errorf("missing or invalid native blob %s", digest)
		}
	}
	entries[4].Message.ID = "b"
	found = transcriptBlobs(entries, want)
	if found["6361f8ddb436f75c9e258568b55191e5a8ec0ed6713b2b8373bb2256f2aabd5c"] != nil {
		t.Error("joined distinct assistant responses")
	}
}

func replayFixture(t *testing.T, lines ...string) ([]cc.Entry, map[int]json.RawMessage) {
	t.Helper()
	entries := make([]cc.Entry, len(lines))
	rows := make(map[int]json.RawMessage)
	for i, line := range lines {
		rows[i] = json.RawMessage(line)
		if err := json.Unmarshal(rows[i], &entries[i]); err != nil {
			t.Fatal(err)
		}
		if entries[i].SessionID == "" {
			entries[i].SessionID = "synthetic"
		}
	}
	return entries, rows
}

func TestOverlappingRequests(t *testing.T) {
	entries, raw := replayFixture(t,
		`{"type":"api-request-blob","hash":"h1","message":{"role":"user","content":"first"}}`,
		`{"type":"api-request-blob","hash":"h2","message":{"role":"user","content":"second"}}`,
		`{"type":"api-request","id":"r1","keep":0,"tail":["h1"]}`,
		`{"type":"api-request","id":"r2","keep":0,"tail":["h2"]}`,
		`{"type":"assistant","uuid":"a2","requestRef":"r2","message":{"id":"second","role":"assistant","content":"two"}}`,
		`{"type":"assistant","uuid":"a1","requestRef":"r1","message":{"id":"first","role":"assistant","content":"one"}}`,
	)
	calls, err := extractCalls(entries, "claude", raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0].RequestEntry != 3 || calls[1].RequestEntry != 2 || !calls[0].Captured || !calls[1].Captured {
		t.Fatalf("wrong request pairing: %+v", calls)
	}
	var spans, items bytes.Buffer
	if err := Export(entries, Options{Harness: "claude", Content: Linked, RawRequests: raw}, &spans, &items); err != nil {
		t.Fatal(err)
	}
	archive, err := ReadLinked(&spans, &items)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"first", "second"} {
		in, err := archive.Rebuild("synthetic", i)
		if err != nil {
			t.Fatal(err)
		}
		if len(in) != 1 {
			t.Fatalf("call %d: %d messages", i, len(in))
		}
		var m cc.Message
		if err := json.Unmarshal(in[0], &m); err != nil {
			t.Fatal(err)
		}
		if m.TextContent() != want {
			t.Errorf("call %d: got %s want %q", i, in[0], want)
		}
	}
}

func TestCaptureEvidence(t *testing.T) {
	const blob = `{"type":"api-request-blob","hash":"h","message":{"role":"user","content":[{"type":"text","text":"recorded"}],"name":"extra-field"}}`
	const req = `{"type":"api-request","id":"r1","keep":0,"tail":["h"]}`
	const answer = `{"type":"assistant","uuid":"a","requestRef":"r1","message":{"id":"m1","role":"assistant","content":"one"}}`
	tests := []struct {
		name            string
		request, answer string
		dropBlob        bool
		captured        bool
	}{
		{"raw", req, answer, false, true},
		{"missing native blob", req, answer, true, false},
		{"missing base", `{"type":"api-request","id":"r1","base":"absent","keep":1,"tail":["h"]}`, answer, false, false},
		{"missing hash", `{"type":"api-request","id":"r1","keep":0,"tail":["absent"]}`, answer, false, false},
		{"cut input", `{"type":"api-request","id":"r1","keep":0,"tail":["h"],"cut":{"messages":[0]}}`, answer, false, false},
		{"hook changed", req, `{"type":"assistant","requestHookChanged":{"record":"r1","what":["messages"]},"message":{"role":"assistant","content":"one"}}`, false, false},
		{"position only", req, `{"type":"assistant","message":{"role":"assistant","content":"one"}}`, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entries, raw := replayFixture(t, blob, tt.request, tt.answer)
			if tt.dropBlob {
				delete(raw, 0)
			}
			got, err := extractCalls(entries, "claude", raw)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Captured != tt.captured {
				t.Fatalf("got %+v, want captured=%v", got, tt.captured)
			}
			if tt.captured && (len(got[0].Input) != 1 || !bytes.Contains(got[0].Input[0], []byte(`"name":"extra-field"`))) {
				t.Errorf("missing original message field: %s", got[0].Input)
			}
		})
	}
}

func TestCodexParallelToolResponse(t *testing.T) {
	entries, _ := replayFixture(t,
		`{"type":"system","isMeta":true,"message":{"role":"developer","content":"instructions"}}`,
		`{"type":"user","message":{"role":"user","content":"prompt"}}`,
		`{"type":"assistant","message":{"id":"c1","role":"assistant","content":[{"type":"tool_use","id":"c1","name":"One","input":{}}]}}`,
		`{"type":"assistant","message":{"id":"c2","role":"assistant","content":[{"type":"tool_use","id":"c2","name":"Two","input":{}}],"usage":{"input_tokens":10,"cache_read_input_tokens":2,"output_tokens":3}}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"one"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":"done","usage":{"input_tokens":20,"output_tokens":5}}}`,
	)
	calls, err := extractCalls(entries, "codex", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 {
		t.Fatalf("got %d calls, want 2", len(calls))
	}
	c := calls[0]
	if !slices.Equal(c.Entries, []int{2, 3}) || len(c.Input) != 2 || c.Usage == nil || c.Usage.Input != 8 || c.Usage.CacheRead != 2 || c.Turn != 1 {
		t.Fatalf("first call %+v", c)
	}
	if !bytes.Contains(c.Input[0], []byte(`"role":"developer"`)) || len(c.Output) != 1 || !bytes.Contains(c.Output[0], []byte(`"id":"c2"`)) {
		t.Errorf("incomplete response or developer input: input %s output %s", c.Input, c.Output)
	}
	if c.Captured {
		t.Error("claimed raw request for Codex projection")
	}
}

func TestRequestOnlyPrompts(t *testing.T) {
	entries, raw := replayFixture(t,
		`{"type":"api-request-blob","hash":"h1","message":{"role":"user","content":"first"}}`,
		`{"type":"api-request-blob","hash":"h2","message":{"role":"user","content":"second"}}`,
		`{"type":"api-request","id":"r1","keep":0,"tail":["h1"]}`,
		`{"type":"assistant","requestRef":"r1","message":{"id":"a","role":"assistant","content":"answer"}}`,
		`{"type":"api-request","id":"r2","base":"r1","keep":1,"tail":["h2"]}`,
		`{"type":"assistant","requestRef":"r2","message":{"id":"b","role":"assistant","content":"answer"}}`,
		`{"type":"api-request","id":"r3","base":"r2","keep":2,"tail":[]}`,
		`{"type":"assistant","requestRef":"r3","message":{"id":"c","role":"assistant","content":"retry"}}`,
	)
	calls, err := extractCalls(entries, "claude", raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 3 || calls[0].Turn != 2 || calls[1].Turn != 4 || calls[2].Turn != 4 {
		t.Fatalf("request-only turns: %+v", calls)
	}
}
