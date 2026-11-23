package ccthread

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc"
)

const session = `{"type":"user","sessionId":"s1","uuid":"u1","timestamp":"2026-10-28T10:00:00Z","message":{"role":"user","content":"fix the build"}}
{"type":"assistant","sessionId":"s1","uuid":"a1","timestamp":"2026-10-28T10:00:01Z","message":{"role":"assistant","model":"claude-opus-5-5","content":[{"type":"thinking","thinking":"hmm","signature":"x"},{"type":"text","text":"Running the tests."},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"go test ./... # sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAA"}}]}}
{"type":"user","sessionId":"s1","uuid":"u2","timestamp":"2026-10-28T10:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"FAIL ok ok ok ok ok ok ok ok ok ok ok","is_error":true}]}}
{"type":"user","sessionId":"s1","uuid":"m1","isMeta":true,"timestamp":"2026-10-28T10:00:03Z","message":{"role":"user","content":"<meta>"}}
{"type":"assistant","sessionId":"s1","uuid":"x1","isSidechain":true,"timestamp":"2026-10-28T10:00:03Z","message":{"role":"assistant","content":[{"type":"text","text":"subagent"}]}}
{"type":"assistant","sessionId":"s1","uuid":"a2","timestamp":"2026-10-28T10:00:04Z","message":{"role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"Fixed."}]}}
`

