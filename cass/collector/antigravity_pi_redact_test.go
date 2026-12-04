package collector

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/cc/cass"
)

func TestAntigravityAndPiRedactBeforeProjection(t *testing.T) {
	// The proposed title cuts the key in half. Redaction must still see the
	// complete key, the password field name and the tool that read .env.
	prompt := strings.Repeat("check ", 10) + "ghp_" + strings.Repeat("sample", 6)
	tests := []struct {
		name       string
		path       string
		transcript string
		collector  cass.Collector
	}{
		{
			"antigravity", "brain/session/.system_generated/logs/transcript.jsonl",
			fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","content":%q}
{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"view_file","args":{"Path":"/work/.env","password":"opaqueinput"}}]}
{"step_index":2,"type":"VIEW_FILE","content":"opaqueoutput"}
`, prompt),
			&Antigravity{},
		},
		{
			"pi", "sessions/--work--/2026-04-19T18-49-16-013Z_sid.jsonl",
			fmt.Sprintf(`{"type":"session","version":3,"id":"sid","cwd":"/work"}
{"type":"message","id":"u","message":{"role":"user","content":[{"type":"text","text":%q}]}}
{"type":"message","id":"a","parentId":"u","message":{"role":"assistant","content":[{"type":"toolCall","id":"read1","name":"read","arguments":{"path":"/work/.env","password":"opaqueinput"}}]}}
{"type":"message","id":"r","parentId":"a","message":{"role":"toolResult","toolCallId":"read1","toolName":"read","content":"opaqueoutput"}}
`, prompt),
			&Pi{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, tt.path)
			mkdirAll(t, filepath.Dir(path))
			writeFile(t, path, tt.transcript)
			t.Setenv("CC_INDEX_REDACT", "true")
			out := make(chan cass.Session, 1)
			if err := tt.collector.Scan(t.Context(), cass.ScanConfig{Paths: []string{path}}, out); err != nil {
				t.Fatal(err)
			}
			s, ok := <-out
			if !ok || len(s.Messages) != 3 {
				t.Fatalf("scan returned %d messages", len(s.Messages))
			}
			if strings.Contains(s.Title, "ghp_") || !strings.Contains(s.Title, "check") {
				t.Errorf("title = %q", s.Title)
			}
			if got := s.Messages[0].Content; strings.Contains(got, "ghp_") || !strings.Contains(got, "check") {
				t.Errorf("prompt = %q", got)
			}
			if got := s.Messages[1].Content; strings.Contains(got, "opaqueinput") || !strings.Contains(got, ".env") {
				t.Errorf("tool input = %q", got)
			}
			if got := s.Messages[2].Content; !strings.Contains(got, "[redacted:withheld]") || strings.Contains(got, "opaqueoutput") {
				t.Errorf("tool result = %q", got)
			}
		})
	}
}
