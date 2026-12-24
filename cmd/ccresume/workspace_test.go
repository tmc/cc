package main

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/tmc/cc"
)

func TestAntigravityResumeRecordedWorkspace(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, "agy")
	t.Setenv("ANTIGRAVITY_HOMES", "")
	t.Setenv("ANTIGRAVITY_HOME", root)
	project := filepath.Join(home, "project with spaces")
	session := filepath.Join(root, "brain", "conv")
	logs := filepath.Join(session, ".system_generated", "logs")
	for _, dir := range []string{logs, project} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeJSONL(t, filepath.Join(logs, "transcript.jsonl"), []map[string]any{
		{"step_index": 0, "type": "USER_INPUT", "content": "hello"},
	})
	db, err := sql.Open("sqlite", filepath.Join(root, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, workspace_uris TEXT)"); err != nil {
		t.Fatal(err)
	}
	uri := url.URL{Scheme: "file", Path: project}
	uris, err := json.Marshal([]string{"file:///missing", uri.String()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO conversation_summaries VALUES (?, ?)", "conv", string(uris)); err != nil {
		t.Fatal(err)
	}
	m := cc.IndexEntry{SessionID: "ag-conv", FullPath: session, ProjectPath: session}
	r := resolveMatch("conv", m)
	bin, args := resumeInvocation(m)
	got := renderResumeCommand(r.target, bin, args)
	want := "cd ~/'project with spaces' && agy --conversation conv"
	if got != want {
		t.Fatalf("resume command = %q, want %q", got, want)
	}
}

func TestRunningAntigravityWorkspace(t *testing.T) {
	dir := t.TempDir()
	proc := runningProc{pid: 42, cmdline: "/bin/agy --conversation conv"}
	for _, tt := range []struct {
		name  string
		procs []runningProc
		want  string
	}{
		{"exact", []runningProc{proc}, dir},
		{"prefix", []runningProc{{pid: 42, cmdline: "agy --conversation conv-other"}}, ""},
		{"unrelated argument", []runningProc{{pid: 42, cmdline: "agy --prompt conv"}}, ""},
		{"ambiguous", []runningProc{proc, {pid: 43, cmdline: "agy --conversation conv"}}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := runningAntigravityWorkspace(tt.procs, "conv", func(pid int) string {
				if pid != proc.pid {
					t.Fatalf("unexpected pid %d", pid)
				}
				return dir
			})
			if got != tt.want {
				t.Fatalf("workspace = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestResolveMatchWorkspaceEvidence(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "tmc", "warren")
	start := filepath.Join(root, "realtime-voice-chat")
	for _, dir := range []string{project, start} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name, query, field, value string
		want                      string
	}{
		{"file tool", "tmc/warren", "Path", filepath.Join(project, "README.md"), project},
		{"case insensitive", "TMC/WARREN", "Path", filepath.Join(project, "README.md"), project},
		{"workdir", "tmc/warren", "workdir", project, project},
		{"absolute query", project, "file_path", filepath.Join(project, "doc.go"), project},
		{"prose", "tmc/warren", "text", project, start},
		{"command output", "tmc/warren", "output", project, start},
		{"partial component", "tmc/warr", "Path", filepath.Join(project, "README.md"), start},
		{"plain text query", "warren", "Path", filepath.Join(project, "README.md"), start},
		{"missing directory", "tmc/gone", "workdir", filepath.Join(root, "tmc", "gone"), start},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			writeJSONL(t, path, []map[string]any{{
				"type": "assistant", "sessionId": "s1", "cwd": start,
				"message": map[string]any{"role": "assistant", "content": []map[string]any{{
					"type": "tool_use", "name": "read_file", "input": map[string]string{tt.field: tt.value},
				}}},
			}})
			got := resolveMatch(tt.query, cc.IndexEntry{FullPath: path, ProjectPath: start})
			if got.target != tt.want {
				t.Fatalf("target = %q, want %q", got.target, tt.want)
			}
		})
	}

	// The actual Antigravity schema uses Path without recording a CWD.
	path := filepath.Join(root, "brain", "conv", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(map[string]string{"Path": filepath.Join(project, "README.md")})
	if err != nil {
		t.Fatal(err)
	}
	writeJSONL(t, path, []map[string]any{{"step_index": 0, "type": "PLANNER_RESPONSE", "tool_calls": []map[string]any{{"name": "read_file", "args": json.RawMessage(input)}}}})
	got := resolveMatch("tmc/warren", cc.IndexEntry{FullPath: path, ProjectPath: filepath.Join(root, "antigravity", "brain", "conv")})
	if got.target != project {
		t.Fatalf("Antigravity target = %q, want %q", got.target, project)
	}

	// A resumed Codex session may have returned to its starting directory after
	// working in the queried project. Preserve the query's workspace.
	path = filepath.Join(root, ".codex", "sessions", "rollout.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSONL(t, path, []map[string]any{
		{"type": "session_meta", "payload": map[string]string{"id": "s1", "cwd": start}},
		{"type": "turn_context", "payload": map[string]string{"cwd": project}},
		{"type": "turn_context", "payload": map[string]string{"cwd": start}},
	})
	got = resolveMatch("tmc/warren", cc.IndexEntry{FullPath: path, ProjectPath: start})
	if got.target != project {
		t.Fatalf("Codex target = %q, want %q", got.target, project)
	}
}
