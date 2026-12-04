package collector

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/cc/cass"
)

func TestMemoryReadsByHarness(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, ".claude")
	t.Setenv("CLAUDE_HOME", home)
	note := filepath.Join(home, "projects", "-demo", "memory", "design.md")
	tests := []struct {
		c    cass.Collector
		path string
		data string
	}{
		{&Pi{}, "pi/sessions/--demo--/2025-08-01T12-00-00-000Z_sid.jsonl", `{"type":"session","version":3,"id":"pi-demo","timestamp":"2025-08-01T12:00:00Z","cwd":"/demo"}
{"type":"message","id":"a1","timestamp":"2025-08-01T12:00:02Z","message":{"role":"assistant","content":[{"type":"toolCall","id":"r1","name":"read","arguments":{"path":NOTE}}]}}`},
		{&GeminiCLI{}, "gemini/tmp/demo/chats/session-demo.json", `{"sessionId":"gemini-demo","messages":[{"id":"a1","timestamp":"2025-08-01T12:00:02Z","type":"gemini","toolCalls":[{"id":"r1","name":"read_file","args":{"absolute_path":NOTE}}]}]}`},
		{&Antigravity{}, "brain/demo/.system_generated/logs/transcript.jsonl", `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2025-08-01T12:00:02Z","tool_calls":[{"name":"view_file","args":{"AbsolutePath":NOTE}}]}`},
		{&Codex{}, "codex/sessions/2025/08/01/rollout-demo.jsonl", `{"type":"session_meta","timestamp":"2025-08-01T12:00:00Z","payload":{"id":"codex-demo","forked_from_id":"parent","cwd":"/demo"}}
{"type":"response_item","timestamp":"2025-08-01T12:00:00Z","payload":{"type":"function_call","call_id":"copied","name":"Read","arguments":{"file_path":NOTE}}}
{"type":"response_item","timestamp":"2025-08-01T12:00:02Z","payload":{"type":"function_call","call_id":"own","name":"Read","arguments":{"file_path":NOTE}}}`},
	}
	for _, tt := range tests {
		t.Run(tt.c.Name(), func(t *testing.T) {
			path := filepath.Join(root, tt.path)
			mkdirAll(t, filepath.Dir(path))
			writeFile(t, path, strings.ReplaceAll(tt.data, "NOTE", quoteJSON(note))+"\n")
			out := make(chan cass.Session, 2)
			if err := tt.c.Scan(t.Context(), cass.ScanConfig{Paths: []string{path}}, out); err != nil {
				t.Fatal(err)
			}
			session, ok := <-out
			if !ok {
				t.Fatal("no session")
			}
			reads := session.MemoryReads
			if session.MemoryProject != "" || len(reads) != 1 || reads[0].Path != note || reads[0].Count != 1 ||
				reads[0].LastRead.Format("15:04:05") != "12:00:02" {
				t.Fatalf("project = %q, reads = %+v", session.MemoryProject, reads)
			}
		})
	}
}
