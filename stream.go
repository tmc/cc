package cc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
)

// commandStream identifies the stdout protocols of codex exec --json and
// claude --output-format stream-json. Neither uses the saved log format.
func commandStream(line []byte) string {
	if !bytes.Contains(line, []byte(`"session_id"`)) && !bytes.Contains(line, []byte(`"thread.started"`)) {
		return ""
	}
	var h struct {
		Type    string
		Session string `json:"session_id"`
		Thread  string `json:"thread_id"`
	}
	if json.Unmarshal(line, &h) != nil {
		return ""
	}
	switch h.Type {
	case "thread.started":
		if h.Thread != "" {
			return "codex"
		}
	case "system", "assistant", "user", "stream_event", "result":
		if h.Session != "" {
			return "claude"
		}
	}
	return ""
}

// Keep one native record per entry. A later event can finish an earlier
// message or tool call, so finish the stream before exposing the entries.
func readCommandStream(ctx context.Context, sc *bufio.Scanner, kind string) ([]Entry, error) {
	var entries []Entry
	var claude claudeStream
	var codex execStream
	for row := 1; ; row++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) > 0 {
			var e Entry
			var err error
			if kind == "claude" {
				e, err = claude.decode(line)
			} else {
				e, err = codex.decode(line)
			}
			if err != nil {
				return nil, fmt.Errorf("%s stream row %d: %w", kind, row, err)
			}
			e.Source, e.Data = kind, bytes.Clone(line)
			entries = append(entries, e)
		}
		if !sc.Scan() {
			break
		}
	}
	return entries, sc.Err()
}

// Claude emits a complete assistant block before the API's message_delta
// supplies final counters. Sibling tools can stream concurrently.
type claudeStream struct {
	session  string
	cwd      string
	version  string
	active   map[string]string // parent tool use -> API message
	messages map[string][]*Message
}

func (s *claudeStream) decode(line []byte) (Entry, error) {
	var v struct {
		Entry
		Session     string          `json:"session_id"`
		Parent      string          `json:"parent_tool_use_id"`
		APIMsg      string          `json:"api_message_id"`
		VersionName string          `json:"claude_code_version"`
		Model       string          `json:"model"`
		Error       bool            `json:"is_error"`
		Event       json.RawMessage `json:"event"`
		ToolResult  json.RawMessage `json:"tool_use_result"`
	}
	if err := json.Unmarshal(line, &v); err != nil {
		return Entry{}, err
	}
	if v.Type == "" {
		return Entry{}, fmt.Errorf("missing event type")
	}
	if s.messages == nil || v.Session != "" && s.session != v.Session {
		*s = claudeStream{session: v.Session, active: make(map[string]string), messages: make(map[string][]*Message)}
	}
	e := v.Entry
	e.SessionID = s.session
	e.ParentToolUseID = v.Parent
	e.IsSidechain = v.Parent != ""
	if e.Type == "system" && e.Subtype == "init" {
		s.cwd, s.version = e.CWD, v.VersionName
		e.TurnModel = v.Model
	}
	if e.CWD == "" {
		e.CWD = s.cwd
	}
	if e.Version == "" {
		e.Version = s.version
	}
	switch e.Type {
	case "assistant":
		if m := e.Message; m != nil && m.ID != "" {
			s.active[v.Parent] = m.ID
			s.messages[m.ID] = append(s.messages[m.ID], m)
		}
	case "user":
		if len(v.ToolResult) > 0 && string(v.ToolResult) != "null" {
			var result ToolUseResult
			if json.Unmarshal(v.ToolResult, &result) == nil {
				e.ToolUseResult = &result
			}
		}
	case "stream_event":
		var event struct {
			Type    string
			Message struct{ ID string }
			Usage   json.RawMessage
			Delta   struct {
				Stop string `json:"stop_reason"`
			}
		}
		if err := json.Unmarshal(v.Event, &event); err != nil {
			return Entry{}, err
		}
		e.IsMeta, e.Subtype = true, event.Type
		id := v.APIMsg
		if id == "" {
			id = event.Message.ID
		}
		if id == "" {
			id = s.active[v.Parent]
		}
		e.RequestID = id
		switch event.Type {
		case "message_start":
			s.active[v.Parent] = id
		case "message_delta":
			for _, m := range s.messages[id] {
				if event.Delta.Stop != "" {
					m.StopReason = event.Delta.Stop
				}
				// Usage in the delta is cumulative. Patch just the supplied
				// fields so a final output count preserves the input and cache.
				if len(event.Usage) > 0 && string(event.Usage) != "null" {
					if err := json.Unmarshal(event.Usage, &m.Usage); err != nil {
						return Entry{}, err
					}
				}
			}
		case "message_stop":
			delete(s.messages, id)
			if id == s.active[v.Parent] {
				delete(s.active, v.Parent)
			}
		}
	case "result":
		e.UsageTotal, e.Usage = e.Usage, nil
		e.IsAPIErrorMessage = v.Error
	}
	return e, nil
}