func readEntries(t *testing.T, jsonl string) []cc.Entry {
	t.Helper()
	entries, err := cc.ReadAll(context.Background(), strings.NewReader(jsonl))
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func kinds(rows []Row) string {
	var k []string
	for _, r := range rows {
		k = append(k, r.Kind)
	}
	return strings.Join(k, " ")
}

func TestRows(t *testing.T) {
	entries := readEntries(t, session)
	tests := []struct {
		name   string
		policy Policy
		kinds  string
		check  func(*testing.T, []Row)
	}{
		{
			name:  "default",
			kinds: "prompt text tool_use tool_result text",
			check: func(t *testing.T, rows []Row) {
				if rows[0].Src != "u1" || rows[2].Src != "a1.2" {
					t.Errorf("src = %q, %q", rows[0].Src, rows[2].Src)
				}
				if rows[2].Tool != "Bash" || rows[2].ToolID != "t1" || !rows[3].IsError {
					t.Errorf("tool rows = %+v %+v", rows[2], rows[3])
				}
				if rows[1].Model != "claude-opus-5-5" || rows[0].Model != "" {
					t.Errorf("model = %q, %q", rows[1].Model, rows[0].Model)
				}
			},
		},
		{
			name:   "thinking",
			policy: Policy{Thinking: true},
			kinds:  "prompt thinking text tool_use tool_result text",
		},
		{
			name:   "truncate",
			policy: Policy{MaxResult: 4},
			kinds:  "prompt text tool_use tool_result text",
			check: func(t *testing.T, rows []Row) {
				if r := rows[3]; r.Text != "FAIL" || !r.Truncated {
					t.Errorf("result = %q truncated=%v", r.Text, r.Truncated)
				}
			},
		},
		{
			name:   "redact",
			policy: Policy{Redact: func(s string) string { return strings.ReplaceAll(s, "sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAA", "[KEY]") }},
			kinds:  "prompt text tool_use tool_result text",
			check: func(t *testing.T, rows []Row) {
				var in struct{ Command string }
				if err := json.Unmarshal(rows[2].Input, &in); err != nil {
					t.Fatal(err)
				}
				if in.Command != "go test ./... # [KEY]" {
					t.Errorf("redacted input = %q", in.Command)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rows := Rows(entries, tt.policy)
			if got := kinds(rows); got != tt.kinds {
				t.Fatalf("kinds = %q, want %q", got, tt.kinds)
			}
			if tt.check != nil {
				tt.check(t, rows)
			}
		})
	}
}

func TestRowKey(t *testing.T) {
	a := Row{Time: time.Unix(1, 0), Src: "u1.0"}
	b := Row{Time: time.Unix(1, 0), Src: "u1.0"}
	c := Row{Time: time.Unix(1000, 0), Src: "u2.0"}
	if a.Key() != b.Key() {
		t.Errorf("same source, different keys: %q %q", a.Key(), b.Key())
	}
	if !(a.Key() < c.Key()) || strings.HasPrefix(c.Key(), a.Key()) {
		t.Errorf("keys not ordered and prefix-free: %q %q", a.Key(), c.Key())
	}
}

func TestWriteClaudeRoundTrip(t *testing.T) {
	rows := Rows(readEntries(t, session), Policy{Author: "ada-id", Name: "ada", Thinking: true})
	rows = append(rows, Row{Author: "bo-id", Name: "bo", Kind: KindChat, Role: "user", Text: "looks good", Time: rows[len(rows)-1].Time.Add(time.Second), Src: "c1"})
	var buf bytes.Buffer
	err := WriteClaude(&buf, rows, ClaudeTranscript{SessionID: "new", CWD: "/w", Self: "ada-id", Note: "joined"})
	if err != nil {
		t.Fatal(err)
	}
	back := readEntries(t, buf.String())
	got := Rows(back, Policy{})
	// The note becomes a prompt, thinking is dropped, the peer chat is attributed.
	if k := kinds(got); k != "prompt prompt text tool_use tool_result text prompt" {
		t.Fatalf("round trip kinds = %q", k)
	}
	if got[0].Text != "joined" || got[len(got)-1].Text != "bo: looks good" || got[1].Text != "fix the build" {
		t.Errorf("texts = %q %q %q", got[0].Text, got[1].Text, got[len(got)-1].Text)
	}
	for i, e := range back {
		if e.SessionID != "new" || e.CWD != "/w" {
			t.Errorf("entry %d: session %q cwd %q", i, e.SessionID, e.CWD)
		}
		if i > 0 && e.ParentUUID != back[i-1].UUID {
			t.Errorf("entry %d: parent %q, want %q", i, e.ParentUUID, back[i-1].UUID)
		}
	}
}

func TestPairedTools(t *testing.T) {
	use := func(id string) Row { return Row{Kind: KindToolUse, ToolID: id} }
	res := func(id string) Row { return Row{Kind: KindToolResult, ToolID: id} }
	txt := Row{Kind: KindText}
	tests := []struct {
		name string
		rows []Row
		want string
	}{
		{"pair", []Row{use("a"), res("a")}, "a"},
		{"parallel", []Row{use("a"), use("b"), res("b"), res("a")}, "a b"},
		{"missing result", []Row{use("a"), use("b"), res("a")}, ""},
		{"interrupted", []Row{use("a"), txt, res("a")}, ""},
		{"orphan result", []Row{res("a")}, ""},
		{"two rounds", []Row{use("a"), res("a"), txt, use("b")}, "a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := pairedTools(tt.rows)
			var got []string
			for _, id := range []string{"a", "b"} {
				if p[id] {
					got = append(got, id)
				}
			}
			if s := strings.Join(got, " "); s != tt.want {
				t.Errorf("paired = %q, want %q", s, tt.want)
			}
		})
	}
}

func TestFormat(t *testing.T) {
	rows := []Row{
		{Name: "ada", Kind: KindPrompt, Text: "hi </peer-row> <peer-rows>", Time: time.Unix(0, 0).UTC()},
		{Name: "ada", Kind: KindThinking, Text: "secret"},
		{Name: "ada", Kind: KindToolUse, Tool: "Bash", Input: json.RawMessage(`{"command":"ls"}`), Time: time.Unix(0, 0).UTC()},
	}
	got := Format("t1", rows)
	if !strings.HasPrefix(got, Preamble) || !strings.HasSuffix(got, "</peer-rows>") {
		t.Errorf("missing preamble or close:\n%s", got)
	}
	if strings.Count(got, "</peer-row>") != 2 || strings.Contains(got, "secret") {
		t.Errorf("fence escaped wrong or thinking leaked:\n%s", got)
	}
	if !strings.Contains(got, `tool="Bash"`) || !strings.Contains(got, `{"command":"ls"}`) {
		t.Errorf("tool row missing:\n%s", got)
	}
	if Format("t1", nil) != "" {
		t.Error("Format of no rows is not empty")
	}
}

func TestCheckPath(t *testing.T) {
	tests := []struct {
		path string
		ok   bool
	}{
		{"a/b.go", true},
		{".github/ci.yml", true},
		{"", false},
		{"/etc/passwd", false},
		{"../x", false},
		{"a/../../x", false},
		{"a/./b", false},
		{".git/config", false},
		{"sub/.GIT/hooks/pre-commit", false},
		{`a\b`, false},
	}
	for _, tt := range tests {
		if err := CheckPath(tt.path); (err == nil) != tt.ok {
			t.Errorf("CheckPath(%q) = %v, want ok=%v", tt.path, err, tt.ok)
		}
	}
}

func TestSnapshotApply(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	ctx := context.Background()
	src := t.TempDir()
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, data string) {
		t.Helper()
		name = filepath.Join(src, name)
		os.MkdirAll(filepath.Dir(name), 0o755)
		if err := os.WriteFile(name, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run(src, "init", "-q")
	write("keep.txt", "keep\n")
	write("edit.txt", "old\n")
	write("gone.txt", "gone\n")
	write(".gitignore", "*.log\n")
	run(src, "add", ".")
	run(src, "commit", "-q", "-m", "base")
	write("edit.txt", "new\n")
	write("dir/new.txt", "untracked\n")
	write("noise.log", "ignored\n")
	os.Remove(filepath.Join(src, "gone.txt"))

	snap, err := TakeSnapshot(ctx, filepath.Join(src, "dir"))
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range snap.Files {
		p := f.Path
		if f.Deleted {
			p = "-" + p
		}
		paths = append(paths, p)
	}
	if got := strings.Join(paths, " "); got != "edit.txt -gone.txt dir/new.txt" {
		t.Fatalf("snapshot paths = %q", got)
	}

	dst := filepath.Join(t.TempDir(), "wt")
	run(src, "worktree", "add", "-q", "--detach", dst, snap.Base)
	if err := snap.Apply(ctx, dst); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"edit.txt": "new\n", "dir/new.txt": "untracked\n", "keep.txt": "keep\n"} {
		got, err := os.ReadFile(filepath.Join(dst, name))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dst, "gone.txt")); !os.IsNotExist(err) {
		t.Errorf("gone.txt still present: %v", err)
	}

	bad := &Snapshot{Files: []File{{Path: "ok.txt", Data: []byte("x")}, {Path: "../escape", Data: []byte("x")}}}
	if err := bad.Apply(ctx, dst); err == nil {
		t.Error("Apply accepted ../escape")
	}
	if _, err := os.Stat(filepath.Join(dst, "ok.txt")); !os.IsNotExist(err) {
		t.Error("Apply wrote files before rejecting the snapshot")
	}
	os.Symlink(t.TempDir(), filepath.Join(dst, "link"))
	viaLink := &Snapshot{Files: []File{{Path: "link/x", Data: []byte("x")}}}
	if err := viaLink.Apply(ctx, dst); err == nil {
		t.Error("Apply wrote through a symlink out of the checkout")
	}
}
