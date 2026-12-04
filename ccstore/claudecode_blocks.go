package ccstore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tmc/cc"
)

// claudeRecord is a trajectory body record. Every body record has content,
// including a tool call, where the value is explicitly null.
type claudeRecord struct {
	Role       string           `json:"role"`
	Content    *string          `json:"content"`
	Timestamp  string           `json:"timestamp"`
	LLMCall    string           `json:"llm_call,omitempty"`
	ToolCalls  []claudeToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	OK         *bool            `json:"ok,omitempty"`
	Size       *ToolResultSize  `json:"size,omitempty"`
	DurationMS float64          `json:"duration_ms,omitempty"`
	Synthetic  bool             `json:"synthetic,omitempty"`
	Compaction bool             `json:"compaction,omitempty"`
}

type claudeToolCall struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Args string `json:"args"`
}

// The store distinguishes an absent is_error from false and reads structured
// results without cc.ContentBlock's fallback to text extracted from all fields.
// In particular, an image's base64 data must never become transcript text.
type claudeBlock struct {
	Type      string
	Text      string
	Thinking  string
	ID        string
	Name      string
	Input     json.RawMessage
	ToolUseID string `json:"tool_use_id"`
	IsError   *bool  `json:"is_error"`
	Content   json.RawMessage
}

func claudeMessageRecords(e cc.Entry, timestamp, callID string) ([]claudeRecord, error) {
	if e.Message == nil {
		return nil, nil
	}
	raw := bytes.TrimSpace(e.Message.Content)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var blocks []claudeBlock
	if raw[0] == '"' {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, err
		}
		blocks = []claudeBlock{{Type: "text", Text: text}}
	} else if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, fmt.Errorf("decode message content: %w", err)
	}

	var records []claudeRecord
	var userText []string
	var results int
	for _, b := range blocks {
		r := claudeRecord{Role: e.Type, Timestamp: timestamp}
		switch e.Type {
		case "assistant":
			r.LLMCall = callID
			switch b.Type {
			case "text", "thinking":
				text := b.Text
				if b.Type == "thinking" {
					r.Role, text = "reasoning", b.Thinking
				}
				if claudeSkipText(r.Role, text) {
					continue
				}
				r.Content = &text
			case "tool_use":
				if b.ID == "" || b.Name == "" {
					return nil, fmt.Errorf("tool_use requires id and name")
				}
				args := "{}"
				if len(b.Input) > 0 && string(b.Input) != "null" {
					// Compact preserves the order of the argument fields, which
					// is significant to the rendered event text and its hash.
					var buf bytes.Buffer
					if err := json.Compact(&buf, b.Input); err != nil {
						return nil, fmt.Errorf("tool_use input: %w", err)
					}
					args = buf.String()
				}
				r.ToolCalls = []claudeToolCall{{ID: b.ID, Name: b.Name, Args: args}}
			default:
				continue
			}
		case "user":
			switch b.Type {
			case "text":
				userText = append(userText, b.Text)
				continue
			case "image":
				userText = append(userText, "[image]")
				continue
			case "tool_result":
				if b.ToolUseID == "" {
					return nil, fmt.Errorf("tool_result requires tool_use_id")
				}
				content, size, err := claudeResult(b.Content)
				if err != nil {
					return nil, fmt.Errorf("tool_result content: %w", err)
				}
				r.Role, r.ToolCallID, r.Content, r.Size = "tool", b.ToolUseID, &content, size
				if b.IsError != nil {
					ok := !*b.IsError
					r.OK = &ok
				}
				results++
			default:
				continue
			}
		default:
			continue
		}
		records = append(records, r)
	}
	// The duration belongs to the enclosing toolUseResult. It is ambiguous
	// when the same user entry reports several results.
	if results == 1 && e.ToolUseResult != nil && e.ToolUseResult.DurationMs > 0 {
		records[0].DurationMS = e.ToolUseResult.DurationMs
	}
	if len(userText) > 0 {
		text := strings.Join(userText, "\n")
		if !claudeSkipText("user", text) {
			r := claudeRecord{Role: "user", Content: &text, Timestamp: timestamp}
			if claudeTaskNotification(userText[0]) {
				r.Role = "observation"
			} else {
				r.Compaction = e.IsCompactSummary
				r.Synthetic = e.IsCompactSummary || e.IsMeta
			}
			records = append(records, r)
		}
	}
	return records, nil
}

