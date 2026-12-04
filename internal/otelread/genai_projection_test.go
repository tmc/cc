package otelread_test

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccotel"
	"github.com/tmc/cc/ccusage"
	"github.com/tmc/cc/internal/otelread"
)

// These are the native synthetic fixtures used by ccotel's W3 export tests.
// Inline spans project the active branch and the request history seen by the
// model, including edits to a prompt and a context compaction.
func TestInlineProjection(t *testing.T) {
	t.Setenv("GEMINI_HOME", t.TempDir())
	for _, tt := range []struct{ path, want string }{
		{"plain.jsonl", `
user text private question
assistant text private answer
usage "plain-reply" claude-fixture 5 3 2 4`},
		{"snapshots.jsonl", `
user text private amber
assistant tool_use lookup-1 Lookup {"id":9007199254740993,"key":"private token"}
user tool_result lookup-1 false private result
assistant text private first block
assistant text private second block
assistant text private echo
user text private echo
assistant text private echo
user text private edited
assistant text private answer
boundary 64
summary user compaction private summary
assistant text private resumed
usage "m1" claude-fixture 5 3 2 4
usage "m2" claude-fixture 5 3 2 6
usage "m3" claude-fixture 5 3 2 4
usage "m4" claude-fixture 5 3 2 4`},
		{"edge.jsonl", `
user text Sample the pixel.
user image image/png iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAAAAAA6fptVAAAACklEQVR4nGNoAAAAggCBd81ytgAAAABJRU5ErkJggg==
assistant tool_use tool-repl REPL {"code":"await inspectPixel()"}
virtual assistant tool_use repl_pixel InspectPixel {"x":0,"y":0}
virtual user tool_result repl_pixel false 128
user tool_result tool-repl false 128
error assistant text Synthetic API failure.
usage "msg-repl" claude-test 5 1 2 3`},
		{"team.jsonl", `
user text Ask the helper to count.
assistant tool_use tool-task Task {"description":"Count","prompt":"Count to two.","subagent_type":"counter"}
helper user text Count to two.
helper assistant text Two.
user tool_result tool-task false Two.
assistant text The helper counted two.
usage "msg-delegate" claude-test 5 1 2 3
usage "msg-child" claude-test 5 1 2 3
usage "msg-finish" claude-test 5 1 2 3`},
		{"codex/sessions/rollout-sample.jsonl", `
user text Name a primary color.
assistant text Blue.
usage "" gpt-5 12 27 12 7`},
		{"gemini/chats/session-sample.json", `
user text Read the sample color.
assistant thinking Read: Look up the color.
assistant tool_use read-color View {"file_path":"color.txt"}
user tool_result read-color false blue
assistant text Blue.
usage "g-read" gemini-2.5-pro 28 32 0 9
usage "g-finish" gemini-2.5-pro 25 44 0 4`},
	} {
		t.Run(tt.path, func(t *testing.T) {
			var spans bytes.Buffer
			path := filepath.Join("..", "..", "ccotel", "testdata", tt.path)
			if err := ccotel.ExportFile(t.Context(), path, ccotel.Inline, &spans, nil); err != nil {
				t.Fatal(err)
			}
			var d otelread.Decoder
			if _, err := d.Add(&spans); err != nil {
				t.Fatal(err)
			}
			sessions, err := d.Sessions()
			if err != nil {
				t.Fatal(err)
			}
			if len(sessions) != 1 {
				t.Fatalf("got %d sessions, want 1", len(sessions))
			}
			got := projection(sessions[0].Entries)
			if got != strings.TrimSpace(tt.want) {
				t.Fatalf("projected entries:\n%s\nwant:\n%s", got, tt.want)
			}
		})
	}
}

func projection(entries []cc.Entry) string {
	var lines []string
	for _, e := range entries {
		if e.Subtype == "compact_boundary" && e.CompactMetadata != nil {
			lines = append(lines, fmt.Sprintf("boundary %d", e.CompactMetadata.PreTokens))
		}
		m := e.Message
		if m == nil {
			continue
		}
		for _, b := range m.ContentBlocks() {
			line := e.Type + " " + b.Type
			switch b.Type {
			case "text":
				line += " " + b.Text
			case "thinking":
				line += " " + b.Thinking
			case "tool_use":
				line += " " + b.ID + " " + b.Name + " " + string(b.Input)
			case "tool_result":
				line += fmt.Sprintf(" %s %t %s", b.ToolUseID, b.IsError, b.Content)
			case "image":
				line += " " + b.MediaType + " " + b.Data
			default:
				line += " " + b.Content
			}
			if e.IsSidechain {
				line = e.AgentID + " " + line
			}
			if e.IsVirtual {
				line = "virtual " + line
			}
			if e.IsCompactSummary {
				line = "summary " + line
			}
			if e.IsAPIErrorMessage {
				line = "error " + line
			}
			lines = append(lines, line)
		}
	}
	for _, r := range ccusage.FromEntries("otlp", entries) {
		lines = append(lines, fmt.Sprintf("usage %q %s %d %d %d %d", r.RequestID, r.Model, r.Input, r.CacheRead, r.CacheCreate, r.Output))
	}
	return strings.Join(lines, "\n")
}
