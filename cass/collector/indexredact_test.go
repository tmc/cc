package collector

import (
	"context"
	"crypto/rand"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
)

// The incremental parser can lend multiple scans the same entries. Two files
// can also carry the same IDs even though their tool calls are unrelated.
func TestIndexTranscriptFiles(t *testing.T) {
	t.Setenv("CC_INDEX_REDACT", "true")
	root := t.TempDir()
	parent := filepath.Join(root, "parent.jsonl")
	child := filepath.Join(root, "parent", "subagents", "agent-child.jsonl")
	mkdirAll(t, filepath.Dir(child))
	input := strings.ToLower(rand.Text())
	output := strings.ToLower(rand.Text())
	control := strings.ToLower(rand.Text())
	writeFile(t, parent, fmt.Sprintf(`{"type":"assistant","sessionId":"test","message":{"role":"assistant","content":[{"type":"tool_use","id":"same","name":"Read","input":{"file_path":".env","password":%q}}]}}
{"type":"user","sessionId":"test","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"same","content":%q}]},"toolUseResult":{"stdout":%q}}`, input, output, output))
	writeFile(t, child, fmt.Sprintf(`{"type":"user","sessionId":"test","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"same","content":%q}]}}`, control))
	cache := map[string][]cc.Entry{}
	for _, path := range []string{parent, child} {
		var err error
		cache[path], err = cc.ReadFile(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
	}
	config := cass.ScanConfig{Parse: func(_ context.Context, path string) ([]cc.Entry, error) {
		return cache[path], nil
	}}
	for _, tc := range []struct {
		name  string
		parse func(context.Context, cass.ScanConfig, string) (cass.Session, error)
	}{
		{"claude", (&ClaudeCode{}).parseSession},
		{"gemini", (&GeminiCLI{}).parseSession},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := tc.parse(t.Context(), config, parent)
			if err != nil {
				t.Fatal(err)
			}
			if len(s.Messages) != 3 {
				t.Fatalf("indexed %d messages, want 3", len(s.Messages))
			}
			if strings.Contains(s.Messages[0].Content, input) || strings.Contains(s.Messages[1].Content, output) {
				t.Error("indexed a structured credential or a withheld tool result")
			}
			if s.Messages[2].Content != control {
				t.Error("parent tool call withheld an unrelated child result")
			}
			if !strings.Contains(cache[parent][0].Message.TextContent(), input) || cache[parent][1].ToolUseResult.Stdout != output {
				t.Error("collector modified its parser's original entries")
			}
		})
	}
}
