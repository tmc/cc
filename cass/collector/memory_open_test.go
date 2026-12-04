package collector

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/tmc/cc/cass"
)

func TestOpenCollectorsMemoryReads(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_HOME", home)
	cwd := filepath.Join(home, "projects", "example")
	at := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	for _, agent := range []string{"opencode", "openclaw"} {
		t.Run(agent, func(t *testing.T) {
			root := t.TempDir()
			var c cass.Collector
			switch agent {
			case "opencode":
				c = &OpenCode{Root: root}
				files := map[string]string{
					"session/project/ses_example.json": fmt.Sprintf(`{"id":"ses_example","directory":%q}`, cwd),
					"message/ses_example/msg1.json":    fmt.Sprintf(`{"id":"msg1","role":"assistant","time":{"created":%d}}`, at.UnixMilli()),
					"part/msg1/call.json":              `{"id":"p1","type":"tool","tool":"read","callID":"A","state":{"input":{"filePath":"memory/note.md"},"output":"memory/result.md","status":"completed"}}`,
					"part/msg1/output.json":            `{"id":"p2","type":"tool","tool":"read","callID":"B","state":{"output":"memory/output.md","status":"completed"}}`,
				}
				for name, data := range files {
					path := filepath.Join(root, name)
					mkdirAll(t, filepath.Dir(path))
					writeFile(t, path, data)
				}
			case "openclaw":
				c = &OpenClaw{Root: root}
				path := filepath.Join(root, "agent", "sessions", "example.jsonl")
				mkdirAll(t, filepath.Dir(path))
				writeFile(t, path, fmt.Sprintf(`{"type":"session","id":"example","cwd":%q}
{"type":"message","timestamp":%q,"message":{"role":"assistant","content":[{"type":"toolCall","id":"A","name":"read","arguments":{"path":"memory/note.md"}}]}}
{"type":"message","message":{"role":"toolResult","toolCallId":"A","content":[{"type":"text","text":"memory/output.md"},{"type":"toolCall","id":"B","name":"read","arguments":{"path":"memory/output.md"}}]}}
`, cwd, at.Format(time.RFC3339)))
			}
			out := make(chan cass.Session, 1)
			if err := c.Scan(t.Context(), cass.ScanConfig{}, out); err != nil {
				t.Fatal(err)
			}
			s, ok := <-out
			if !ok {
				t.Fatal("no session")
			}
			want := []cass.MemoryRead{{Path: filepath.Join(cwd, "memory", "note.md"), Count: 1, LastRead: at}}
			if !slices.Equal(s.MemoryReads, want) || s.MemoryProject != "" {
				t.Errorf("memory reads = %+v, project = %q; want %+v and no Claude project", s.MemoryReads, s.MemoryProject, want)
			}
		})
	}
}
