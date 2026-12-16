package opencoderead_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccusage"
	"github.com/tmc/cc/internal/opencoderead"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("../../testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func sameJSON(t *testing.T, a, b []byte) {
	t.Helper()
	parse := func(raw []byte) any {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		var value any
		if err := d.Decode(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	if !reflect.DeepEqual(parse(a), parse(b)) {
		t.Errorf("native JSON changed\n%s\nwant\n%s", a, b)
	}
}

func TestRoundTrip(t *testing.T) {
	for _, tt := range []struct {
		name             string
		models           []string
		requests, tokens int
	}{
		{"opencode-v1.json", []string{"alpha", "beta"}, 2, 89},
		{"opencode-v2.json", []string{"local/alpha", "local/beta"}, 3, 348},
		{"opencode-run.jsonl", nil, 2, 230},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join("../../testdata", tt.name)
			if got := cc.Harness(path); got != "opencode" {
				t.Fatalf("Harness = %q, want opencode", got)
			}
			entries, err := cc.ReadFile(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			s := cc.Summarize(path, entries)
			if !slices.Equal(s.ModelHistory, tt.models) {
				t.Fatalf("models %v, want %v", s.ModelHistory, tt.models)
			}
			records := ccusage.FromEntries("opencode", entries)
			total := 0
			for _, r := range records {
				total += r.Total()
				if r.RequestID == "" {
					t.Error("missing request ID")
				}
			}
			if len(records) != tt.requests || total != tt.tokens {
				t.Errorf("usage = %d requests, %d tokens, want %d, %d", len(records), total, tt.requests, tt.tokens)
			}
			var normalized, raw bytes.Buffer
			enc := json.NewEncoder(&normalized)
			for _, e := range entries {
				if err := enc.Encode(e); err != nil {
					t.Fatal(err)
				}
			}
			again, err := cc.ReadAll(t.Context(), &normalized)
			if err != nil {
				t.Fatal(err)
			}
			if err := opencoderead.WriteExport(&raw, again); err != nil {
				t.Fatal(err)
			}
			want := fixture(t, tt.name)
			if strings.HasSuffix(tt.name, ".jsonl") {
				if !bytes.Equal(raw.Bytes(), want) {
					t.Errorf("run events changed\n%s", raw.Bytes())
				}
			} else {
				sameJSON(t, raw.Bytes(), want)
			}
			fromReader, err := cc.ReadAll(t.Context(), bytes.NewReader(want))
			if err != nil || !reflect.DeepEqual(entries, fromReader) {
				t.Errorf("stdin differs from file: %v", err)
			}
		})
	}
}

func TestV2(t *testing.T) {
	entries, err := opencoderead.ReadExport(t.Context(), fixture(t, "opencode-v2.json"))
	if err != nil || len(entries) != 10 {
		t.Fatalf("got %d entries: %v", len(entries), err)
	}
	if entries[0].CWD != "/work" || entries[1].CustomTitle != "An example" {
		t.Error("missing metadata")
	}
	m := entries[3].Message
	uses, results := m.ToolUses(), m.ToolResults()
	if len(uses) != 1 || uses[0].Name != "Read" || uses[0].InputPath() != "sample.txt" || len(results) != 1 || results[0].ToolUseID != uses[0].ID || results[0].Content != "line one\nline two" {
		t.Errorf("tool = %v, results = %v", uses, results)
	}
	if e := entries[6]; e.Subtype != "model_switch" || e.TurnModel != "local/beta" || e.Message != nil {
		t.Errorf("switch: %+v", e)
	}
	if entries[9].Operation != "succeeded" {
		t.Error("missing idle outcome")
	}
}

func TestMoveAndAttachments(t *testing.T) {
	const raw = `{"info":{"id":"ses_files","location":{"directory":"/new"}},"messages":[
	{"id":"msg_a","type":"user","text":"Check","files":[
		{"name":"data.txt","data":"aGk=","mime":"text/plain","source":{"type":"inline"}},
		{"name":"view.png","uri":"media:123","mime":"image/png"}]},
	{"id":"msg_b","type":"location-switched","location":{"directory":"/new"},"previous":{"location":{"directory":"/old"}}},
	{"id":"msg_c","type":"assistant","model":{"id":"alpha","providerID":"local"},
	 "content":[{"type":"tool","id":"call","name":"read","state":{"status":"completed","input":{"id":9007199254740993},
	   "content":[{"type":"text","text":"ok"},{"type":"file","uri":"data:text/plain;base64,aGk=","mime":"text/plain"}]}}]}]}`
	es, err := opencoderead.ReadExport(t.Context(), []byte(raw))
	if err != nil || len(es) != 4 {
		t.Fatalf("got %d entries: %v", len(es), err)
	}
	if s := cc.Summarize("", es); !slices.Equal(s.DistinctCWDs, []string{"/old", "/new"}) || s.CWD != "/new" || es[2].CWD != "/new" {
		t.Fatalf("working directories: %+v", s)
	}
	blocks := es[1].Message.ContentBlocks()
	if len(blocks) != 3 || blocks[1].Name != "data.txt" || blocks[1].Data != "aGk=" ||
		blocks[2].Type != "image" || blocks[2].ImageURL != "media:123" {
		t.Errorf("files: %+v", blocks)
	}
	blocks = es[3].Message.ContentBlocks()
	if len(blocks) != 2 || string(blocks[0].Input) != `{"id":9007199254740993}` ||
		blocks[1].Content != "ok" || !bytes.Contains(blocks[1].ContentRaw, []byte("base64,aGk=")) {
		t.Errorf("tool blocks: %+v", blocks)
	}
	var b bytes.Buffer
	if err := opencoderead.WriteExport(&b, es); err != nil {
		t.Fatal(err)
	}
	sameJSON(t, b.Bytes(), []byte(raw))
}

func TestControls(t *testing.T) {
	const raw = `{"info":{"id":"ses_x","location":{"directory":"/work"}},"messages":[
	{"id":"msg_1","type":"agent-switched","agent":"build"},
	{"id":"msg_2","type":"location-switched","location":{"directory":"/tmp"}},
	{"id":"msg_3","type":"synthetic","text":"instructions"},
	{"id":"msg_4","type":"system","text":"update"},
	{"id":"msg_5","type":"skill","text":"use this"},
	{"id":"msg_6","type":"shell","command":"pwd","output":"ok","status":"completed"},
	{"id":"msg_7","type":"compaction","status":"completed","reason":"auto","summary":"first part","model":{"providerID":"local","id":"small"},"tokens":{"input":6,"output":3,"reasoning":1}},
	{"id":"msg_8","type":"assistant","agent":"plan","model":{"providerID":"local","id":"other"},"content":[{"type":"tool","name":"read","id":"call_1","state":{"status":"error","error":{"type":"tool.execution","message":"missing path"}}}],"error":{"message":"canceled"}},
	{"id":"msg_9","type":"future","extra":1234567890123456789}]}`
	entries, err := opencoderead.ReadExport(t.Context(), []byte(raw))
	if err != nil || len(entries) != 10 {
		t.Fatalf("got %d entries: %v", len(entries), err)
	}
	s := cc.Summarize("", entries)
	if s.Model != "" || s.Compactions != 1 || s.UserMessages != 0 || entries[7].Summary != "first part" {
		t.Errorf("summary = %+v", s)
	}
	r := ccusage.FromEntries("opencode", entries)
	if len(r) != 1 || r[0].Model != "local/small" || r[0].Total() != 10 || r[0].RequestID != "msg_7" {
		t.Errorf("usage = %+v", r)
	}
	results := entries[8].Message.ToolResults()
	if len(results) != 1 || !results[0].IsError || results[0].Content != "missing path" {
		t.Errorf("results = %+v", results)
	}
	var out bytes.Buffer
	if err := opencoderead.WriteExport(&out, entries); err != nil {
		t.Fatal(err)
	}
	sameJSON(t, out.Bytes(), []byte(raw))
}

func TestInvalidExports(t *testing.T) {
	for _, raw := range []string{
		`{"info":{"id":"ses_x"}}`,
		`{"info":{"id":"ses_x"},"messages":[{"info":{"id":"m","sessionID":"ses_y"}}]}`,
		`{"info":{"id":"ses_x"},"messages":[{"info":{"id":"m"},"parts":[{"id":"part","messageID":"wrong"}]}]}`,
		`{"info":{"id":"ses_x"},"messages":[{"info":{"id":"m"},"parts":[{"id":"part","sessionID":"ses_y"}]}]}`,
		`{"info":{"id":"ses_x"},"messages":[{}]}`,
	} {
		if _, err := opencoderead.ReadExport(t.Context(), []byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	a, err := opencoderead.ReadExport(t.Context(), fixture(t, "opencode-v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	run, err := cc.ReadFile(t.Context(), "../../testdata/opencode-run.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	other, ok := opencoderead.DecodeEvent([]byte(`{"type":"error","sessionID":"ses_other","error":"aborted"}`))
	if !ok {
		t.Fatal("missing error event")
	}
	mixed := []cc.Entry{run[0], other}
	run[len(run)-1].Data = json.RawMessage(`{}`)
	badHeader := slices.Clone(a)
	badHeader[0].Data = json.RawMessage(`{"id":"ses_wrong"}`)
	badMessage := slices.Clone(a)
	badMessage[len(a)-1].Data = a[2].Data
	for _, es := range [][]cc.Entry{nil, a[1:], append(a, a...), run, mixed, badHeader, badMessage, append(a, a[2])} {
		var out bytes.Buffer
		if err := opencoderead.WriteExport(&out, es); err == nil || out.Len() != 0 {
			t.Error("wrote incomplete or mixed export")
		}
	}
}
