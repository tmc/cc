package mcpusage

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "example.jsonl")
	data := `{"sessionId":"session","timestamp":"2026-01-01T10:00:00Z","type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"mcp__demo__call","id":"a","input":{}},{"type":"tool_use","name":"Bash","id":"b","input":{}}]}}
{"sessionId":"session","timestamp":"2026-01-01T10:00:01Z","type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","is_error":true,"content":"private"}]}}
`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Read(t.Context(), []string{path}, time.Time{})
	if err != nil || len(got.Calls) != 1 || got.Failed["mcp__demo__call"] != 1 {
		t.Fatalf("%+v: %v", got, err)
	}
	got, err = Read(t.Context(), []string{path}, time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || got.Entries != 0 {
		t.Fatalf("%+v: %v", got, err)
	}
}
