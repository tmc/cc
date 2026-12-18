package cc_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/tmc/cc"
)

func ExampleReadFileWithNative() {
	es, err := cc.ReadFileWithNative(context.Background(), "testdata/codex-usage-record.jsonl")
	if err != nil {
		fmt.Println(err)
		return
	}
	var buf bytes.Buffer
	fmt.Println(es[0].Native.Harness, cc.WriteNative(&buf, es))
	// Output: codex <nil>
}

func ExampleNativeRecords() {
	es, err := cc.ReadFileWithNative(context.Background(), "testdata/antigravity-switch/brain/lead")
	if err != nil {
		fmt.Println(err)
		return
	}
	r := es[1].Native
	fmt.Println(r.Harness, r.Index, len(r.Rows))
	// Output: antigravity 1 1
}

func TestReadFileWithNative(t *testing.T) {
	// The snapshot is a single document. Preserve fields and integer
	// literals that do not appear in the normalized message.
	snapshot := filepath.Join(t.TempDir(), "session-2026-12-16T10-00-example.json")
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(snapshot, "{\n"+`"sessionId":"g","projectHash":"p","messages":[
		{"id":"u","type":"user","content":"Hi","extra":9007199254740993}
	]}`)
	claude := filepath.Join(t.TempDir(), "saved.jsonl")
	write(claude, `{"type":"atis-latch","sessionId":"demo","atis":{"mode":"test"}}
{"type":"user","sessionId":"demo","message":{"role":"user","content":"Hello <name>"}}
{"type":"unknown","sessionId":"demo","new_field":1234}
`)
	const logs = "testdata/antigravity-switch/brain/lead/.system_generated/logs/"
	for _, file := range []string{
		claude, "testdata/codex-usage-record.jsonl", "testdata/codex-compactions.jsonl",
		snapshot, "testdata/gemini-journal/chats/session-2026-12-16T10-00-parent.jsonl",
		logs + "transcript.jsonl", logs + "transcript_full.jsonl",
		"testdata/claude-stream.jsonl", "testdata/gemini-stream.jsonl", "testdata/codex-exec.jsonl",
		"testdata/pi/agent/sessions/proj/pi-compaction.jsonl", "testdata/opencode-run.jsonl",
	} {
		t.Run(filepath.Base(file), func(t *testing.T) {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			es, err := cc.ReadFileWithNative(t.Context(), file)
			if err != nil {
				t.Fatal(err)
			}
			plain, err := cc.ReadFile(t.Context(), file)
			if err != nil || len(es) != len(plain) || len(es) == 0 {
				t.Fatalf("recorded %d entries, plain %d, err %v", len(es), len(plain), err)
			}
			var normalized bytes.Buffer
			enc := json.NewEncoder(&normalized)
			for i, e := range es {
				if err := enc.Encode(e); err != nil {
					t.Fatal(err)
				}
				e.Native = nil
				if !reflect.DeepEqual(e, plain[i]) {
					t.Fatalf("entry %d differs from normal read", i)
				}
			}
			again, err := cc.ReadAll(t.Context(), &normalized)
			if err != nil {
				t.Fatal(err)
			}
			var restored bytes.Buffer
			if err := cc.WriteNative(&restored, again); err != nil {
				t.Fatal(err)
			}
			want, got := json.NewDecoder(bytes.NewReader(raw)), json.NewDecoder(&restored)
			want.UseNumber()
			got.UseNumber()
			for i := 0; ; i++ {
				var a, b any
				e1, e2 := want.Decode(&a), got.Decode(&b)
				if e1 == io.EOF && e2 == io.EOF {
					break
				}
				if e1 != nil || e2 != nil || !reflect.DeepEqual(a, b) {
					t.Fatalf("native record %d changed (input %v, restored %v)", i, e1, e2)
				}
			}
		})
	}
}

func TestRecordedErrors(t *testing.T) {
	f := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(f, []byte("{\"type\":\"user\"}\npartial\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := cc.ReadFileWithNative(t.Context(), f); err == nil {
		t.Error("accepted an incomplete input row")
	}
	es, err := cc.ReadFileWithNative(t.Context(), "testdata/codex-usage-record.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(es) < 3 {
		t.Fatal("missing entries")
	}
	for _, filtered := range [][]cc.Entry{es[1:], es[:len(es)-1], {es[0], es[2]}} {
		var b bytes.Buffer
		if err := cc.WriteNative(&b, filtered); err == nil || b.Len() != 0 {
			t.Error("wrote a partial transcript")
		}
	}
	es[0], es[1] = es[1], es[0]
	if err := cc.WriteNative(io.Discard, es); err == nil {
		t.Error("accepted reordered entries")
	}
}

func TestRecordedSkippedRow(t *testing.T) {
	for _, name := range []string{"pi/agent/sessions/proj/pi-compaction.jsonl", "opencode-run.jsonl"} {
		raw, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(t.TempDir(), "bad.jsonl")
		raw = append(raw, []byte("\n{}\n")...)
		if err := os.WriteFile(p, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := cc.ReadFileWithNative(t.Context(), p); err == nil {
			t.Errorf("%s: accepted an unrecognized native record", name)
		}
	}
}
