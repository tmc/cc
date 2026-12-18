package antigravityread

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func ExampleChunkDir() {
	p := "brain/lead/.system_generated/logs/chunks/transcript_full/00000001.jsonl"
	fmt.Println(filepath.Base(ChunkDir(p)))
	// Output: transcript_full
}

func ExampleOpenTranscript() {
	f, err := OpenTranscript("testdata/tool-results/.system_generated/logs/transcript.jsonl")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer f.Close()
	fmt.Println(bufio.NewScanner(f).Scan())
	// Output: true
}

func writeLog(t *testing.T, dir, name, data string) string {
	t.Helper()
	path := filepath.Join(dir, ".system_generated", "logs", name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestChunkStream(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "worker")
	row := `{"step_index":0,"type":"USER_INPUT","content":"sauté"}`
	cut := strings.Index(row, "é") + 1
	a := writeLog(t, dir, "chunks/transcript_full/00000000.jsonl", row[:cut])
	b := writeLog(t, dir, "chunks/transcript_full/00000001.jsonl", row[cut:])
	if path, _ := TranscriptFile(dir); path != a {
		t.Fatalf("transcript = %s, want %s", path, a)
	}
	for _, path := range []string{dir, a, b, filepath.Dir(a)} {
		if !IsSessionPath(path) || SessionDir(path) != dir {
			t.Errorf("did not recognize %s", path)
		}
		got, err := ReadFile(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].SessionID != "ag-worker" || got[1].Message.TextContent() != "sauté" {
			t.Errorf("read %s: %+v", path, got)
		}
	}
	if IsSessionPath(filepath.Join(t.TempDir(), "00000000.jsonl")) {
		t.Fatal("recognized unrelated numbered JSONL")
	}
	writeLog(t, dir, "chunks/transcript_full/00000003.jsonl", "\n")
	if _, err := ReadFile(t.Context(), dir); err == nil || !strings.Contains(err.Error(), "00000002.jsonl") {
		t.Errorf("missing part: %v", err)
	}
}

func TestCompactChunks(t *testing.T) {
	dir := t.TempDir()
	row := `{"step_index":1,"type":"PLANNER_RESPONSE","model":"a","tool_calls":[{"name":"post_message","args":{"text":"\"sent\""}}]}`
	path := writeLog(t, dir, "chunks/transcript/00000000.jsonl", row)
	got, err := ReadFile(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if b := got[1].Message.ToolUses(); len(b) != 1 || string(b[0].Input) != `{"text":"sent"}` {
		t.Errorf("tool calls = %+v", b)
	}
}

func TestSupplementSteps(t *testing.T) {
	const a = `{"step_index":2,"type":"PLANNER_RESPONSE","model":"a","content":"full"}`
	const short = `{"step_index":2,"type":"PLANNER_RESPONSE","model":"a","content":"preview","truncated_fields":["content"]}`
	const b = `{"step_index":3,"type":"PLANNER_RESPONSE","model":"b"}`
	const c = `{"step_index":8,"type":"PLANNER_RESPONSE","model":"c"}`
	for _, tt := range []struct {
		name string
		rows []string
		want string
	}{
		{"gap", []string{short, b, c}, "abc"},
		{"reordered", []string{c, a, b}, "ac"},
		{"overlap", []string{short, b, short}, "ac"},
		{"ambiguous", []string{short, b, short, c}, "ac"},
		{"shorter", []string{short}, "ac"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			full := writeLog(t, dir, "transcript_full.jsonl", a+"\n"+c+"\n")
			writeLog(t, dir, "transcript.jsonl", strings.Join(tt.rows, "\n"))
			for _, path := range []string{dir, full} {
				entries, err := ReadFile(t.Context(), path)
				if err != nil {
					t.Fatal(err)
				}
				want := tt.want
				if path == full {
					want = "ac"
				}
				got := ""
				for _, e := range entries[1:] {
					got += e.Message.Model
					if e.Antigravity.CompactOnly != (e.Message.Model == "b") {
						t.Errorf("wrong source: %+v", e.Antigravity)
					}
				}
				if got != want || entries[1].Message.TextContent() != "full" {
					t.Errorf("read %s: models %q, want %q with full content", path, got, want)
				}
			}
		})
	}
}
