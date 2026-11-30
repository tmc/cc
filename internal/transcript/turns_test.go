package transcript

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tmc/cc/internal/ccmodel"
)

func parseEntries(t *testing.T, jsonl string) []ccmodel.Entry {
	t.Helper()
	var out []ccmodel.Entry
	for line := range strings.SplitSeq(strings.TrimSpace(jsonl), "\n") {
		var e ccmodel.Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("parse %s: %v", line, err)
		}
		out = append(out, e)
	}
	return out
}

// summary flattens turns to one line per turn: the prompt, then each step
// as kind:title-or-text, with ! for failed and … for pending.
func summary(turns []Turn) []string {
	var out []string
	for _, t := range turns {
		parts := []string{"> " + t.User + t.Command}
		for _, s := range t.Steps {
			p := s.Kind + ":" + s.Title + s.Text + strings.Join(s.Items, ",")
			if s.Failed {
				p += "!"
			}
			if s.Pending {
				p += "…"
			}
			if s.Output != "" {
				p += "=" + s.Output
			}
			parts = append(parts, p)
		}
		out = append(out, strings.Join(parts, " | "))
	}
	return out
}

func TestTurns(t *testing.T) {
	tests := []struct {
		name  string
		jsonl string
		want  []string
	}{
		{
			name: "tool call and result",
			jsonl: `
{"type":"user","message":{"role":"user","content":"list files"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"look"},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"a\nb"}]}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"two files"}]}}`,
			want: []string{"> list files | thinking:look | tool:Bash(ls)=a\nb | text:two files"},
		},
		{
			name: "failed and pending calls",
			jsonl: `
{"type":"user","message":{"role":"user","content":"test"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"go test"}},{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"git push"}}]}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"FAIL","is_error":true}]}}`,
			want: []string{"> test | tool:Bash(go test)!=FAIL | tool:Bash(git push)…"},
		},
		{
			name: "message typed mid-turn",
			jsonl: `
{"type":"user","message":{"role":"user","content":"first"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"go.mod"}}]}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"module x"},{"type":"text","text":"<system-reminder>noise</system-reminder>The user sent a new message while you were working:\nsecond\n\nThis is how Claude Code surfaces messages the user sends mid-turn."}]}}`,
			want: []string{"> first | tool:Read(go.mod)=module x", "> second"},
		},
		{
			name: "prompt recorded only as a request blob",
			jsonl: `
{"type":"api-request-blob","hash":"h2","message":{"role":"assistant","content":[{"type":"text","text":"dup"}]}}
{"type":"api-request-blob","hash":"h1","message":{"role":"user","content":"from blob"}}
{"type":"api-request","tail":["h1"]}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"reply"}]}}
{"type":"api-request","tail":["h1","h2"]}`,
			want: []string{"> from blob | text:reply"},
		},
		{
			name: "compaction summary in entry and blob",
			jsonl: `
{"type":"user","message":{"role":"user","content":"go"}}
{"type":"user","isCompactSummary":true,"message":{"role":"user","content":"This session is being continued from a previous conversation. Summary."}}
{"type":"api-request-blob","hash":"h1","message":{"role":"user","content":"This session is being continued from a previous conversation. Summary."}}
{"type":"api-request","tail":["h1"]}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"resumed"}]}}`,
			want: []string{"> go | notice:Conversation compacted | text:resumed"},
		},
		{
			name: "slash command",
			jsonl: `
{"type":"user","message":{"role":"user","content":"<command-name>/mcp</command-name>"}}`,
			want: []string{"> /mcp"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := summary(Turns(parseEntries(t, tt.jsonl), TurnsOptions{}))
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("Turns:\ngot  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestResultBodyClipsRunes(t *testing.T) {
	long := strings.Repeat("é", maxResultLineRunes+10)
	got, more := resultBody(ccmodel.ContentBlock{Content: long + "\nb\nc"}, nil, ClaudeStyle, 2)
	first, _, _ := strings.Cut(got, "\n")
	if n := len([]rune(first)); n != maxResultLineRunes {
		t.Errorf("first line has %d runes, want %d", n, maxResultLineRunes)
	}
	if !strings.HasSuffix(first, "…") || more != 1 {
		t.Errorf("got suffix %q more %d, want … and 1", first[len(first)-3:], more)
	}
}
