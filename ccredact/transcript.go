package ccredact

import (
	"encoding/json"
	"strings"
)

// Transcript redacts an ordered stream of cc entries. It remembers sensitive
// tool calls by session, agent and tool-use ID so their results can be withheld
// even when calls are interleaved or a result is replayed. Use a separate
// Transcript for each independent stream. The zero value uses the built-in rules.
type Transcript struct {
	Redactor Redactor

	calls map[toolCallID]string
}

type toolCallID struct {
	session string
	agent   string
	id      string
}

// JSON applies [Redactor.JSON] to one record. In cc entries it first checks
// tool_use blocks against file and command rules, then replaces the content of
// matching tool_result blocks, including any toolUseResult copy on the entry.
// Each changed result counts once under the matching rule ID.
func (t *Transcript) JSON(raw json.RawMessage) (json.RawMessage, Counts) {
	return t.Redactor.json(raw, t.withhold)
}

// ObserveToolUse records a normalized tool_use block so a later tool_result
// with the same ID can be withheld without redacting the calling message.
func (t *Transcript) ObserveToolUse(session, agent, id, name string, input json.RawMessage) {
	if t == nil || id == "" {
		return
	}
	key := toolCallID{session, agent, id}
	switch strings.ToLower(name) {
	case "read", "view", "read_file", "bash", "exec_command", "shell", "run_shell_command", "run_command":
	default:
		delete(t.calls, key)
		return
	}
	var m map[string]any
	if len(input) > 0 {
		_ = json.Unmarshal(input, &m)
	}
	rule := toolRule(t.Redactor.rules(), map[string]any{"name": name, "input": m})
	if rule == "" {
		delete(t.calls, key)
		return
	}
	if t.calls == nil {
		t.calls = make(map[toolCallID]string)
	}
	t.calls[key] = rule
}

func (t *Transcript) withhold(v any, counts Counts) {
	entry, _ := v.(map[string]any)
	message, _ := entry["message"].(map[string]any)
	blocks, _ := message["content"].([]any)
	if len(blocks) == 0 {
		return
	}
	session, _ := entry["sessionId"].(string)
	agent, _ := entry["agentId"].(string)
	rules := t.Redactor.rules()
	for _, v := range blocks {
		b, _ := v.(map[string]any)
		switch b["type"] {
		case "tool_use":
			id, _ := b["id"].(string)
			if id == "" {
				continue
			}
			key := toolCallID{session, agent, id}
			rule := toolRule(rules, b)
			if rule == "" {
				delete(t.calls, key)
				continue
			}
			if t.calls == nil {
				t.calls = make(map[toolCallID]string)
			}
			t.calls[key] = rule
		case "tool_result":
			id, _ := b["tool_use_id"].(string)
			rule := t.calls[toolCallID{session, agent, id}]
			if rule == "" {
				continue
			}
			content := withholdField(b, "content")
			text := withholdField(b, "text")
			mirror := withholdField(entry, "toolUseResult")
			if content || text || mirror {
				counts[rule]++
			}
		}
	}
}

// toolRule recognizes cc's normalized tool inputs. The harnesses keep
// different spellings for the path and command arguments after normalization.
func toolRule(rules *Rules, b map[string]any) string {
	name, _ := b["name"].(string)
	input, _ := b["input"].(map[string]any)
	switch strings.ToLower(name) {
	case "read", "view", "read_file":
		return rules.withhold(stringField(input, "file_path", "path", "filePath", "absolute_path", "Path", "AbsolutePath"), "")
	case "bash", "exec_command", "shell", "run_shell_command", "run_command":
		return rules.withhold("", stringField(input, "command", "cmd", "CommandLine"))
	}
	return ""
}

func stringField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, _ := m[k].(string); s != "" {
			// Antigravity may JSON-encode its argument strings twice.
			var inner string
			if strings.HasPrefix(s, `"`) && json.Unmarshal([]byte(s), &inner) == nil {
				return inner
			}
			return s
		}
	}
	return ""
}

// withholdField preserves a missing or null result and replaces any other
// shape, including nested arrays of content blocks.
func withholdField(m map[string]any, key string) bool {
	v := m[key]
	if v == nil || v == withheld {
		return false
	}
	m[key] = withheld
	return true
}
