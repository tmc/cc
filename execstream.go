package cc

import (
	"encoding/json"
	"fmt"
)

// An exec item may be started, updated several times and completed, or
// first appear at completion. The item ID connects its call and result.
type execStream struct {
	thread  string
	started map[string]bool
}

type execItem struct {
	ID        string
	Type      string
	Text      string
	Phase     string
	Severity  string
	Message   string
	Command   string
	Status    string
	Output    string `json:"aggregated_output"`
	Exit      *int   `json:"exit_code"`
	Changes   json.RawMessage
	Tool      string
	Server    string
	Arguments json.RawMessage
	Result    json.RawMessage
	Error     *struct{ Message string }
	Agents    json.RawMessage `json:"agents_states"`
	Results   json.RawMessage
}

func (s *execStream) decode(line []byte) (Entry, error) {
	var v struct {
		Type    string
		Thread  string `json:"thread_id"`
		Item    json.RawMessage
		Message string
		Error   struct{ Message string }
		Usage   *struct {
			Input   int `json:"input_tokens"`
			Cached  int `json:"cached_input_tokens"`
			Created int `json:"cache_write_input_tokens"`
			Output  int `json:"output_tokens"`
		}
	}
	if err := json.Unmarshal(line, &v); err != nil {
		return Entry{}, err
	}
	e := Entry{Type: "system", Subtype: v.Type, SessionID: s.thread, IsMeta: true}
	switch v.Type {
	case "":
		return Entry{}, fmt.Errorf("missing event type")
	case "thread.started":
		s.thread = v.Thread
		s.started = make(map[string]bool)
		e.Type, e.Subtype, e.SessionID = "session_meta", "session_meta", s.thread
	case "turn.failed":
		e.Content, e.IsAPIErrorMessage = v.Error.Message, true
	case "error":
		e.Content, e.IsAPIErrorMessage = v.Message, true
	case "turn.completed":
		// Exec reports just the turn total. Neither per-request counts nor
		// a response model can be recovered from it.
		if u := v.Usage; u != nil {
			e.UsageTotal = &Usage{InputTokens: u.Input, CacheReadInputTokens: u.Cached, CacheCreationInputTokens: u.Created, OutputTokens: u.Output}
		}
	case "item.started", "item.updated", "item.completed":
		var item execItem
		if err := json.Unmarshal(v.Item, &item); err != nil {
			return Entry{}, err
		}
		if item.ID == "" || item.Type == "" {
			return Entry{}, fmt.Errorf("missing item ID or type")
		}
		e.UUID, e.Operation, e.Phase = item.ID, item.Type, item.Phase
		if v.Type == "item.updated" {
			break
		}
		done := v.Type == "item.completed"
		if item.Type == "error" {
			e.Content, e.IsAPIErrorMessage = item.Message, item.Severity != "warning"
			break
		}
		blocks := item.blocks(v.Item, done, s.started[item.ID])
		if len(blocks) == 0 {
			break
		}
		e.Type, e.IsMeta = "assistant", false
		if blocks[0].Type == "tool_result" {
			e.Type = "user"
		}
		if !done {
			s.started[item.ID] = true
		} else {
			delete(s.started, item.ID)
		}
		content, _ := json.Marshal(blocks)
		e.Message = &Message{Role: e.Type, ID: item.ID, Content: content}
	}
	return e, nil
}

func (item execItem) blocks(raw json.RawMessage, done, started bool) []ContentBlock {
	call := ContentBlock{Type: "tool_use", ID: item.ID, Status: item.Status, Input: raw}
	result := ContentBlock{Type: "tool_result", ToolUseID: item.ID, Status: item.Status}
	switch item.Status {
	case "failed", "declined", "interrupted", "cancelled", "canceled":
		result.IsError = true
	}
	switch item.Type {
	case "agent_message", "reasoning":
		if !done {
			return nil
		}
		if item.Type == "reasoning" {
			return []ContentBlock{{Type: "thinking", Thinking: item.Text}}
		}
		return []ContentBlock{{Type: "text", Text: item.Text}}
	case "command_execution":
		call.Name = "Bash"
		call.Input, _ = json.Marshal(map[string]string{"command": item.Command})
		result.Content = item.Output
		result.IsError = result.IsError || item.Exit != nil && *item.Exit != 0
	case "file_change":
		call.Name = "apply_patch"
		call.Input, _ = json.Marshal(map[string]json.RawMessage{"changes": item.Changes})
		result.Content = item.Status
	case "mcp_tool_call":
		call.Name = "mcp__" + item.Server + "__" + item.Tool
		call.Input = item.Arguments
		if item.Error != nil {
			result.Content, result.IsError = item.Error.Message, true
		} else {
			result.ContentRaw = item.Result
		}
	case "collab_tool_call":
		call.Name = item.Tool
		result.ContentRaw = item.Agents
	case "web_search":
		call.Name = "WebSearch"
		result.ContentRaw = item.Results
	default:
		return nil
	}
	if !done {
		return []ContentBlock{call}
	}
	if started {
		return []ContentBlock{result}
	}
	return []ContentBlock{call, result}
}
