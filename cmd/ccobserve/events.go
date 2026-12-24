package main

import (
	"encoding/json"
	"time"

	"github.com/tmc/cc"
)

// position can go in a checkpoint description without copying the conversation.
type position struct {
	Agent        string    `json:"agent"`
	Session      string    `json:"session_id"`
	Path         string    `json:"transcript_path"`
	Offset       int64     `json:"end_offset"`
	Time         time.Time `json:"timestamp,omitzero"`
	Event        string    `json:"hook_event_name"`
	UUID         string    `json:"uuid,omitempty"`
	Turn         string    `json:"turn_id,omitempty"`
	PromptOffset int64     `json:"prompt_end_offset,omitempty"`
}

type event struct {
	position
	CWD      string          `json:"cwd"`
	Replay   bool            `json:"replay"`
	Prompt   string          `json:"prompt,omitempty"`
	Tool     string          `json:"tool_name,omitempty"`
	ID       string          `json:"tool_use_id,omitempty"`
	Input    json.RawMessage `json:"tool_input,omitempty"`
	Response string          `json:"tool_response,omitempty"`
	Last     string          `json:"last_assistant_message,omitempty"`
}

type session struct {
	id, cwd, agent, turn string
	lastMessage          string
	prompt               int64
	calls                map[string]cc.ContentBlock
	stopped              bool
}

// observe also runs on the startup prefix. A tool may finish after we
// start watching even when the call itself predates the watcher.
func (s *session) observe(path string, end int64, e cc.Entry, emit func(event)) {
	if e.Inherited {
		return
	}
	start := e.SessionID != "" && e.SessionID != s.id
	if start {
		*s = session{id: e.SessionID, agent: "claude-code", calls: make(map[string]cc.ContentBlock)}
	}
	if s.id == "" {
		return
	}
	if e.Source == "codex" || e.Subtype == "session_meta" {
		s.agent = "codex"
	}
	if e.Subtype == "turn_context" {
		s.turn = e.UUID
	}
	if e.CWD != "" {
		s.cwd = e.CWD
	}
	makeEvent := func(name string) event {
		return event{position: position{Agent: s.agent, Session: s.id, Path: path, Offset: end,
			Time: e.Timestamp, Event: name, UUID: e.UUID, Turn: s.turn, PromptOffset: s.prompt}, CWD: s.cwd}
	}
	if start {
		emit(makeEvent("SessionStart"))
	}
	m := e.Message
	if e.Type == "system" && e.Subtype == "turn_duration" && !s.stopped {
		s.stopped = true
		emit(makeEvent("Stop"))
	}
	if m == nil || e.IsMeta || (e.Type != "assistant" && e.Type != "user") {
		return
	}
	tool, visible := false, false
	blocks := m.ContentBlocks()
	for _, b := range blocks {
		switch b.Type {
		case "text":
			visible = true
		case "tool_use":
			if e.Type == "assistant" && b.ID != "" {
				s.calls[b.ID] = b
				s.stopped = false
			}
		case "tool_result":
			tool = true
			call, ok := s.calls[b.ToolUseID]
			if !ok || e.Type != "user" {
				continue
			}
			delete(s.calls, b.ToolUseID)
			h := makeEvent("PostToolUse")
			failed := b.IsError
			if e.Source == "codex" && b.Status != "" {
				failed = b.Status != "success"
			}
			if failed {
				h.Event = "PostToolUseFailure"
			}
			h.Tool, h.ID, h.Input, h.Response = call.Name, call.ID, call.Input, b.Content
			emit(h)
		}
	}
	if e.Type == "user" && !tool && cc.Classify(e) == "human" {
		s.prompt, s.stopped = end, false
		h := makeEvent("UserPromptSubmit")
		h.Prompt = m.TextContent()
		emit(h)
	}
	if e.Type == "assistant" && (m.StopReason == "end_turn" || e.Phase == "final_answer") {
		// Claude can repeat end_turn on separate thinking and text
		// records for the same message. Wait for visible text.
		if m.ID != "" && s.lastMessage == m.ID {
			return
		}
		if len(blocks) > 0 && !visible {
			return
		}
		s.lastMessage = m.ID
		s.stopped = true
		h := makeEvent("Stop")
		h.Last = m.TextContent()
		emit(h)
	}
}