// Claude Code records the output of local slash commands as user messages.
// Trajectory drops rows beginning with these wrappers. An observation (for
// example a background task notification) is input that the model acted on.
func claudeSkipText(role, text string) bool {
	text = strings.TrimLeftFunc(text, claudeWhitespace)
	if text == "" {
		return true
	}
	if role == "user" {
		for _, prefix := range [...]string{
			"<local-command-caveat>", "<command-name>", "<command-message>",
			"<local-command-stdout>", "<local-command-stderr>",
		} {
			if strings.HasPrefix(text, prefix) {
				return true
			}
		}
	}
	return false
}

// The reference adapter uses ECMAScript trimStart and /\s/.
func claudeWhitespace(r rune) bool {
	return r == '\ufeff' || r != '\u0085' && unicode.IsSpace(r)
}

func claudeResult(raw json.RawMessage) (string, *ToolResultSize, error) {
	var text string
	var nbytes int
	if len(raw) > 0 && raw[0] == '[' {
		var parts []struct {
			Type     string
			Text     string
			ToolName string `json:"tool_name"`
			Source   struct{ Type, Data string }
		}
		if err := json.Unmarshal(raw, &parts); err != nil {
			return "", nil, err
		}
		var lines []string
		for _, p := range parts {
			switch p.Type {
			case "", "text", "input_text", "output_text":
				if p.Text != "" {
					lines = append(lines, p.Text)
				}
			case "image", "input_image", "image_url":
				lines = append(lines, "[image]")
			case "tool_reference":
				if p.ToolName != "" {
					lines = append(lines, "tool_reference: "+p.ToolName)
				}
			}
			// Count binary parts even when their kind has no text rendering.
			if p.Source.Type == "base64" {
				data := strings.Map(func(r rune) rune {
					if claudeWhitespace(r) {
						return -1
					}
					return r
				}, p.Source.Data)
				n := len(strings.TrimRight(data, "="))
				nbytes += n/4*3 + (n % 4 * 3 / 4)
			}
		}
		text = strings.Join(lines, "\n")
	} else if len(raw) > 0 {
		if err := json.Unmarshal(raw, &text); err != nil {
			return "", nil, err
		}
	}
	// ccredact leaves only this marker for a withheld result. The original
	// size and the reason for withholding it are unavailable here.
	if text == "[redacted:withheld]" {
		return text, nil, nil
	}
	size := ToolResultSize{Chars: utf8.RuneCountInString(text)}
	if nbytes > 0 {
		size.Bytes = &nbytes
	}
	return cutClaudeResult(text, size.Chars), &size, nil
}

// Seshi uses trajectory-v1's head-tail cut. Its limit includes the marker,
// whose decimal count is the number of omitted Unicode code points.
func cutClaudeResult(text string, chars int) string {
	const limit = 2500
	if chars <= limit {
		return text
	}
	for keep := limit; ; keep-- {
		marker := "\n… [truncated, " + strconv.Itoa(chars-keep) + " more chars]"
		if keep+utf8.RuneCountInString(marker) > limit {
			continue
		}
		head, tail := 0, len(text)
		for range (keep + 1) / 2 {
			_, n := utf8.DecodeRuneInString(text[head:])
			head += n
		}
		for range keep / 2 {
			_, n := utf8.DecodeLastRuneInString(text[:tail])
			tail -= n
		}
		return text[:head] + marker + text[tail:]
	}
}
