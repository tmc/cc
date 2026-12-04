package ccstore

import (
	"encoding/json"
	"strings"

	"github.com/tmc/cc"
)

// claudeQueuedInput returns the input an attachment delivered mid-turn.
// Other attachments, including queue bookkeeping, contribute no record.
func claudeQueuedInput(e cc.Entry) (role, content string) {
	if e.Type != "attachment" || e.Attachment == nil || e.Attachment.Type != "queued_command" {
		return "", ""
	}
	var q struct {
		Prompt      *string `json:"prompt"`
		CommandMode string  `json:"commandMode"`
		IsMeta      bool    `json:"isMeta"`
	}
	if json.Unmarshal(e.Attachment.Raw, &q) != nil || q.Prompt == nil {
		return "", ""
	}
	switch {
	case q.CommandMode == "task-notification" || q.IsMeta:
		return "observation", *q.Prompt
	case q.CommandMode == "prompt":
		if claudeTaskNotification(*q.Prompt) {
			return "observation", *q.Prompt
		}
		return "user", *q.Prompt
	}
	return "", ""
}

func claudeTaskNotification(s string) bool {
	s = strings.TrimLeftFunc(s, claudeWhitespace)
	return strings.HasPrefix(s, "<task-notification")
}
