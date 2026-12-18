package geminiread

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/tmc/cc/internal/ccmodel"
)

// Gemini CLI's chatRecordingService writes updated records, patches and
// rewinds. A message keeps its first position until removed. Replaying the
// journal before normalization avoids billing superseded messages twice.
type journal struct {
	meta     chatFile
	messages []chatMessage
	index    map[string]int
}

type patch struct {
	ID        string          `json:"id"`
	Content   json.RawMessage `json:"content"`
	ToolCalls []struct {
		ID     string          `json:"id"`
		Result json.RawMessage `json:"result"`
	} `json:"toolCalls"`
}

type change struct {
	patch
	Updates []patch  `json:"updates"`
	Remove  []string `json:"removeIds"`
	Order   []string `json:"orderIds"`
}

// IsHeader reports whether line starts a Gemini CLI journal or stream.
func IsHeader(line []byte) bool {
	if isStreamHeader(line) {
		return true
	}
	if !bytes.Contains(line, []byte(`"projectHash"`)) {
		return false
	}
	var h struct{ SessionID, ProjectHash, Type string }
	return json.Unmarshal(line, &h) == nil && h.SessionID != "" && h.ProjectHash != "" && h.Type == ""
}

// ReadJournal reads a journal or stream-json recording from a scanner
// positioned at the first line. If path is empty, no workspace is inferred
// from the file's location.
func ReadJournal(ctx context.Context, path string, sc *bufio.Scanner) ([]ccmodel.Entry, error) {
	if isStreamHeader(sc.Bytes()) {
		return readStream(ctx, sc)
	}
	j := journal{index: make(map[string]int)}
	for row := 1; ; row++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) > 0 {
			if err := j.apply(line); err != nil {
				return nil, fmt.Errorf("gemini journal row %d: %w", row, err)
			}
		}
		if !sc.Scan() {
			break
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if j.meta.SessionID == "" {
		return nil, fmt.Errorf("missing gemini session ID")
	}
	j.meta.Messages = j.messages
	return normalize(ctx, path, j.meta)
}

func (j *journal) apply(line []byte) error {
	var r struct {
		chatMessage
		SessionID string          `json:"sessionId"`
		Set       json.RawMessage `json:"$set"`
		Rewind    *string         `json:"$rewindTo"`
		Patch     *change         `json:"$patch"`
	}
	if err := json.Unmarshal(line, &r); err != nil {
		return err
	}
	switch {
	case r.Rewind != nil:
		// The named message is removed too. A missing target resets
		// the conversation, as in the CLI's session loader.
		n := j.index[*r.Rewind]
		for _, m := range j.messages[n:] {
			delete(j.index, m.ID)
		}
		clear(j.messages[n:])
		j.messages = j.messages[:n]
	case r.Patch != nil:
		j.change(r.Patch)
	case r.ID != "":
		j.put(r.chatMessage)
	case len(r.Set) > 0 || r.SessionID != "":
		if len(r.Set) > 0 {
			line = r.Set
		}
		if err := json.Unmarshal(line, &j.meta); err != nil {
			return err
		}
		if len(r.Set) > 0 && j.meta.Messages != nil {
			clear(j.index)
			j.messages = nil
		}
		for _, m := range j.meta.Messages {
			j.put(m)
		}
		j.meta.Messages = nil
	}
	return nil
}

func (j *journal) put(m chatMessage) {
	if m.ID == "" {
		return
	}
	if i, ok := j.index[m.ID]; ok {
		j.messages[i] = m
		return
	}
	j.index[m.ID] = len(j.messages)
	j.messages = append(j.messages, m)
}

func (j *journal) update(p patch) {
	i, ok := j.index[p.ID]
	if !ok {
		return
	}
	m := &j.messages[i]
	if p.Content != nil {
		m.Content = p.Content
	}
	for _, u := range p.ToolCalls {
		if u.Result == nil {
			continue
		}
		for i := range m.ToolCalls {
			if m.ToolCalls[i].ID == u.ID {
				m.ToolCalls[i].Result = u.Result
				break
			}
		}
	}
}

func (j *journal) change(c *change) {
	j.update(c.patch)
	for _, p := range c.Updates {
		j.update(p)
	}
	if len(c.Remove) == 0 && len(c.Order) == 0 {
		return
	}

	// orderIds names a suffix. Unmentioned messages keep their relative
	// order at the front.
	for _, id := range c.Remove {
		delete(j.index, id)
	}
	var suffix []chatMessage
	for _, id := range c.Order {
		if i, ok := j.index[id]; ok {
			suffix = append(suffix, j.messages[i])
			delete(j.index, id)
		}
	}
	j.messages = slices.DeleteFunc(j.messages, func(m chatMessage) bool {
		_, keep := j.index[m.ID]
		return !keep
	})
	j.messages = append(j.messages, suffix...)
	for i, m := range j.messages {
		j.index[m.ID] = i
	}
}
