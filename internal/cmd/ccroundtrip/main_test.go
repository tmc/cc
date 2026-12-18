package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/internal/nacread"
)

func TestEqualNormalizedJSONSpelling(t *testing.T) {
	a := cc.Entry{Message: &cc.Message{Role: "user", Content: json.RawMessage(`"<collab-msg>"`)}}
	b := cc.Entry{Message: &cc.Message{Role: "user", Content: json.RawMessage(`"\u003ccollab-msg\u003e"`)}}
	if !equalNormalized(a, b) {
		t.Fatal("equivalent JSON escapes compare unequal")
	}
	b.Message.Content = json.RawMessage(`"different"`)
	if equalNormalized(a, b) {
		t.Fatal("different JSON values compare equal")
	}
}

func TestRunAllHarnesses(t *testing.T) {
	root := t.TempDir()
	claudeHome := filepath.Join(root, "claude")
	geminiHome := filepath.Join(root, "gemini")
	codexHome := filepath.Join(root, "codex")
	t.Setenv("CLAUDE_HOME", claudeHome)
	t.Setenv("GEMINI_HOME", geminiHome)
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("ANTIGRAVITY_HOME", filepath.Join(root, "antigravity"))

	claude := filepath.Join(claudeHome, "projects", "-project", "session.jsonl")
	gemini := filepath.Join(geminiHome, "tmp", "proj", "chats", "session-test.json")
	codex := filepath.Join(codexHome, "sessions", "2026", "07", "22", "rollout.jsonl")
	copyFixture(t, filepath.Join("..", "..", "..", "cmd", "ccfmt", "testdata", "claude-compaction.jsonl"), claude)
	if err := os.MkdirAll(filepath.Dir(gemini), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gemini, []byte(`{"sessionId":"g","messages":[{"type":"user","content":"hello"},{"type":"gemini","model":"gemini-3","content":"hi"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	copyFixture(t, filepath.Join("..", "..", "..", "testdata", "codex-usage-record.jsonl"), codex)

	paths := []string{
		claude,
		codex,
		gemini,
		filepath.Join("testdata", "agy", ".system_generated", "logs", "transcript.jsonl"),
		filepath.Join("..", "..", "..", "testdata", "opencode-compaction", "storage", "session", "proj", "ses_compact.json"),
		filepath.Join("..", "..", "..", "testdata", "pi", "agent", "sessions", "proj", "pi-compaction.jsonl"),
	}

	var stdout, stderr bytes.Buffer
	args := append([]string{"-json"}, paths...)
	if err := run(context.Background(), args, &stdout, &stderr); err != nil {
		t.Fatalf("run: %v\nstderr: %s\nstdout: %s", err, stderr.String(), stdout.String())
	}
	var reports []report
	if err := json.Unmarshal(stdout.Bytes(), &reports); err != nil {
		t.Fatalf("decode output: %v\n%s", err, stdout.String())
	}
	if len(reports) != 6 {
		t.Fatalf("got %d reports, want 6: %+v", len(reports), reports)
	}
	seen := make(map[string]bool)
	for _, report := range reports {
		if report.Error != "" || report.Entries == 0 {
			t.Errorf("report = %+v", report)
		}
		seen[report.Harness] = true
	}
	for _, harness := range []string{"claude", "codex", "gemini", "opencode", "pi", "antigravity"} {
		if !seen[harness] {
			t.Errorf("missing %s report: %+v", harness, reports)
		}
	}
}

func copyFixture(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRunAntigravity(t *testing.T) {
	path := filepath.Join("testdata", "agy")
	var stdout, stderr bytes.Buffer
	if err := run(context.Background(), []string{path}, &stdout, &stderr); err != nil {
		t.Fatalf("run: %v\nstderr: %s\nstdout: %s", err, stderr.String(), stdout.String())
	}
	if got := strings.Count(stdout.String(), "\nok ") + strings.Count(stdout.String(), "ok "); got != 1 {
		t.Fatalf("reported %d histories, want 1:\n%s", got, stdout.String())
	}
	for _, want := range []string{"harness=antigravity", "tools=1", "results=1", "truncated=3"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("output missing %q:\n%s", want, stdout.String())
		}
	}
}

func TestRunJSON(t *testing.T) {
	path := filepath.Join("testdata", "agy", ".system_generated", "logs", "transcript.jsonl")
	var stdout, stderr bytes.Buffer
	if err := run(context.Background(), []string{"-json", path}, &stdout, &stderr); err != nil {
		t.Fatalf("run: %v\nstderr: %s", err, stderr.String())
	}
	var reports []report
	if err := json.Unmarshal(stdout.Bytes(), &reports); err != nil {
		t.Fatalf("decode output: %v\n%s", err, stdout.String())
	}
	if len(reports) != 1 || reports[0].Error != "" || reports[0].TruncatedFields != 3 {
		t.Fatalf("reports = %+v", reports)
	}
}

func TestSessionFilesPrefersAntigravityFull(t *testing.T) {
	paths, err := sessionFiles(t.Context(), []string{filepath.Join("testdata", "agy")})
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || filepath.Base(paths[0]) != "transcript_full.jsonl" {
		t.Fatalf("paths = %v, want full transcript only", paths)
	}
}

func TestRunNAC(t *testing.T) {
	store := filepath.Join(t.TempDir(), "sessions.db")
	db, err := sql.Open("sqlite", store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE sessions (session_id TEXT PRIMARY KEY, cwd TEXT, model TEXT, messages_json TEXT, created_at TEXT, updated_at TEXT);
INSERT INTO sessions VALUES ('session / one', '/workspace', 'test-model',
    '[{"role":"user","content":"hello"},
      {"role":"assistant","tool_calls":[{"id":"call-1","function":{"name":"inspect","arguments":"{}"}}]},
      {"role":"tool","tool_call_id":"call-1","content":"done"}]',
    '2026-10-01T00:00:00Z', '2026-10-01T00:00:01Z');`)
	if err != nil {
		t.Fatal(err)
	}
	path := nacread.Path(store, "session / one")
	var stdout, stderr bytes.Buffer
	if err := run(context.Background(), []string{"-strict", "-json", path}, &stdout, &stderr); err != nil {
		t.Fatalf("run: %v\n%s\n%s", err, stderr.String(), stdout.String())
	}
	var reports []report
	if err := json.Unmarshal(stdout.Bytes(), &reports); err != nil {
		t.Fatal(err)
	}
	want := report{Path: path, Harness: "nac", Entries: 5, ToolUses: 1, ToolResults: 1}
	if len(reports) != 1 || !reflect.DeepEqual(reports[0], want) {
		t.Fatalf("reports = %+v, want [%+v]", reports, want)
	}
}

func TestRunGeminiCLI(t *testing.T) {
	chats := filepath.Join(t.TempDir(), "chats")
	if err := os.Mkdir(chats, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(chats, "session-2026-04-03T22-57-d00a4143.json")
	session := `{
		"sessionId": "d00a4143-e123-42c2-a19f-874687c50621",
		"startTime": "2026-04-03T22:57:32.508Z",
		"messages": [
			{"id":"user-1","type":"user","content":"hello"},
			{"id":"model-1","type":"gemini","content":"inspecting","toolCalls":[
				{"id":"call-1","name":"read_file","args":{"file_path":"main.go"},
				"result":[{"functionResponse":{"response":{"output":"package main"}}}],
				"status":"success"}
			]}
		]
	}`
	if err := os.WriteFile(path, []byte(session), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := run(context.Background(), []string{"-strict", "-json", path}, &stdout, &stderr); err != nil {
		t.Fatalf("run: %v\n%s\n%s", err, stderr.String(), stdout.String())
	}
	var reports []report
	if err := json.Unmarshal(stdout.Bytes(), &reports); err != nil {
		t.Fatal(err)
	}
	want := report{Path: path, Harness: "gemini", Entries: 4, ToolUses: 1, ToolResults: 1}
	if len(reports) != 1 || !reflect.DeepEqual(reports[0], want) {
		t.Fatalf("reports = %+v, want [%+v]", reports, want)
	}
}

func TestRunAntigravityFullOnly(t *testing.T) {
	relative := filepath.Join(".system_generated", "logs", "transcript_full.jsonl")
	path := filepath.Join(t.TempDir(), relative)
	copyFixture(t, filepath.Join("testdata", "agy", relative), path)
	var stdout, stderr bytes.Buffer
	if err := run(context.Background(), []string{"-strict", "-json", path}, &stdout, &stderr); err != nil {
		t.Fatalf("run: %v\n%s\n%s", err, stderr.String(), stdout.String())
	}
	var reports []report
	if err := json.Unmarshal(stdout.Bytes(), &reports); err != nil {
		t.Fatal(err)
	}
	want := report{Path: path, Harness: "antigravity", Entries: 4, ToolUses: 1, ToolResults: 1}
	if len(reports) != 1 || !reflect.DeepEqual(reports[0], want) {
		t.Fatalf("reports = %+v, want [%+v]", reports, want)
	}
}

func TestSwarm(t *testing.T) {
	root := "../../../testdata/antigravity-switch/brain"
	paths, err := sessionFiles(t.Context(), []string{root})
	if err != nil || len(paths) != 3 {
		t.Fatalf("paths = %v, %v, want one per member", paths, err)
	}
	var out bytes.Buffer
	path := filepath.Join(root, "lead", ".system_generated", "swarm", "board.jsonl")
	if err := run(t.Context(), []string{"-strict", "-swarm", "-json", path}, &out, io.Discard); err != nil {
		t.Fatalf("%v: %s", err, &out)
	}
	var got []report
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	var board, deliveries, actions, events int
	for _, r := range got {
		board += r.BoardPosts
		deliveries += r.Deliveries
		actions += r.BoardActions
		events += r.ModelEvents
	}
	if len(got) != 3 || board != 2 || deliveries != 5 || actions != 6 || events != 19 ||
		got[2].Member != "monitor" || strings.Join(got[2].ModelHistory, ",") != "a,b,a" {
		t.Errorf("reports = %+v", got)
	}
}

func TestCompanionDisagreement(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "brain", "s", ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(dir, "transcript_full.jsonl")
	compact := filepath.Join(dir, "transcript.jsonl")
	row := `{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","model":"a"}`
	if err := os.WriteFile(full, []byte(row), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(compact, []byte(row+"\n"+`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","model":"b"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		want int
	}{{compact, 3}, {full, 2}} {
		r := checkFile(t.Context(), tc.path, false, false)
		if r.Error != "" || r.Entries != tc.want || r.CompanionError == "" {
			t.Errorf("source = %+v", r)
		}
	}
	var stdout bytes.Buffer
	if err := run(t.Context(), []string{"-strict", dir}, &stdout, io.Discard); err == nil ||
		!strings.HasPrefix(stdout.String(), "FAIL "+full) || !strings.Contains(stdout.String(), "companion=") {
		t.Errorf("strict returned %v, %q", err, stdout.String())
	}
}

func TestMalformedInput(t *testing.T) {
	for _, test := range []struct{ input, want string }{
		{`{"type":"user"}` + "\n" + `{"partial":`, "invalid JSONL"},
		{`{"type":"user"}` + "\nnull\n", "invalid JSONL"},
	} {
		path := filepath.Join(t.TempDir(), "session.jsonl")
		if err := os.WriteFile(path, []byte(test.input), 0600); err != nil {
			t.Fatal(err)
		}
		got := checkFile(t.Context(), path, true, false)
		if got.InvalidRows != 1 || got.FirstInvalid != 2 || !strings.Contains(got.Error, test.want) {
			t.Errorf("report = %+v", got)
		}
	}
}

func TestInlineWebSearch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	input := `{"type":"response_item","payload":{"type":"web_search_call","status":"completed","action":{"type":"find_in_page","pattern":"one"}}}
{"type":"response_item","payload":{"type":"web_search_call","status":"completed","action":{"type":"open_page"}}}`
	if err := os.WriteFile(path, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	got := checkFile(t.Context(), path, true, false)
	if got.Error != "" || got.ToolUses != 2 || got.InlineOutcomes != 2 || got.ToolResults != 0 || got.DanglingUses != 0 {
		t.Errorf("report = %+v", got)
	}
}

func TestAntigravityChunks(t *testing.T) {
	brain := filepath.Join(t.TempDir(), "brain", "w")
	logs := filepath.Join(brain, ".system_generated", "logs")
	dir := filepath.Join(logs, "chunks", "transcript_full")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, s string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	row := `{"step_index":0,"type":"PLANNER_RESPONSE","model":"a"}`
	first := filepath.Join(dir, "00000000.jsonl")
	last := filepath.Join(dir, "00000001.jsonl")
	write(first, row[:9])
	write(last, row[9:])
	full := filepath.Join(logs, "transcript_full.jsonl")
	for _, tt := range []struct{ arg, want string }{
		{brain, dir}, {last, dir}, {dir, dir}, {brain, full},
	} {
		if tt.want == full {
			write(full, row)
		}
		paths, err := sessionFiles(t.Context(), []string{tt.arg})
		if err != nil || len(paths) != 1 || paths[0] != tt.want {
			t.Fatalf("paths=%v %v, want %q", paths, err, tt.want)
		}
		r := checkFile(t.Context(), paths[0], true, false)
		if r.Entries != 2 || r.Error != "" || r.ChunkError != "" || r.Harness != "antigravity" {
			t.Fatalf("report: %+v", r)
		}
	}
	write(last, row[9:]+"\n")
	for _, arg := range []string{brain, last} {
		var out bytes.Buffer
		if err := run(t.Context(), []string{"-strict", arg}, &out, io.Discard); err == nil || !strings.Contains(out.String(), "chunks differ") {
			t.Errorf("divergent chunks: %v %s", err, out.String())
		}
	}
}
