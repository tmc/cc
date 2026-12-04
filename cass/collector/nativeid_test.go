package collector

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/tmc/cc/cass"
)

// checkNativeIDs runs the collector as the indexer does. No wants means the
// source is invalid. A single empty string means a local-only session.
func checkNativeIDs(t *testing.T, c cass.Collector, path string, want ...string) {
	t.Helper()
	out := make(chan cass.Session)
	done := make(chan error, 1)
	go func() {
		done <- c.Scan(t.Context(), cass.ScanConfig{Paths: []string{path}}, out)
	}()
	var got []string
	for s := range out {
		if s.ID == "" {
			t.Error("missing local index key")
		}
		got = append(got, s.NativeID)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("Scan native IDs = %q, want %q", got, want)
	}
}

func TestFileCollectorNativeIDs(t *testing.T) {
	t.Setenv("GEMINI_HOME", t.TempDir())
	root := t.TempDir()
	file := func(name, body string) string {
		path := filepath.Join(root, filepath.FromSlash(name))
		mkdirAll(t, filepath.Dir(path))
		writeFile(t, path, body)
		return path
	}
	// Give a child an ID to ensure it cannot supply the parent's identity.
	parent := file("no-id.jsonl", `{"type":"user","message":{"role":"user","content":"hello"}}`)
	file("no-id/subagents/agent-helper.jsonl", `{"type":"assistant","sessionId":"child-id"}`)
	const uuid = "00000000-0000-4000-8000-000000000001"
	uuidFile := file("renamed.jsonl", `{"type":"user","sessionId":"`+uuid+`","message":{"role":"user","content":"hello"}}`)

	const otel = "../../ccotel/testdata/"
	const data = "../../testdata/"
	for _, tt := range []struct {
		c          cass.Collector
		name, path string
		want       []string
	}{
		{&ClaudeCode{}, "parent fixture", data + "subagent-parent.jsonl", []string{"parent"}},
		{&ClaudeCode{}, "renamed file", uuidFile, []string{uuid}},
		{&ClaudeCode{}, "child only", parent, []string{""}},
		{&Codex{}, "session meta", otel + "codex/sessions/rollout-sample.jsonl", []string{"codex-sample"}},
		{&Codex{}, "no session meta", data + "codex-compactions.jsonl", []string{""}},
		{&GeminiCLI{}, "chat", otel + "gemini/chats/session-sample.json", []string{"gemini-sample"}},
		{&GeminiCLI{}, "filename fallback", file("chats/session-only.json", `{"messages":[{"type":"user","content":"hello"}]}`), []string{""}},
		{&GeminiCLI{}, "ID matches filename", file("chats/session-match.json", `{"sessionId":"session-match","messages":[{"type":"user","content":"hello"}]}`), []string{"session-match"}},
		{&GeminiCLI{}, "legacy JSONL", uuidFile, []string{uuid}},
		{&OpenCode{}, "session", data + "opencode-compaction/storage/session/proj/ses_compact.json", []string{"ses_compact"}},
		{&OpenCode{}, "no ID", file("session/proj/ses_missing.json", `{"title":"example"}`), nil},
		{&OpenClaw{}, "header", file("openclaw/session-1.jsonl", `{"type":"session","id":"sess-1","cwd":"/work/repo"}`), []string{"sess-1"}},
		{&OpenClaw{}, "no header", file("openclaw/no-id.jsonl", `{"type":"message","id":"message-id","message":{"role":"user"}}`), []string{""}},
		{&Pi{}, "header", data + "pi/agent/sessions/proj/pi-compaction.jsonl", []string{"sid"}},
		{&Pi{}, "no header ID", file("pi/agent/sessions/proj/missing.jsonl", `{"type":"session","version":3}`), nil},
	} {
		t.Run(tt.c.Name()+"/"+tt.name, func(t *testing.T) {
			checkNativeIDs(t, tt.c, tt.path, tt.want...)
		})
	}
}

func TestAntigravityNativeIDs(t *testing.T) {
	for _, id := range []string{"session-1", "ag-brain-12345"} {
		t.Run(id, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "brain", id)
			mkdirAll(t, dir)
			writeFile(t, filepath.Join(dir, "task.md"), "# Build the browser")
			checkNativeIDs(t, &Antigravity{}, dir, id)
		})
	}
}

func TestCursorNativeIDs(t *testing.T) {
	for _, tt := range []struct{ name, data, want string }{
		{"composer", `{"composerId":"composer-1","conversation":[{"id":"m1","role":"user","text":"Add Cursor support"}]}`, "composer-1"},
		{"no ID", `{"conversation":[{"id":"m1","role":"user","text":"Add Cursor support"}]}`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.vscdb")
			db := openCursorTestDB(t, path)
			defer db.Close()
			if _, err := db.Exec(`INSERT INTO ItemTable(key, value) VALUES(?, ?)`, "cursor.composerData", tt.data); err != nil {
				t.Fatal(err)
			}
			checkNativeIDs(t, &Cursor{}, path, tt.want)
		})
	}
}
