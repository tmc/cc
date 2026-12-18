package antigravityread

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tmc/cc/internal/ccmodel"
)

type inboxMessage struct {
	ID, Sender, Recipient, Priority, Content string
	Timestamp                                time.Time
}

var omittedBytes = regexp.MustCompile("\n<truncated ([0-9]+) bytes>\n")

// A compact-only receipt may still be recoverable from the inbox. Require
// an exact envelope and byte count on a unique message. Content alone can
// repeat across tasks, even within the same second.
func (d *StepDecoder) restoreMessage(e *ccmodel.Entry) {
	step := e.Antigravity
	if d.sessionDir == "" || !slices.Contains(step.TruncatedFields, "content") {
		return
	}
	prefix, body, ok := strings.Cut(e.Content, "<SYSTEM_MESSAGE>\n")
	if !ok {
		return
	}
	body, ok = strings.CutSuffix(body, "\n</SYSTEM_MESSAGE>")
	if !ok || !messageHeader.MatchString(body) {
		return
	}
	marks := omittedBytes.FindAllStringSubmatchIndex(body, 2)
	if len(marks) != 1 {
		return
	}
	mark := marks[0]
	n, err := strconv.Atoi(body[mark[2]:mark[3]])
	if err != nil || n <= 0 {
		return
	}
	if d.inbox == nil {
		d.inbox = readInbox(d.sessionDir)
	}
	before, after := body[:mark[0]], body[mark[1]:]
	var full, id string
	for _, m := range d.inbox {
		if m.Sender != step.Sender || m.Priority != step.Priority || m.Timestamp.Unix() != step.SentAt.Unix() {
			continue
		}
		text := fmt.Sprintf("[Message] timestamp=%s sender=%s priority=%s content=%s", m.Timestamp.UTC().Format(time.RFC3339), m.Sender, m.Priority, m.Content)
		if len(text)-len(before)-len(after) != n || !strings.HasPrefix(text, before) || !strings.HasSuffix(text, after) {
			continue
		}
		if id != "" {
			return
		}
		full, id = text, m.ID
	}
	if id != "" {
		e.Content = prefix + "<SYSTEM_MESSAGE>\n" + full + "\n</SYSTEM_MESSAGE>"
		step.RestoredMessageID = id
		step.TruncatedFields = slices.DeleteFunc(step.TruncatedFields, func(s string) bool { return s == "content" })
	}
}

func readInbox(dir string) []inboxMessage {
	root := filepath.Join(dir, ".system_generated", "messages")
	files, _ := os.ReadDir(root)
	messages := []inboxMessage{}
	for _, f := range files {
		if !f.Type().IsRegular() || f.Name() == "read.json" || filepath.Ext(f.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, f.Name()))
		var m inboxMessage
		if err != nil || json.Unmarshal(data, &m) != nil || m.ID == "" || m.ID+".json" != f.Name() || m.Recipient != filepath.Base(dir) || m.Timestamp.IsZero() {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, "undelivered", m.ID)); !os.IsNotExist(err) {
			continue
		}
		messages = append(messages, m)
	}
	return messages
}
