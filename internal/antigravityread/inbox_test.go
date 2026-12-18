package antigravityread

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRestoreMessage(t *testing.T) {
	const prefix = "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-16T10:11:22Z sender=worker/task-1 priority=HIGH content="
	const suffix = "\n</SYSTEM_MESSAGE>"
	const preview = prefix + "before\n<truncated 3 bytes>\nafter" + suffix
	const data = `{"id":"m","recipient":"worker","sender":"worker/task-1","priority":"HIGH","content":"before✓after","timestamp":"2026-12-16T10:11:22.999Z"}`
	for _, tt := range []struct {
		name, record string
		want         bool
	}{
		{"match", data, true},
		{"other sender", strings.Replace(data, "task-1", "task-2", 1), false},
		{"wrong length", strings.Replace(data, "✓", "ok", 1), false},
		{"different suffix", strings.Replace(data, "after", "later", 1), false},
		{"pending", data, false},
		{"ambiguous", data, false},
		{"missing marker", data, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "brain", "worker")
			step := map[string]any{"step_index": 152, "source": "SYSTEM", "type": "SYSTEM_MESSAGE", "content": preview}
			if tt.name != "missing marker" {
				step["truncated_fields"] = []string{"content"}
			}
			line, err := json.Marshal(step)
			if err != nil {
				t.Fatal(err)
			}
			path := writeLog(t, dir, "transcript.jsonl", string(line))
			inbox := filepath.Join(dir, ".system_generated", "messages")
			if err := os.MkdirAll(filepath.Join(inbox, "undelivered"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(inbox, "m.json"), []byte(tt.record), 0600); err != nil {
				t.Fatal(err)
			}
			if tt.name == "pending" {
				if err := os.WriteFile(filepath.Join(inbox, "undelivered", "m"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tt.name == "ambiguous" {
				other := strings.Replace(data, `"m"`, `"n"`, 1)
				if err := os.WriteFile(filepath.Join(inbox, "n.json"), []byte(other), 0600); err != nil {
					t.Fatal(err)
				}
			}
			es, err := ReadFile(t.Context(), path)
			if err != nil || len(es) != 2 {
				t.Fatalf("got %d entries: %v", len(es), err)
			}
			got := es[1]
			if tt.want {
				if got.Antigravity.RestoredMessageID != "m" || len(got.Antigravity.TruncatedFields) > 0 || got.Content != prefix+"before✓after"+suffix {
					t.Errorf("restored: %+v", got)
				}
			} else if got.Antigravity.RestoredMessageID != "" || got.Content != preview {
				t.Error("expanded without a unique verified match")
			}
		})
	}
}
