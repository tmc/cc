package ccredact

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestTranscriptInterleaved(t *testing.T) {
	var stream Transcript
	entries := []struct {
		line  string
		rule  string
		keeps []string
	}{
		{`{"sessionId":"a","agentId":"worker","message":{"content":[{"type":"tool_use","id":"one","name":"Read","input":{"file_path":"app/.env"}}]}}`, "", []string{".env"}},
		{`{"sessionId":"b","agentId":"worker","message":{"content":[{"type":"tool_use","id":"one","name":"read","input":{"path":"README.md"}}]}}`, "", nil},
		{`{"sessionId":"b","agentId":"worker","message":{"content":[{"type":"tool_result","tool_use_id":"one","content":"other session"}]}}`, "", []string{"other session"}},
		{`{"sessionId":"a","agentId":"other","message":{"content":[{"type":"tool_result","tool_use_id":"one","content":"other agent"}]}}`, "", []string{"other agent"}},
		{`{"sessionId":"a","agentId":"worker","message":{"content":[{"type":"tool_result","tool_use_id":"one","content":[{"type":"text","text":"opaque output"}],"text":"opaque fallback","is_error":false,"unknown":"keep"}]},"toolUseResult":{"file":{"content":"opaque mirror"}},"big":9007199254740993}`, "dotenv", []string{withheld, "keep", "9007199254740993", "is_error"}},
		{`{"sessionId":"a","agentId":"worker","message":{"content":[{"type":"tool_result","tool_use_id":"one","content":""}]},"toolUseResult":["opaque replay"]}`, "dotenv", []string{withheld}},
		{`{"sessionId":"a","agentId":"worker","message":{"content":[{"type":"tool_use","id":"one","name":"View","input":{"path":"README.md"}},{"type":"tool_result","tool_use_id":"one","content":"new call"}]}}`, "", []string{"new call"}},
	}
	var pass2 Transcript
	for i, tt := range entries {
		out, counts := stream.JSON(json.RawMessage(tt.line))
		want := 0
		if tt.rule != "" {
			want = 1
		}
		if counts.Total() != want || counts[tt.rule] != want {
			t.Errorf("entry %d: counts = %v, want %d for %q", i, counts, want, tt.rule)
		}
		for _, keep := range tt.keeps {
			if !bytes.Contains(out, []byte(keep)) {
				t.Errorf("entry %d: lost %q", i, keep)
			}
		}
		if !json.Valid(out) || bytes.Contains(out, []byte("opaque")) {
			t.Errorf("entry %d: invalid or exposed result", i)
		}
		again, counts := pass2.JSON(out)
		if counts.Total() != 0 || !bytes.Equal(again, out) {
			t.Errorf("entry %d: second pass changed record", i)
		}
	}
}

func TestTranscriptNormalization(t *testing.T) {
	tests := []struct {
		name, args, rule string
	}{
		{"View", `{"absolute_path":"/work/.env"}`, "dotenv"},
		{"read", `{"filePath":"project/.env"}`, "dotenv"},
		{"Read", `{"Path":"\"/work/.env\""}`, "dotenv"},
		{"Bash", `{"CommandLine":"\"printenv\""}`, "printenv"},
		{"bash", `{"command":"gh auth token"}`, "gh-token"},
		{"exec_command", `{"cmd":"printenv"}`, "printenv"},
		{"Write", `{"file_path":".env","command":"printenv"}`, ""},
		{"Task", `{"description":"read .env"}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stream Transcript
			record := `{"message":{"content":[{"type":"tool_use","name":"` + tt.name + `","id":"1","input":` + tt.args + `},{"type":"tool_result","tool_use_id":"1","content":"sample result"}]}}`
			out, counts := stream.JSON(json.RawMessage(record))
			if tt.rule == "" {
				if counts.Total() != 0 || !strings.Contains(string(out), "sample result") {
					t.Fatal("unrelated tool result changed")
				}
			} else if counts[tt.rule] != 1 || strings.Contains(string(out), "sample result") {
				t.Fatalf("matching result survived or counts incorrect: %v", counts)
			}
		})
	}
}
