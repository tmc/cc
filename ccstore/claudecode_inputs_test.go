package ccstore

import (
	"encoding/json"
	"testing"

	"github.com/tmc/cc"
)

func TestClaudeQueuedInput(t *testing.T) {
	for _, tt := range []struct {
		name, raw, role, content string
	}{
		{"human", `{"commandMode":"prompt","prompt":"next"}`, "user", "next"},
		{"peer", `{"isMeta":true,"prompt":"ready"}`, "observation", "ready"},
		{"notification", `{"commandMode":"task-notification","prompt":"done"}`, "observation", "done"},
		{"notification in prompt", `{"commandMode":"prompt","prompt":"\ufeff <task-notification>"}`, "observation", "\ufeff <task-notification>"},
		{"other command", `{"commandMode":"test","prompt":"<task-notification>"}`, "", ""},
		{"no prompt", `{"commandMode":"prompt"}`, "", ""},
		{"block prompt", `{"commandMode":"prompt","prompt":[{"type":"text","text":"other"}]}`, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := cc.Entry{Type: "attachment", Attachment: &cc.Attachment{Type: "queued_command", Raw: json.RawMessage(tt.raw)}}
			role, content := claudeQueuedInput(e)
			if role != tt.role || content != tt.content {
				t.Errorf("queued input = %q, %q; want %q, %q", role, content, tt.role, tt.content)
			}
		})
	}
}
