package collector

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc/ccstore"
	"github.com/tmc/cc/internal/indexredact"
)

func TestIndexNativeToolResults(t *testing.T) {
	t.Setenv("CC_INDEX_REDACT", "true")
	const secret = "opaquecontents"
	const keep = "ordinarycontents"
	t.Run("OpenClaw", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "transcript.jsonl")
		data := strings.Join([]string{
			`{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"s","name":"read","arguments":{"path":".env"}},{"type":"toolCall","id":"p","name":"read","arguments":{"path":"README.md"}}]}}`,
			`{"type":"message","message":{"role":"toolResult","toolCallId":"s","content":[{"type":"text","text":"` + secret + `"}]}}`,
			`{"type":"message","message":{"role":"toolResult","toolCallId":"p","content":[{"type":"text","text":"` + keep + `"}]}}`,
		}, "\n")
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		s, err := new(OpenClaw).parseSession(path, "test")
		if err != nil {
			t.Fatal(err)
		}
		if len(s.Messages) != 2 || s.Messages[0].Content != "[redacted:withheld]" || s.Messages[1].Content != keep {
			t.Errorf("messages = %+v", s.Messages)
		}
	})
	t.Run("SeshiContinuation", func(t *testing.T) {
		tools, err := indexredact.NewTranscript()
		if err != nil {
			t.Fatal(err)
		}
		var head, continuation ccstore.Trace
		if err := json.Unmarshal([]byte(`{"events":[{"role":"tool_call","tool_name":"Read","tool_call_id":"s","text":"Read {\"path\":\".env\"}"}]}`), &head); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(`{"events":[{"role":"tool_result","tool_call_id":"s","text":"`+secret+`"},{"role":"tool_result","tool_call_id":"p","text":"`+keep+`"}]}`), &continuation); err != nil {
			t.Fatal(err)
		}
		if err := redactSeshiTools(&head, tools); err != nil {
			t.Fatal(err)
		}
		if err := redactSeshiTools(&continuation, tools); err != nil {
			t.Fatal(err)
		}
		if continuation.Events[0].Text != "[redacted:withheld]" || continuation.Events[1].Text != keep {
			t.Errorf("events = %+v", continuation.Events)
		}
	})
	t.Run("Cursor", func(t *testing.T) {
		raw := []byte(`{"messages":[{"role":"assistant","content":[{"type":"tool_use","name":"Read","id":"s","input":{"path":".env"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"s","content":"` + secret + `"},{"type":"text","text":"` + keep + `"}]}]}`)
		s, err := cursorSessionsFromValue("storage", "workspace", time.Time{}, "list", "chat", raw)
		if err != nil {
			t.Fatal(err)
		}
		if len(s) != 1 || len(s[0].Messages) != 1 || s[0].Messages[0].Content != "[redacted:withheld]\n"+keep {
			t.Errorf("sessions = %+v", s)
		}
	})
}
